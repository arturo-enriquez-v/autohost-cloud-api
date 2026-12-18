// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/arturo/autohost-cloud-api/internal/core/dbreplication"
	"github.com/arturo/autohost-cloud-api/internal/core/identity"
)

// fakeReplicator keeps groups in memory and records what it was asked to do.
type fakeReplicator struct {
	groups  map[string]*dbreplication.Group
	created []dbreplication.CreateRequest
	actions []string // "promote id", "async id", "switch id", "delete id volume"
}

func (f *fakeReplicator) Create(req dbreplication.CreateRequest) (*dbreplication.Group, error) {
	f.created = append(f.created, req)
	return &dbreplication.Group{ID: "g-new", UserID: req.UserID, PrimaryNodeID: req.PrimaryNodeID, ReplicaNodeID: req.ReplicaNodeID}, nil
}

func (f *fakeReplicator) Get(userID, id string) (*dbreplication.Group, error) {
	if g, ok := f.groups[id]; ok && g.UserID == userID {
		return g, nil
	}
	return nil, dbreplication.ErrGroupNotFound
}

func (f *fakeReplicator) List(userID string) ([]*dbreplication.Group, error) {
	var out []*dbreplication.Group
	for _, g := range f.groups {
		if g.UserID == userID {
			out = append(out, g)
		}
	}
	return out, nil
}

func (f *fakeReplicator) Promote(userID, id string) (*dbreplication.Group, error) {
	f.actions = append(f.actions, "promote "+id)
	return f.Get(userID, id)
}

func (f *fakeReplicator) MakeAsync(userID, id string) (*dbreplication.Group, error) {
	f.actions = append(f.actions, "async "+id)
	return f.Get(userID, id)
}

func (f *fakeReplicator) Switch(userID, id string) (*dbreplication.Group, error) {
	f.actions = append(f.actions, "switch "+id)
	return f.Get(userID, id)
}

func (f *fakeReplicator) Delete(userID, id string, deleteVolume bool) (*dbreplication.Group, error) {
	action := "delete " + id
	if deleteVolume {
		action += " volume"
	}
	f.actions = append(f.actions, action)
	return f.Get(userID, id)
}

// Groups of the tests: alice's between her nodes; alice's that kept a node she was granted access to on bob's
// node and lost; bob's on his node.
const (
	aliceGroup     = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	aliceLostGroup = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	bobGroup       = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
)

func newReplicationRouter(t *testing.T) (http.Handler, *fakeReplicator) {
	t.Helper()
	f := &fakeReplicator{groups: map[string]*dbreplication.Group{
		aliceGroup:     {ID: aliceGroup, UserID: "alice", PrimaryNodeID: aliceSource, ReplicaNodeID: aliceTarget},
		aliceLostGroup: {ID: aliceLostGroup, UserID: "alice", PrimaryNodeID: aliceSource, ReplicaNodeID: bobNode},
		bobGroup:       {ID: bobGroup, UserID: "bob", PrimaryNodeID: bobNode, ReplicaNodeID: bobNode},
	}}
	h := &DBReplicationHandler{svc: f}
	h.SetRBACService(identity.NewRBACService(&grantRBACRepo{
		owners: map[string]string{aliceSource: "alice", aliceTarget: "alice", bobNode: "bob"},
		grants: map[string]map[string][]string{
			// carol may deploy on both of alice's nodes, but not open a shell.
			"carol": {aliceSource: {identity.PermContainersDeploy}, aliceTarget: {identity.PermContainersDeploy}},
			// dave may open a shell on the primary only.
			"dave": {aliceSource: {identity.PermTerminalExec}, aliceTarget: {identity.PermContainersRead}},
		},
	}))
	r := chi.NewRouter()
	r.Mount("/v1/db-replication/groups", h.Routes())
	return r, f
}

func createReplicaBody(node, replica string) string {
	b, _ := json.Marshal(map[string]any{"node_id": node, "container": "postgres", "replica_node_id": replica})
	return string(b)
}

