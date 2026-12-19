// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package postgres

import (
	"errors"
	"os"
	"testing"

	"github.com/jmoiron/sqlx"
	_ "github.com/lib/pq"

	"github.com/arturo/autohost-cloud-api/internal/core/dbreplication"
)

// TestDBReplicationEndpoints runs against a real Postgres (AUTOHOST_DB_INTEGRATION=1 + DATABASE_URL) with a
// throwaway user and nodes that are deleted afterwards (cascading to the group, its access points and jobs).
func TestDBReplicationEndpoints(t *testing.T) {
	if os.Getenv("AUTOHOST_DB_INTEGRATION") != "1" || os.Getenv("DATABASE_URL") == "" {
		t.Skip("set AUTOHOST_DB_INTEGRATION=1 and DATABASE_URL to run")
	}
	db, err := sqlx.Connect("postgres", os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var userID, nodeA, nodeB string
	if err := db.Get(&userID, `INSERT INTO users (email, name) VALUES ('dbreplication-repo@autohost.invalid', 'test') RETURNING id`); err != nil {
		t.Fatal(err)
	}
	defer db.Exec(`DELETE FROM users WHERE id = $1`, userID)
	for _, id := range []*string{&nodeA, &nodeB} {
		if err := db.Get(id, `INSERT INTO nodes (hostname) VALUES ('dbreplication-repo-test') RETURNING id`); err != nil {
			t.Fatal(err)
		}
		defer db.Exec(`DELETE FROM nodes WHERE id = $1`, *id)
	}

	repo := NewDBReplicationRepository(db)
	g, err := repo.Create(&dbreplication.Group{UserID: userID, Engine: "postgres", Mode: dbreplication.ModeAsync,
		Status: dbreplication.StatusStreaming, PrimaryNodeID: nodeA, PrimaryContainer: "pg", ReplicaNodeID: nodeB,
		ReplicaContainer: "pg-replica", WalKeepLimitMB: 2048})
	if err != nil {
		t.Fatal(err)
	}

	port := "5432"
	e, err := repo.CreateEndpoint(&dbreplication.Endpoint{GroupID: g.ID, NodeID: nodeB, Alias: "pg-proxy",
		Networks: []string{"app-net"}, PublishPort: &port})
	if err != nil {
		t.Fatal(err)
	}
	if e.Status != dbreplication.EndpointApplying || len(e.Networks) != 1 || *e.PublishPort != "5432" {
		t.Fatalf("created %+v", e)
	}
	if _, err := repo.CreateEndpoint(&dbreplication.Endpoint{GroupID: g.ID, NodeID: nodeB, Alias: "x"}); !errors.Is(err, dbreplication.ErrEndpointExists) {
		t.Fatalf("second on the node: %v", err)
	}

	jobID := func() string {
		var id string
		if err := db.Get(&id, `INSERT INTO jobs (node_id, command_name) VALUES ($1, 'db.proxy.apply') RETURNING id`, nodeB); err != nil {
			t.Fatal(err)
		}
		return id
	}
	first, second := jobID(), jobID()
	for _, j := range []string{first, second} {
		if err := repo.AddJob(j, g.ID, e.ID, "endpoint_apply"); err != nil {
			t.Fatal(err)
		}
		if err := repo.EndpointApplying(e.ID, j); err != nil {
			t.Fatal(err)
		}
	}
	if ref, err := repo.FindJob(second); err != nil || ref.EndpointID != e.ID || ref.GroupID != g.ID || ref.Kind != "endpoint_apply" {
		t.Fatalf("job ref %+v %v", ref, err)
	}
	target := "100.64.0.1:5432"
	if ok, err := repo.EndpointApplied(e.ID, first, &target, false); err != nil || ok {
		t.Fatalf("an older apply counted: %v %v", ok, err)
	}
	if ok, err := repo.EndpointApplied(e.ID, second, &target, false); err != nil || !ok {
		t.Fatalf("the last apply did not count: %v %v", ok, err)
	}
	if ok, err := repo.EndpointFailed(e.ID, second, "boom"); err != nil || !ok {
		t.Fatalf("fail: %v %v", ok, err)
	}
	got, _ := repo.GetEndpoint(e.ID)
	if got.Status != dbreplication.EndpointFailed || *got.Target != target || *got.Error != "boom" || *got.FailedJobID != second {
		t.Fatalf("after failing %+v", got)
	}

	if err := repo.UpdateEndpointSpec(e.ID, []string{}, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.GetEndpoint(e.ID); len(got.Networks) != 0 || got.PublishPort != nil {
		t.Fatalf("after update %+v", got)
	}
	if list, err := repo.ListEndpoints(g.ID); err != nil || len(list) != 1 {
		t.Fatalf("list %v %v", list, err)
	}

	// A group job keeps no access point.
	groupJob := jobID()
	if err := repo.AddJob(groupJob, g.ID, "", "status_primary"); err != nil {
		t.Fatal(err)
	}
	if ref, err := repo.FindJob(groupJob); err != nil || ref.EndpointID != "" {
		t.Fatalf("group job ref %+v %v", ref, err)
	}

	// The jobs of an access point go with it.
	if err := repo.DeleteEndpoint(e.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.FindJob(second); !errors.Is(err, dbreplication.ErrGroupNotFound) {
		t.Fatalf("job of a deleted access point: %v", err)
	}
	if _, err := repo.GetEndpoint(e.ID); !errors.Is(err, dbreplication.ErrEndpointNotFound) {
		t.Fatalf("deleted access point: %v", err)
	}
}
