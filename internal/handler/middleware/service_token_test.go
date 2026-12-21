// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func serviceTokenRequest(t *testing.T, ip, authz string) int {
	t.Helper()
	h := RequireServiceToken(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	req := httptest.NewRequest(http.MethodGet, "/v1/internal/plans", nil)
	req.RemoteAddr = ip + ":1234"
	if authz != "" {
		req.Header.Set("Authorization", authz)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w.Code
}

func TestRequireServiceToken(t *testing.T) {
	serviceTokenFailures = NewRateLimiter(3, time.Minute)
	good := strings.Repeat("a1", 20) // 40 characters

	// Not configured, or too short: the routes do not exist, whatever the request carries.
	t.Setenv("BILLING_SERVICE_TOKEN", "")
	if code := serviceTokenRequest(t, "10.0.0.1", "Bearer "+good); code != http.StatusNotFound {
		t.Fatalf("without a token configured: %d", code)
	}
	t.Setenv("BILLING_SERVICE_TOKEN", "short")
	if code := serviceTokenRequest(t, "10.0.0.1", "Bearer short"); code != http.StatusNotFound {
		t.Fatalf("with a short token configured: %d", code)
	}
	if err := CheckServiceTokenConfig(); err == nil {
		t.Fatal("a short token passed the startup check")
	}

	t.Setenv("BILLING_SERVICE_TOKEN", good)
	if err := CheckServiceTokenConfig(); err != nil {
		t.Fatal(err)
	}
	for _, authz := range []string{"", good, "Bearer " + good[:39], "Bearer " + good + "x", "Basic " + good} {
		if code := serviceTokenRequest(t, "10.0.0.2", authz); code != http.StatusUnauthorized && code != http.StatusTooManyRequests {
			t.Fatalf("Authorization %q: %d", authz, code)
		}
	}
	// After a few wrong tokens the client is held back, even with the right one.
	if code := serviceTokenRequest(t, "10.0.0.2", "Bearer "+good); code != http.StatusTooManyRequests {
		t.Fatalf("after repeated failures: %d", code)
	}
	if code := serviceTokenRequest(t, "10.0.0.3", "Bearer "+good); code != http.StatusOK {
		t.Fatalf("right token: %d", code)
	}
}
