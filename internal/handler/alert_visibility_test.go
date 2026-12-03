// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
	"github.com/arturo/autohost-cloud-api/internal/handler"
)

// sharedNodeRBACRepo: "owner" owns every node; "member" has alerts:read on node-b and only node:read on
// node-c.
type sharedNodeRBACRepo struct{ identity.RBACRepository }

func (sharedNodeRBACRepo) GetUserByID(_ context.Context, id string) (*identity.User, error) {
	return &identity.User{ID: id, Role: identity.RoleMember, IsActive: true}, nil
}
func (sharedNodeRBACRepo) GetNodeProjectAndOwner(context.Context, string) (*string, *string, bool, error) {
	owner := "owner"
	return nil, &owner, true, nil
}
func (sharedNodeRBACRepo) GetUserNodePermission(_ context.Context, userID, nodeID string) (*identity.NodePermissionGrant, error) {
	if userID != "member" {
		return nil, nil
	}
	switch nodeID {
	case "node-b":
		return &identity.NodePermissionGrant{RolePreset: identity.NodePresetCustom, Permissions: []string{identity.PermNodeRead, identity.PermAlertsRead}}, nil
	case "node-c":
		return &identity.NodePermissionGrant{RolePreset: identity.NodePresetCustom, Permissions: []string{identity.PermNodeRead}}, nil
	}
	return nil, nil
}
func (sharedNodeRBACRepo) GetProjectMembership(context.Context, string, string) (*identity.ProjectMembership, error) {
	return nil, nil
}

// alertMemRepo filters like the SQL: events addressed to the user or on a visible node.
type alertMemRepo struct {
	node.AlertEventRepository
	events []*node.AlertEvent
}

func (m *alertMemRepo) ListFiltered(userID string, f node.AlertFilter, _, _ int) ([]*node.AlertEvent, int, error) {
	var out []*node.AlertEvent
	for _, e := range m.events {
		if (e.UserID != nil && *e.UserID == userID) || slices.Contains(f.VisibleNodeIDs, e.NodeID) {
			out = append(out, e)
		}
	}
	return out, len(out), nil
}

// Members with alerts:read on a shared node see its alerts, which are stored for the node's owner (they
// used to see none); nodes shared without alerts:read stay hidden.
func TestAlertEventsOfSharedNodes(t *testing.T) {
	owner := "owner"
	nodes := map[string]*node.Node{}
	for _, id := range []string{"node-a", "node-b", "node-c"} {
		nodes[id] = &node.Node{ID: id, OwnerID: &owner}
	}
	repo := &alertMemRepo{}
	for _, id := range []string{"node-a", "node-b", "node-c"} {
		repo.events = append(repo.events, &node.AlertEvent{ID: "ev-" + id, UserID: &owner, NodeID: id, CreatedAt: time.Now()})
	}
	h := handler.NewAlertEventHandler(node.NewAlertEventService(repo))
	h.SetAlertAccess(identity.NewRBACService(sharedNodeRBACRepo{}), node.NewNodeService(&MockNodeRepo{nodes: nodes}))
	r := chi.NewRouter()
	r.Mount("/v1/alert-events", h.Routes())

	list := func(user string) []string {
		req := httptest.NewRequest(http.MethodGet, "/v1/alert-events", nil)
		req.Header.Set("Authorization", "Bearer "+generateToken(user, user+"@example.com"))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		var out struct {
			Events []*node.AlertEvent `json:"events"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		var ids []string
		for _, e := range out.Events {
			ids = append(ids, e.ID)
		}
		slices.Sort(ids)
		return ids
	}

	if got := list("member"); !slices.Equal(got, []string{"ev-node-b"}) {
		t.Errorf("member sees %v, want [ev-node-b]", got)
	}
	if got := list("owner"); len(got) != 3 {
		t.Errorf("owner sees %v, want the 3 events", got)
	}
	if got := list("stranger"); len(got) != 0 {
		t.Errorf("stranger sees %v", got)
	}
}
