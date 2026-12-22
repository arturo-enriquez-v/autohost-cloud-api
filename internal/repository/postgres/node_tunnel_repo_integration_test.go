// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package postgres

import (
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"
	_ "github.com/lib/pq"

	"github.com/arturo/autohost-cloud-api/internal/core/network"
)

// TestNodeTunnelRepository runs against a real Postgres (AUTOHOST_DB_INTEGRATION=1 + DATABASE_URL) with a
// throwaway node.
func TestNodeTunnelRepository(t *testing.T) {
	if os.Getenv("AUTOHOST_DB_INTEGRATION") != "1" || os.Getenv("DATABASE_URL") == "" {
		t.Skip("set AUTOHOST_DB_INTEGRATION=1 and DATABASE_URL to run")
	}
	db, err := sqlx.Connect("postgres", os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var nodeID string
	if err := db.Get(&nodeID, `INSERT INTO nodes (hostname) VALUES ('node-tunnel-repo-test') RETURNING id`); err != nil {
		t.Fatal(err)
	}
	defer db.Exec(`DELETE FROM nodes WHERE id = $1`, nodeID)
	repo := NewNodeTunnelRepository(db)

	if st, err := repo.GetState(nodeID); err != nil || st != nil {
		t.Fatalf("no state yet: %+v, %v", st, err)
	}
	t0 := time.Now().UTC().Truncate(time.Second)
	if ok, err := repo.MarkRequested(nodeID, t0, t0.Add(-10*time.Second)); err != nil || !ok {
		t.Fatalf("first request: %v %v", ok, err)
	}
	if ok, err := repo.MarkRequested(nodeID, t0.Add(time.Second), t0.Add(-9*time.Second)); err != nil || ok {
		t.Fatalf("a second request within the window must not be recorded: %v %v", ok, err)
	}
	if ok, err := repo.MarkRequested(nodeID, t0.Add(20*time.Second), t0.Add(10*time.Second)); err != nil || !ok {
		t.Fatalf("a request after the window: %v %v", ok, err)
	}

	status := json.RawMessage(`{"authenticated":true,"zone":"example.com"}`)
	if err := repo.SaveReport(nodeID, status, "boom", t0); err != nil {
		t.Fatal(err)
	}
	st, err := repo.GetState(nodeID)
	if err != nil || st == nil || st.LastError != "boom" || st.ReportedAt == nil || st.RequestedAt == nil {
		t.Fatalf("state: %+v, %v", st, err)
	}
	var got map[string]any
	if err := json.Unmarshal(st.Status, &got); err != nil || got["zone"] != "example.com" {
		t.Fatalf("status: %s, %v", st.Status, err)
	}

	if err := repo.UpsertRoute(&network.NodeTunnelRoute{NodeID: nodeID, Hostname: "b.example.com", Port: 80}); err != nil {
		t.Fatal(err)
	}
	if err := repo.UpsertRoute(&network.NodeTunnelRoute{NodeID: nodeID, Hostname: "a.example.com", Port: 80, ContainerName: "web"}); err != nil {
		t.Fatal(err)
	}
	if err := repo.UpsertRoute(&network.NodeTunnelRoute{NodeID: nodeID, Hostname: "a.example.com", Port: 8080, ContainerName: "web"}); err != nil {
		t.Fatal(err)
	}
	routes, err := repo.ListRoutes(nodeID)
	if err != nil || len(routes) != 2 || routes[0].Hostname != "a.example.com" || routes[0].Port != 8080 || routes[0].ContainerName != "web" {
		t.Fatalf("routes: %+v, %v", routes, err)
	}
	if err := repo.UpsertRoute(&network.NodeTunnelRoute{NodeID: nodeID, Hostname: "c.example.com", Port: 70000}); err == nil {
		t.Fatal("the port check must hold in the database too")
	}
	if err := repo.DeleteRoute(nodeID, "a.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := repo.DeleteRoute(nodeID, "a.example.com"); !errors.Is(err, network.ErrNodeTunnelRouteNotFound) {
		t.Fatalf("deleting twice: %v", err)
	}
	if err := repo.DeleteRoutes(nodeID); err != nil {
		t.Fatal(err)
	}
	if routes, _ := repo.ListRoutes(nodeID); len(routes) != 0 {
		t.Fatalf("routes left: %+v", routes)
	}
}
