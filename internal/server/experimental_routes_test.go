// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package server_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/handler"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/golang-jwt/jwt/v5"
)

// Experimental routes answer 404 while their feature is off, and are reachable (here: asking for a
// session) once it is on.
func TestExperimentalRoutesFollowTheSwitch(t *testing.T) {
	t.Setenv("JWT_SECRET", "test-secret")
	r := newRouterForInspection()
	paths := []string{"/v1/clusters", "/v1/db-replication/groups", "/v1/db-replication/groups/x/endpoints"}
	for env, want := range map[string]int{"": http.StatusNotFound, "clusters": http.StatusUnauthorized} {
		t.Setenv("EXPERIMENTAL_FEATURES", env)
		for _, p := range paths {
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
			if rec.Code != want {
				t.Errorf("EXPERIMENTAL_FEATURES=%q GET %s = %d %s, want %d", env, p, rec.Code, rec.Body.String(), want)
			}
		}
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/features", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("GET /v1/features without a session = %d", rec.Code)
	}
}

// freePlanRepo gives every user a plan without features.
type freePlanRepo struct{ identity.PlanRepository }

func (freePlanRepo) GetUserPlan(string) (*identity.UserPlan, error) {
	return &identity.UserPlan{Role: identity.RoleMember, IsActive: true, Plan: &identity.Plan{ID: "free"}}, nil
}

// With the server switch on, a user whose plan does not include clusters cannot reach their routes.
func TestClusterRoutesFollowThePlan(t *testing.T) {
	t.Setenv("JWT_SECRET", "test-secret")
	t.Setenv("EXPERIMENTAL_FEATURES", "clusters")
	handler.UsePlanLimits(identity.NewPlanService(freePlanRepo{}))
	t.Cleanup(func() { handler.UsePlanLimits(nil) })
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, &middleware.Claims{UserID: "free-user",
		RegisteredClaims: jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))}}).
		SignedString([]byte("test-secret"))
	if err != nil {
		t.Fatal(err)
	}
	r := newRouterForInspection()
	for _, p := range []string{"/v1/clusters", "/v1/db-replication/groups", "/v1/db-replication/groups/x/endpoints"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("GET %s on a plan without clusters = %d %s, want 403", p, rec.Code, rec.Body.String())
		}
	}
}
