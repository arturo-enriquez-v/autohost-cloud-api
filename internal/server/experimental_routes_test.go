// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package server_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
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
