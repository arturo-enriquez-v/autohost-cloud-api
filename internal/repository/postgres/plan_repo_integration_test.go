// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package postgres

import (
	"errors"
	"os"
	"testing"

	"github.com/jmoiron/sqlx"
	_ "github.com/lib/pq"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
)

// TestPlanRepository runs against a real Postgres (AUTOHOST_DB_INTEGRATION=1 + DATABASE_URL). It creates
// throwaway plans and users and deletes them afterwards. It fails if the database already has a default
// plan, since it marks one.
func TestPlanRepository(t *testing.T) {
	if os.Getenv("AUTOHOST_DB_INTEGRATION") != "1" || os.Getenv("DATABASE_URL") == "" {
		t.Skip("set AUTOHOST_DB_INTEGRATION=1 and DATABASE_URL to run")
	}
	db, err := sqlx.Connect("postgres", os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var defaults int
	db.Get(&defaults, `SELECT COUNT(*) FROM plans WHERE is_default`)
	if defaults > 0 {
		t.Skip("the database already has a default plan")
	}
	repo := NewPlanRepository(db)
	cleanup := func() {
		db.Exec(`DELETE FROM users WHERE email LIKE 'plan-repo-%@autohost.invalid'`)
		db.Exec(`DELETE FROM plans WHERE id LIKE 'test-plan-%'`)
	}
	cleanup()
	defer cleanup()

	two := int64(2)
	if _, err := repo.CreatePlan(identity.PlanInput{ID: "test-plan-a", Name: "A", IsDefault: true,
		Limits: identity.PlanLimits{MaxNodes: &two}}); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CreatePlan(identity.PlanInput{ID: "test-plan-a", Name: "dup"}); !errors.Is(err, identity.ErrPlanExists) {
		t.Fatalf("duplicate id: %v", err)
	}

	// New accounts get the default plan, whatever inserts them.
	var userID string
	if err := db.Get(&userID, `INSERT INTO users (email) VALUES ('plan-repo-1@autohost.invalid') RETURNING id`); err != nil {
		t.Fatal(err)
	}
	up, err := repo.GetUserPlan(userID)
	if err != nil || up == nil || up.Plan == nil || up.Plan.ID != "test-plan-a" || *up.Plan.MaxNodes != 2 || up.Plan.MaxFileShares != nil {
		t.Fatalf("new user plan: %+v, %v", up, err)
	}

	// A new default replaces the old one.
	b, err := repo.CreatePlan(identity.PlanInput{ID: "test-plan-b", Name: "B", IsDefault: true,
		Features: []string{identity.FeatureClusters}})
	if err != nil || !b.IsDefault || !b.Has(identity.FeatureClusters) {
		t.Fatalf("second default: %+v, %v", b, err)
	}
	if b, err = repo.UpdatePlan("test-plan-b", identity.PlanInput{Name: "B", IsDefault: true}); err != nil || len(b.Features) != 0 {
		t.Fatalf("update dropping features: %+v, %v", b, err)
	}
	if a, _ := repo.GetPlan("test-plan-a"); a.IsDefault || a.UsersCount != 1 {
		t.Fatalf("old default: %+v", a)
	}

	if err := repo.DeletePlan("test-plan-a"); !errors.Is(err, identity.ErrPlanInUse) {
		t.Fatalf("delete a plan in use: %v", err)
	}
	if err := repo.SetUserPlan(userID, strPtr("missing")); !errors.Is(err, identity.ErrPlanNotFound) {
		t.Fatalf("unknown plan: %v", err)
	}
	if err := repo.SetUserPlan("00000000-0000-0000-0000-000000000000", strPtr("test-plan-b")); !errors.Is(err, identity.ErrUserNotFound) {
		t.Fatalf("unknown user: %v", err)
	}
	if err := repo.SetUserPlan(userID, nil); err != nil {
		t.Fatal(err)
	}
	if err := repo.DeletePlan("test-plan-a"); err != nil {
		t.Fatalf("delete an unused plan: %v", err)
	}

	for _, r := range identity.Resources {
		if r == identity.ResourceBackupStorage {
			continue // counted on disk
		}
		if n, err := repo.CountResource(userID, r); err != nil || n != 0 {
			t.Fatalf("count %s = %d, %v", r, n, err)
		}
	}
	repo.RecordUsage(userID, identity.ResourceAssistantMessages)
	repo.RecordUsage(userID, identity.ResourceAssistantMessages)
	if n, _ := repo.CountResource(userID, identity.ResourceAssistantMessages); n != 2 {
		t.Fatalf("assistant messages today = %d", n)
	}
	if n, _ := repo.CountResource(userID, identity.ResourceAIDiagnostics); n != 0 {
		t.Fatalf("usage of one kind counted as another: %d", n)
	}
}

func strPtr(s string) *string { return &s }
