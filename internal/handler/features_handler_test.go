// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
)

// featurePlanRepo gives "free-user" a plan without features and "pro-user" one with clusters.
type featurePlanRepo struct{ identity.PlanRepository }

func (featurePlanRepo) GetUserPlan(id string) (*identity.UserPlan, error) {
	up := &identity.UserPlan{Role: identity.RoleMember, IsActive: true}
	switch id {
	case "free-user":
		up.Plan = &identity.Plan{ID: "free"}
	case "pro-user":
		up.Plan = &identity.Plan{ID: "pro", Features: []string{identity.FeatureClusters}}
	}
	return up, nil
}

type featuresBody struct {
	Experimental           map[string]bool `json:"experimental"`
	UpgradeRequired        []string        `json:"upgrade_required"`
	ServerCloudflareTunnel bool            `json:"server_cloudflare_tunnel"`
}

func getFeatures(t *testing.T, userID string) featuresBody {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/v1/features", nil)
	req = req.WithContext(middleware.ContextWithClaims(req.Context(), &middleware.Claims{UserID: userID}))
	rec := httptest.NewRecorder()
	NewFeaturesHandler().Get(rec, req)
	var body featuresBody
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil {
		t.Fatalf("user %s: %d %s", userID, rec.Code, rec.Body.String())
	}
	return body
}

func TestFeaturesHandler_ListsExperimental(t *testing.T) {
	for env, want := range map[string]bool{"": false, "all": true} {
		t.Setenv("EXPERIMENTAL_FEATURES", env)
		body := getFeatures(t, "someone")
		if got, ok := body.Experimental["clusters"]; !ok || got != want {
			t.Errorf("EXPERIMENTAL_FEATURES=%q: clusters = %v (present %v), want %v", env, got, ok, want)
		}
	}
}

func TestFeaturesHandler_ServerCloudflareTunnel(t *testing.T) {
	for env, want := range map[string]bool{"": false, "false": false, "yes-please": false, "true": true, "1": true} {
		t.Setenv("CLOUDFLARE_SERVER_TUNNEL_ENABLED", env)
		if got := getFeatures(t, "someone").ServerCloudflareTunnel; got != want {
			t.Errorf("CLOUDFLARE_SERVER_TUNNEL_ENABLED=%q: server_cloudflare_tunnel = %v, want %v", env, got, want)
		}
	}
}

// With the server's tunnel off, its routes answer 404 for everyone, admins included, before anything runs.
func TestCloudflareTunnelHandler_OffAnswers404(t *testing.T) {
	t.Setenv("CLOUDFLARE_SERVER_TUNNEL_ENABLED", "")
	h := NewCloudflareTunnelHandler(nil, nil, nil)
	if h.tunnel != nil {
		t.Fatal("the tunnel was created while off")
	}
	r := h.Routes()
	for _, rt := range []struct{ method, path string }{
		{http.MethodGet, "/status"}, {http.MethodPost, "/login"}, {http.MethodPost, "/quick-tunnel"},
		{http.MethodPost, "/config"}, {http.MethodPost, "/disconnect"}, {http.MethodPost, "/routes"},
		{http.MethodDelete, "/routes/app.example.com"},
	} {
		req := httptest.NewRequest(rt.method, rt.path, nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s %s: %d %s, want 404", rt.method, rt.path, rec.Code, rec.Body.String())
		}
	}
}

func TestFeaturesHandler_FollowsThePlan(t *testing.T) {
	UsePlanLimits(identity.NewPlanService(featurePlanRepo{}))
	t.Cleanup(func() { UsePlanLimits(nil) })

	t.Setenv("EXPERIMENTAL_FEATURES", "clusters")
	if b := getFeatures(t, "free-user"); b.Experimental["clusters"] || len(b.UpgradeRequired) != 1 || b.UpgradeRequired[0] != "clusters" {
		t.Errorf("free plan: %+v", b)
	}
	for _, u := range []string{"pro-user", "no-plan-user"} {
		if b := getFeatures(t, u); !b.Experimental["clusters"] || len(b.UpgradeRequired) != 0 {
			t.Errorf("%s: %+v", u, b)
		}
	}
	// A feature the server does not offer is off for everyone, and no plan can unlock it.
	t.Setenv("EXPERIMENTAL_FEATURES", "")
	if b := getFeatures(t, "pro-user"); b.Experimental["clusters"] || len(b.UpgradeRequired) != 0 {
		t.Errorf("server switch off: %+v", b)
	}
}

func TestRequirePlanFeature(t *testing.T) {
	UsePlanLimits(identity.NewPlanService(featurePlanRepo{}))
	t.Cleanup(func() { UsePlanLimits(nil) })
	h := requirePlanFeature(identity.FeatureClusters)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	for user, want := range map[string]int{"free-user": http.StatusForbidden, "pro-user": http.StatusOK, "no-plan-user": http.StatusOK} {
		req := httptest.NewRequest(http.MethodGet, "/v1/clusters", nil)
		req = req.WithContext(middleware.ContextWithClaims(req.Context(), &middleware.Claims{UserID: user}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%s: %d %s, want %d", user, rec.Code, rec.Body.String(), want)
		}
	}
}
