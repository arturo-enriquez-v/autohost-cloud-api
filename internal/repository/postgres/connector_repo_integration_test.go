// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package postgres

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	_ "github.com/lib/pq"

	"github.com/arturo/autohost-cloud-api/internal/core/connectors"
)

// TestConnectorRepository runs against a real Postgres (AUTOHOST_DB_INTEGRATION=1 + DATABASE_URL) with a
// throwaway user that is deleted afterwards (cascading to its groups, connectors, runs and variables).
func TestConnectorRepository(t *testing.T) {
	if os.Getenv("AUTOHOST_DB_INTEGRATION") != "1" || os.Getenv("DATABASE_URL") == "" {
		t.Skip("set AUTOHOST_DB_INTEGRATION=1 and DATABASE_URL to run")
	}
	db, err := sqlx.Connect("postgres", os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()

	var userID string
	if err := db.Get(&userID, `INSERT INTO users (email, name) VALUES ('connectors-repo@autohost.invalid', 'test') RETURNING id`); err != nil {
		t.Fatal(err)
	}
	defer db.Exec(`DELETE FROM users WHERE id = $1`, userID)

	groups := NewConnectorGroupRepository(db)
	g, err := groups.CreateGroup(ctx, &connectors.Group{
		ID: uuid.NewString(), OwnerID: userID,
		GroupDefinition: connectors.GroupDefinition{
			Name: "WhatsApp", BaseURL: "https://wa.example.com/api",
			Headers: []connectors.KeyValue{{Name: "X-G", Value: "1"}}, Auth: connectors.Auth{Type: connectors.AuthBearer},
		},
		SecretCiphertext: "v1:grp",
	})
	if err != nil || !g.HasSecret || g.Headers[0].Name != "X-G" || g.Auth.Type != connectors.AuthBearer {
		t.Fatalf("create group: %+v, %v", g, err)
	}
	if _, err := groups.CreateGroup(ctx, &connectors.Group{ID: uuid.NewString(), OwnerID: userID, GroupDefinition: connectors.GroupDefinition{Name: "WhatsApp"}}); !errors.Is(err, connectors.ErrGroupExists) {
		t.Fatalf("duplicate group: %v", err)
	}
	g.BaseURL, g.SecretCiphertext = "https://wa.example.com/v2", ""
	if ug, err := groups.UpdateGroup(ctx, g); err != nil || ug.BaseURL != "https://wa.example.com/v2" || ug.HasSecret {
		t.Fatalf("update group: %+v, %v", ug, err)
	}

	repo := NewConnectorRepository(db)
	c := &connectors.Connector{
		ID: uuid.NewString(), OwnerID: userID,
		Definition: connectors.Definition{
			Name: "Status", Kind: connectors.KindQuery, Method: "GET",
			URL:      "https://api.example.com/{{id}}",
			Headers:  []connectors.KeyValue{{Name: "X-A", Value: "b"}},
			Params:   []connectors.Param{{Name: "id", Type: "string", Required: true}},
			Auth:     connectors.Auth{Type: connectors.AuthBearer},
			Response: connectors.ResponseMapping{Root: "items", Fields: []connectors.FieldMapping{{Label: "N", Path: "n"}}, View: "table"},
			BodyType: "none", CacheTTLSeconds: 30, TimeoutSeconds: 10,
		},
		SecretCiphertext: "v1:abc",
		CreatedBy:        userID,
	}
	created, err := repo.Create(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if !created.HasSecret || created.Params[0].Name != "id" || created.Response.Fields[0].Path != "n" || created.CreatedBy != userID ||
		created.OwnerID != userID || created.GroupID != "" {
		t.Fatalf("created = %+v", created)
	}
	dup := *c
	dup.ID = uuid.NewString()
	if _, err := repo.Create(ctx, &dup); !errors.Is(err, connectors.ErrNameExists) {
		t.Fatalf("duplicate name: err = %v", err)
	}

	// The same name is fine in a group.
	inGroup := *c
	inGroup.ID, inGroup.GroupID, inGroup.URL = uuid.NewString(), g.ID, "/status"
	if _, err := repo.Create(ctx, &inGroup); err != nil {
		t.Fatalf("same name in a group: %v", err)
	}
	if list, err := repo.ListByGroup(ctx, g.ID); err != nil || len(list) != 1 || list[0].GroupID != g.ID {
		t.Fatalf("list by group: %+v, %v", list, err)
	}

	created.Name, created.SecretCiphertext = "Status 2", ""
	updated, err := repo.Update(ctx, created)
	if err != nil || updated.Name != "Status 2" || updated.HasSecret || !updated.UpdatedAt.After(created.CreatedAt.Add(-1)) {
		t.Fatalf("update: %+v, %v", updated, err)
	}

	list, err := repo.ListByOwner(ctx, userID)
	if err != nil || len(list) != 2 {
		t.Fatalf("list: %d, %v", len(list), err)
	}

	// Deleting the group deletes its methods.
	if err := groups.DeleteGroup(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Get(ctx, inGroup.ID); !errors.Is(err, connectors.ErrNotFound) {
		t.Fatalf("method after group delete: %v", err)
	}
	if _, err := groups.GetGroup(ctx, g.ID); !errors.Is(err, connectors.ErrGroupNotFound) {
		t.Fatalf("group after delete: %v", err)
	}

	for i := 0; i < 5; i++ {
		if err := repo.InsertRun(ctx, &connectors.Run{ConnectorID: c.ID, UserID: userID, Params: map[string]string{"i": fmt.Sprint(i)}, StatusCode: 200, OK: true}, 3); err != nil {
			t.Fatal(err)
		}
	}
	runs, err := repo.ListRuns(ctx, c.ID, 10)
	if err != nil || len(runs) != 3 || runs[0].Params["i"] != "4" || runs[0].UserID != userID {
		t.Fatalf("runs: %+v, %v", runs, err)
	}

	if err := repo.Delete(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Get(ctx, c.ID); !errors.Is(err, connectors.ErrNotFound) {
		t.Fatalf("get after delete: %v", err)
	}
	if err := repo.Delete(ctx, c.ID); !errors.Is(err, connectors.ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}

	vars := NewConnectorVariableRepository(db)
	v := &connectors.Variable{
		ID: uuid.NewString(), OwnerID: userID, Name: "TOKEN", Secret: true, ValueCipher: "v1:xyz",
		AllowedOrigins: []string{"https://api.example.com"}, CreatedBy: userID,
	}
	cv, err := vars.CreateVariable(ctx, v)
	if err != nil || !cv.HasValue || cv.Value != "" || len(cv.AllowedOrigins) != 1 || cv.CreatedBy != userID {
		t.Fatalf("create variable: %+v, %v", cv, err)
	}
	dupVar := *v
	dupVar.ID = uuid.NewString()
	if _, err := vars.CreateVariable(ctx, &dupVar); !errors.Is(err, connectors.ErrVariableExists) {
		t.Fatalf("duplicate variable: err = %v", err)
	}
	cv.Secret, cv.Value, cv.ValueCipher, cv.AllowedOrigins = false, "plain", "", []string{}
	uv, err := vars.UpdateVariable(ctx, cv)
	if err != nil || uv.Secret || uv.Value != "plain" || !uv.HasValue || len(uv.AllowedOrigins) != 0 {
		t.Fatalf("update variable: %+v, %v", uv, err)
	}
	if list, err := vars.ListVariables(ctx, userID); err != nil || len(list) != 1 {
		t.Fatalf("list variables: %d, %v", len(list), err)
	}
	if err := vars.DeleteVariable(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := vars.GetVariable(ctx, v.ID); !errors.Is(err, connectors.ErrVariableNotFound) {
		t.Fatalf("get variable after delete: %v", err)
	}
}
