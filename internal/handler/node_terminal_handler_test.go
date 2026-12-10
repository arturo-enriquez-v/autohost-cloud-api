// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/handler"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
)

func TestNodeTerminalRoutes_Routing(t *testing.T) {
	h := handler.NewNodeTerminalHandler(nil, nil, nil)

	r := chi.NewRouter()
	r.Route("/v1", func(r chi.Router) {
		r.Mount("/nodes/{nodeId}/terminal", h.NodeScopedRoutes())
	})

	// Create valid JWT token using testSecret from bola_isolation_test.go
	tokenObj := jwt.NewWithClaims(jwt.SigningMethodHS256, &middleware.Claims{
		UserID: "user-1",
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	})
	tokenStr, err := tokenObj.SignedString([]byte(testSecret))
	if err != nil {
		t.Fatalf("failed to sign token: %v", err)
	}

	// The session token in the URL is refused (it would end up in proxy logs): 401.
	for _, q := range []string{"token", "access_token"} {
		req := httptest.NewRequest(http.MethodGet, "/v1/nodes/node-123/terminal?"+q+"="+tokenStr, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("?%s= session token: got %d, want 401", q, w.Code)
		}
	}

	// In the Authorization header it authenticates; this user has no access to the node, so 403.
	req := httptest.NewRequest(http.MethodGet, "/v1/nodes/node-123/terminal", nil)
	req.Header.Set("Authorization", "Bearer "+tokenStr)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Errorf("Authorization header: got %d, want 403", w.Code)
	}
}
