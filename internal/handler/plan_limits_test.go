// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
	"github.com/arturo/autohost-cloud-api/internal/handler"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/go-chi/chi/v5"
)

// planRepoForNodes gives every user the "free" plan (max_nodes 1) and counts their nodes in a MockNodeRepo.
type planRepoForNodes struct {
	identity.PlanRepository
	nodes *MockNodeRepo
}

func (p planRepoForNodes) GetUserPlan(string) (*identity.UserPlan, error) {
	one := int64(1)
	return &identity.UserPlan{Role: identity.RoleMember, IsActive: true,
		Plan: &identity.Plan{ID: "free", PlanLimits: identity.PlanLimits{MaxNodes: &one}}}, nil
}

func (p planRepoForNodes) CountResource(userID string, r identity.Resource) (int64, error) {
	owned, _ := p.nodes.FindByOwnerID(userID)
	return int64(len(owned)), nil
}

func usePlanLimits(t *testing.T, svc *identity.PlanService) {
	t.Helper()
	handler.UsePlanLimits(svc)
	t.Cleanup(func() { handler.UsePlanLimits(nil) })
}

// A token created while the user had room still cannot add a node past the plan's limit, and it stays
// unused so it works once a node is removed.
func TestEnrollNode_RespectsTheOwnersNodeLimit(t *testing.T) {
	owner := "user-uuid-1"
	nodeRepo := &MockNodeRepo{nodes: map[string]*node.Node{
		"existing": {ID: "existing", Hostname: "first", OwnerID: &owner},
	}}
	usePlanLimits(t, identity.NewPlanService(planRepoForNodes{nodes: nodeRepo}))

	enrollRepo := &mockEnrollRepo{tokens: map[string]*node.EnrollToken{}, used: map[string]bool{}}
	rawToken := "autohost-enr_limit"
	enrollRepo.tokens[rawToken] = &node.EnrollToken{ID: "tok", Token: rawToken, UserID: owner, ExpiresAt: time.Now().Add(time.Hour)}
	h := handler.NewEnrollmentHandler(node.NewEnrollmentService(enrollRepo), node.NewNodeService(nodeRepo),
		node.NewNodeTokenService(&mockNodeTokenRepo{tokens: map[string]string{}}), nil, nil)

	b, _ := json.Marshal(map[string]string{"enroll_token": rawToken, "hostname": "second", "ip_local": "10.0.0.2"})
	w := httptest.NewRecorder()
	h.EnrollNode(w, httptest.NewRequest(http.MethodPost, "/enroll", bytes.NewReader(b)))

	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "node limit reached (1)") {
		t.Fatalf("enroll past the limit: %d %s", w.Code, w.Body.String())
	}
	if len(nodeRepo.nodes) != 1 {
		t.Fatalf("a node was created past the limit: %d nodes", len(nodeRepo.nodes))
	}
	if enrollRepo.used[rawToken] {
		t.Fatal("the token was spent on a refused enrollment")
	}

	// Generating a token is refused up front too.
	req := httptest.NewRequest(http.MethodPost, "/generate", nil)
	req = req.WithContext(middleware.ContextWithClaims(req.Context(), &middleware.Claims{UserID: owner}))
	w = httptest.NewRecorder()
	h.CreateEnrollToken(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("token past the limit: %d %s", w.Code, w.Body.String())
	}
}

func TestAdminPlanRoutes_AdminOnly(t *testing.T) {
	h := handler.NewPlanHandler(identity.NewPlanService(planRepoForNodes{}), identity.NewRBACService(asstRBACRepo{}))
	r := chi.NewRouter()
	r.Mount("/v1/admin", h.AdminRoutes())

	for _, rt := range []struct{ method, path string }{
		{http.MethodGet, "/v1/admin/plans"},
		{http.MethodPost, "/v1/admin/plans"},
		{http.MethodPut, "/v1/admin/plans/free"},
		{http.MethodDelete, "/v1/admin/plans/free"},
		{http.MethodPut, "/v1/admin/users/00000000-0000-0000-0000-000000000001/plan"},
	} {
		req := httptest.NewRequest(rt.method, rt.path, strings.NewReader(`{"id":"x","name":"x","plan_id":null}`))
		req.Header.Set("Authorization", "Bearer "+generateToken("member", "member@example.com"))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s %s as a member: %d, want 403", rt.method, rt.path, w.Code)
		}
	}
}
