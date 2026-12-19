// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package postgres

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"
	_ "github.com/lib/pq"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
)

// TestEmailVerificationRepository runs against a real Postgres (AUTOHOST_DB_INTEGRATION=1 + DATABASE_URL) with a
// throwaway user that is deleted afterwards (cascading to its verification tokens).
func TestEmailVerificationRepository(t *testing.T) {
	if os.Getenv("AUTOHOST_DB_INTEGRATION") != "1" || os.Getenv("DATABASE_URL") == "" {
		t.Skip("set AUTOHOST_DB_INTEGRATION=1 and DATABASE_URL to run")
	}
	db, err := sqlx.Connect("postgres", os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var userID string
	if err := db.Get(&userID, `INSERT INTO users (email, name, password_hash) VALUES ('email-verify-repo@autohost.invalid', 'test', 'old') RETURNING id`); err != nil {
		t.Fatal(err)
	}
	defer db.Exec(`DELETE FROM users WHERE id = $1`, userID)
	repo := NewEmailVerificationRepository(db)

	if ok, err := repo.IsEmailVerified(userID); err != nil || ok {
		t.Fatalf("new user verified=%v err=%v, want unverified", ok, err)
	}
	if _, ok, err := repo.LastVerificationSentAt(userID); err != nil || ok {
		t.Fatalf("LastVerificationSentAt with no token: ok=%v err=%v", ok, err)
	}

	now := time.Now()
	if err := repo.ReplaceVerificationToken(userID, "hash-1", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := repo.ReplaceVerificationToken(userID, "hash-2", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ConsumeVerificationToken("hash-1", now); !errors.Is(err, identity.ErrInvalidVerificationToken) {
		t.Fatalf("replaced token consumed: err=%v", err)
	}
	if _, err := repo.ConsumeVerificationToken("hash-2", now.Add(2*time.Hour)); !errors.Is(err, identity.ErrInvalidVerificationToken) {
		t.Fatalf("expired token consumed: err=%v", err)
	}
	got, err := repo.ConsumeVerificationToken("hash-2", now)
	if err != nil || got != userID {
		t.Fatalf("consume = %q, %v", got, err)
	}
	if _, err := repo.ConsumeVerificationToken("hash-2", now); !errors.Is(err, identity.ErrInvalidVerificationToken) {
		t.Fatalf("token consumed twice: err=%v", err)
	}

	if err := repo.ResetUnverifiedAccount(userID, "new", "new-hash"); err != nil {
		t.Fatal(err)
	}
	var hash string
	db.Get(&hash, `SELECT password_hash FROM users WHERE id = $1`, userID)
	if hash != "new-hash" {
		t.Fatalf("unverified account not reset: %q", hash)
	}

	if err := repo.MarkEmailVerified(userID); err != nil {
		t.Fatal(err)
	}
	if ok, _ := repo.IsEmailVerified(userID); !ok {
		t.Fatal("not verified after MarkEmailVerified")
	}
	if err := repo.ResetUnverifiedAccount(userID, "attacker", "attacker-hash"); err != nil {
		t.Fatal(err)
	}
	db.Get(&hash, `SELECT password_hash FROM users WHERE id = $1`, userID)
	if hash != "new-hash" {
		t.Fatal("a verified account was reset")
	}
	if err := repo.ClearPassword(userID); err != nil {
		t.Fatal(err)
	}
	var cleared bool
	db.Get(&cleared, `SELECT password_hash IS NULL FROM users WHERE id = $1`, userID)
	if !cleared {
		t.Fatal("password not cleared")
	}
}
