// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package server_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Unknown routes and methods answer JSON like the rest of the API, also inside mounted routers.
func TestUnknownRoutesAnswerJSON(t *testing.T) {
	t.Setenv("JWT_SECRET", "test-secret")
	r := newRouterForInspection()
	cases := []struct {
		method, path string
		code         int
	}{
		{http.MethodGet, "/v1/does-not-exist", http.StatusNotFound},
		{http.MethodGet, "/v1/auth/does-not-exist", http.StatusNotFound}, // inside the mounted auth router
		{http.MethodPatch, "/v1/auth/login", http.StatusMethodNotAllowed},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, nil))
		if rec.Code != c.code || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") ||
			!strings.HasPrefix(rec.Body.String(), `{"error":`) {
			t.Errorf("%s %s = %d %q %s", c.method, c.path, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
		}
	}
}