func TestCreateDBReplica_Authorization(t *testing.T) {
	cases := []struct {
		name          string
		user          string
		node, replica string
		want          int
	}{
		{"owner of both nodes", "alice", aliceSource, aliceTarget, http.StatusAccepted},
		// Both nodes come from the body: each one is checked.
		{"replica on another user's node", "alice", aliceSource, bobNode, http.StatusForbidden},
		{"primary on another user's node", "alice", bobNode, aliceTarget, http.StatusForbidden},
		{"replica node that does not exist", "alice", aliceSource, missingNode, http.StatusForbidden},
		// Copying a database is reading it: containers:deploy is not enough.
		{"containers:deploy without terminal:exec", "carol", aliceSource, aliceTarget, http.StatusForbidden},
		{"terminal:exec on the primary only", "dave", aliceSource, aliceTarget, http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, f := newReplicationRouter(t)
			rec := doMigrationRequest(t, r, tc.user, http.MethodPost, "/v1/db-replication/groups/", createReplicaBody(tc.node, tc.replica))
			if rec.Code != tc.want {
				t.Fatalf("status %d, want %d (%s)", rec.Code, tc.want, rec.Body.String())
			}
			if tc.want != http.StatusAccepted && len(f.created) > 0 {
				t.Fatalf("a denied request created a group: %+v", f.created)
			}
			if tc.want == http.StatusAccepted && (len(f.created) != 1 || f.created[0].UserID != tc.user) {
				t.Fatalf("unexpected create: %+v", f.created)
			}
		})
	}
}

func TestCreateDBReplica_Validation(t *testing.T) {
	for name, body := range map[string]string{
		"malformed body":       "{",
		"invalid node":         createReplicaBody("not-a-uuid", aliceTarget),
		"invalid replica node": createReplicaBody(aliceSource, "x"),
	} {
		t.Run(name, func(t *testing.T) {
			r, f := newReplicationRouter(t)
			rec := doMigrationRequest(t, r, "alice", http.MethodPost, "/v1/db-replication/groups/", body)
			if rec.Code != http.StatusBadRequest || len(f.created) > 0 {
				t.Fatalf("status %d, created %v, want 400 and nothing created", rec.Code, f.created)
			}
		})
	}
}

func TestDBReplicationGroup_Isolation(t *testing.T) {
	cases := []struct {
		name   string
		user   string
		method string
		path   string
		want   int
	}{
		{"owner gets", "alice", http.MethodGet, "/" + aliceGroup, http.StatusOK},
		{"owner promotes", "alice", http.MethodPost, "/" + aliceGroup + "/promote", http.StatusAccepted},
		{"owner switches the roles", "alice", http.MethodPost, "/" + aliceGroup + "/switch", http.StatusAccepted},
		{"owner deletes", "alice", http.MethodDelete, "/" + aliceGroup + "?delete_volume=true", http.StatusAccepted},
		// Another user's group does not exist for the caller, whatever the action.
		{"get another user's group", "bob", http.MethodGet, "/" + aliceGroup, http.StatusNotFound},
		{"promote another user's group", "bob", http.MethodPost, "/" + aliceGroup + "/promote", http.StatusNotFound},
		{"make another user's group async", "bob", http.MethodPost, "/" + aliceGroup + "/async", http.StatusNotFound},
		{"switch another user's group", "bob", http.MethodPost, "/" + aliceGroup + "/switch", http.StatusNotFound},
		{"delete another user's group", "bob", http.MethodDelete, "/" + aliceGroup, http.StatusNotFound},
		{"node grants do not give the group", "carol", http.MethodPost, "/" + aliceGroup + "/promote", http.StatusNotFound},
		// The owner who lost access to one of the nodes cannot act on it any more.
		{"promote with a node out of reach", "alice", http.MethodPost, "/" + aliceLostGroup + "/promote", http.StatusForbidden},
		{"switch with a node out of reach", "alice", http.MethodPost, "/" + aliceLostGroup + "/switch", http.StatusForbidden},
		{"get with a node out of reach", "alice", http.MethodGet, "/" + aliceLostGroup, http.StatusForbidden},
		{"invalid delete_volume", "alice", http.MethodDelete, "/" + aliceGroup + "?delete_volume=yes", http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, f := newReplicationRouter(t)
			rec := doMigrationRequest(t, r, tc.user, tc.method, "/v1/db-replication/groups"+tc.path, "")
			if rec.Code != tc.want {
				t.Fatalf("status %d, want %d (%s)", rec.Code, tc.want, rec.Body.String())
			}
			if tc.want >= 400 && len(f.actions) > 0 {
				t.Fatalf("a denied request acted: %v", f.actions)
			}
		})
	}
}

func TestListDBReplicationGroups_OnlyOwnAndVisible(t *testing.T) {
	r, _ := newReplicationRouter(t)
	rec := doMigrationRequest(t, r, "alice", http.MethodGet, "/v1/db-replication/groups/", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d (%s)", rec.Code, rec.Body.String())
	}
	var got []dbreplication.Group
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != aliceGroup {
		t.Fatalf("got %+v, want only %s", got, aliceGroup)
	}
}
