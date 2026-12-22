// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/network"
)

type fakeNodeTunnels struct {
	calls []string // "op node"
}

func (f *fakeNodeTunnels) record(op, nodeID string) (*network.NodeTunnelView, error) {
	f.calls = append(f.calls, op+" "+nodeID)
	return &network.NodeTunnelView{NodeID: nodeID}, nil
}

func (f *fakeNodeTunnels) Get(nodeID string) (*network.NodeTunnelView, error) {
	return f.record("get", nodeID)
}
func (f *fakeNodeTunnels) StartLogin(nodeID string) (*network.NodeTunnelView, error) {
	return f.record("login", nodeID)
}
func (f *fakeNodeTunnels) Disconnect(nodeID string) (*network.NodeTunnelView, error) {
	return f.record("disconnect", nodeID)
}
func (f *fakeNodeTunnels) UpsertRoute(nodeID string, _ network.NodeTunnelRouteInput) (*network.NodeTunnelView, error) {
	return f.record("upsert", nodeID)
}
func (f *fakeNodeTunnels) DeleteRoute(nodeID, _ string) (*network.NodeTunnelView, error) {
	return f.record("delete", nodeID)
}

func newNodeTunnelRouter(f *fakeNodeTunnels) http.Handler {
	h := &NodeTunnelHandler{tunnels: f}
	h.SetRBACService(identity.NewRBACService(&grantRBACRepo{
		owners: map[string]string{aliceSource: "alice", bobNode: "bob"},
		grants: map[string]map[string][]string{
			"carol": {aliceSource: {identity.PermNetworkRead}},
		},
	}))
	r := chi.NewRouter()
	r.Mount("/v1/nodes/{nodeId}/cloudflare-tunnel", h.NodeScopedRoutes())
	return r
}

func TestNodeTunnel_Authorization(t *testing.T) {
	route := `{"hostname":"app.example.com","port":3000}`
	cases := []struct {
		name, user, method, node, path, body string
		want                                 int
	}{
		{"owner reads", "alice", http.MethodGet, aliceSource, "/", "", http.StatusOK},
		{"owner logs in", "alice", http.MethodPost, aliceSource, "/login", "", http.StatusAccepted},
		{"owner adds a route", "alice", http.MethodPut, aliceSource, "/routes", route, http.StatusOK},
		{"owner deletes a route", "alice", http.MethodDelete, aliceSource, "/routes/app.example.com", "", http.StatusOK},
		{"owner disconnects", "alice", http.MethodPost, aliceSource, "/disconnect", "", http.StatusAccepted},
		// Another user's node: no reading its login link, no publishing its ports, no disconnecting it.
		{"other user reads", "bob", http.MethodGet, aliceSource, "/", "", http.StatusForbidden},
		{"other user logs in", "bob", http.MethodPost, aliceSource, "/login", "", http.StatusForbidden},
		{"other user adds a route", "bob", http.MethodPut, aliceSource, "/routes", route, http.StatusForbidden},
		{"other user deletes a route", "bob", http.MethodDelete, aliceSource, "/routes/app.example.com", "", http.StatusForbidden},
		{"other user disconnects", "bob", http.MethodPost, aliceSource, "/disconnect", "", http.StatusForbidden},
		{"missing node", "alice", http.MethodGet, missingNode, "/", "", http.StatusForbidden},
		// network:read lets carol see the tunnel but not change it.
		{"network:read reads", "carol", http.MethodGet, aliceSource, "/", "", http.StatusOK},
		{"network:read logs in", "carol", http.MethodPost, aliceSource, "/login", "", http.StatusForbidden},
		{"network:read adds a route", "carol", http.MethodPut, aliceSource, "/routes", route, http.StatusForbidden},
		{"network:read disconnects", "carol", http.MethodPost, aliceSource, "/disconnect", "", http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeNodeTunnels{}
			rec := doMigrationRequest(t, newNodeTunnelRouter(f), tc.user, tc.method,
				"/v1/nodes/"+tc.node+"/cloudflare-tunnel"+tc.path, tc.body)
			if rec.Code != tc.want {
				t.Fatalf("status %d, want %d (%s)", rec.Code, tc.want, rec.Body.String())
			}
			if tc.want == http.StatusForbidden && len(f.calls) > 0 {
				t.Fatalf("a denied request reached the service: %v", f.calls)
			}
		})
	}
}
