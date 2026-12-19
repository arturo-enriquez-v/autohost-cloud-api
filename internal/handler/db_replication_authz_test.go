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

// Access points of aliceGroup: one on her node and one on bob's node, which she cannot deploy on.
const (
	aliceEndpoint   = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	foreignEndpoint = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
)

func (f *fakeReplicator) endpoints() map[string]*dbreplication.Endpoint {
	return map[string]*dbreplication.Endpoint{
		aliceEndpoint:   {ID: aliceEndpoint, GroupID: aliceGroup, NodeID: aliceTarget},
		foreignEndpoint: {ID: foreignEndpoint, GroupID: aliceGroup, NodeID: bobNode},
	}
}

func (f *fakeReplicator) CreateEndpoint(userID, groupID string, req dbreplication.EndpointRequest) (*dbreplication.Endpoint, error) {
	if _, err := f.Get(userID, groupID); err != nil {
		return nil, err
	}
	f.actions = append(f.actions, "create endpoint "+req.NodeID)
	return &dbreplication.Endpoint{ID: "e-new", GroupID: groupID, NodeID: req.NodeID}, nil
}

func (f *fakeReplicator) GetEndpoint(userID, groupID, endpointID string) (*dbreplication.Group, *dbreplication.Endpoint, error) {
	g, err := f.Get(userID, groupID)
	if err != nil {
		return nil, nil, err
	}
	e, ok := f.endpoints()[endpointID]
	if !ok || e.GroupID != groupID {
		return nil, nil, dbreplication.ErrEndpointNotFound
	}
	return g, e, nil
}

func (f *fakeReplicator) UpdateEndpoint(userID, groupID, endpointID string, _ dbreplication.EndpointRequest) (*dbreplication.Endpoint, error) {
	_, e, err := f.GetEndpoint(userID, groupID, endpointID)
	if err == nil {
		f.actions = append(f.actions, "update endpoint "+endpointID)
	}
	return e, err
}

func (f *fakeReplicator) DeleteEndpoint(userID, groupID, endpointID string) error {
	_, _, err := f.GetEndpoint(userID, groupID, endpointID)
	if err == nil {
		f.actions = append(f.actions, "delete endpoint "+endpointID)
	}
	return err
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

func endpointBody(node string) string {
	b, _ := json.Marshal(map[string]any{"node_id": node, "networks": []string{"app-net"}})
	return string(b)
}

func TestDBReplicationEndpoints_Authorization(t *testing.T) {
	groupPath := "/v1/db-replication/groups/" + aliceGroup + "/endpoints"
	cases := []struct {
		name, user, method, path, body string
		want                           int
	}{
		{"owner adds one on her node", "alice", http.MethodPost, groupPath, endpointBody(aliceTarget), http.StatusAccepted},
		// The node comes from the body: the user must be able to deploy there.
		{"on another user's node", "alice", http.MethodPost, groupPath, endpointBody(bobNode), http.StatusForbidden},
		{"on a node that does not exist", "alice", http.MethodPost, groupPath, endpointBody(missingNode), http.StatusForbidden},
		{"invalid node", "alice", http.MethodPost, groupPath, endpointBody("x"), http.StatusBadRequest},
		{"malformed body", "alice", http.MethodPost, groupPath, "{", http.StatusBadRequest},
		// Deploying on the cluster's nodes does not give someone else's cluster.
		{"another user's cluster", "carol", http.MethodPost, groupPath, endpointBody(aliceTarget), http.StatusNotFound},
		{"bob on alice's cluster", "bob", http.MethodPost, groupPath, endpointBody(bobNode), http.StatusNotFound},
		{"owner changes hers", "alice", http.MethodPatch, groupPath + "/" + aliceEndpoint, endpointBody(""), http.StatusAccepted},
		{"owner deletes hers", "alice", http.MethodDelete, groupPath + "/" + aliceEndpoint, "", http.StatusNoContent},
		// An access point on a node the owner cannot deploy on is out of her reach.
		{"change one on a node out of reach", "alice", http.MethodPatch, groupPath + "/" + foreignEndpoint, endpointBody(""), http.StatusForbidden},
		{"delete one on a node out of reach", "alice", http.MethodDelete, groupPath + "/" + foreignEndpoint, "", http.StatusForbidden},
		{"delete through another user's cluster", "bob", http.MethodDelete, groupPath + "/" + aliceEndpoint, "", http.StatusNotFound},
		{"unknown access point", "alice", http.MethodDelete, groupPath + "/ffffffff-ffff-4fff-8fff-ffffffffffff", "", http.StatusNotFound},
		{"access point through another cluster", "bob", http.MethodDelete,
			"/v1/db-replication/groups/" + bobGroup + "/endpoints/" + aliceEndpoint, "", http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, f := newReplicationRouter(t)
			rec := doMigrationRequest(t, r, tc.user, tc.method, tc.path, tc.body)
			if rec.Code != tc.want {
				t.Fatalf("status %d, want %d (%s)", rec.Code, tc.want, rec.Body.String())
			}
			if tc.want >= 400 && len(f.actions) > 0 {
				t.Fatalf("a denied request acted: %v", f.actions)
			}
		})
	}
}
