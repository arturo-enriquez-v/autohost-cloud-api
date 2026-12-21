// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package middleware

import (
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/handler/response"
)

// The billing service (a separate program that handles subscriptions on a hosted server) calls the
// internal routes with BILLING_SERVICE_TOKEN. Without it the routes do not exist.

// MinServiceTokenLength is the shortest BILLING_SERVICE_TOKEN accepted (e.g. openssl rand -hex 32).
const MinServiceTokenLength = 32

// serviceTokenFailures limits wrong tokens per client IP.
var serviceTokenFailures = NewRateLimiter(20, time.Minute)

// CheckServiceTokenConfig reports a BILLING_SERVICE_TOKEN that is set but too short to be safe.
func CheckServiceTokenConfig() error {
	if t := strings.TrimSpace(os.Getenv("BILLING_SERVICE_TOKEN")); t != "" && len(t) < MinServiceTokenLength {
		return fmt.Errorf("BILLING_SERVICE_TOKEN must be at least %d characters (e.g. openssl rand -hex 32)", MinServiceTokenLength)
	}
	return nil
}

// RequireServiceToken admits only requests carrying BILLING_SERVICE_TOKEN as a bearer token. While the
// token is not configured (or too short) the routes answer 404, as if they did not exist.
func RequireServiceToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want := strings.TrimSpace(os.Getenv("BILLING_SERVICE_TOKEN"))
		if len(want) < MinServiceTokenLength {
			response.RespondError(w, http.StatusNotFound, "not found")
			return
		}
		ip := ClientIP(r)
		if ok, retry := serviceTokenFailures.Peek(ip); !ok {
			WriteRateLimited(w, retry)
			return
		}
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		// Compare hashes so the comparison takes the same time whatever the lengths.
		gotSum, wantSum := sha256.Sum256([]byte(strings.TrimSpace(got))), sha256.Sum256([]byte(want))
		if !ok || subtle.ConstantTimeCompare(gotSum[:], wantSum[:]) != 1 {
			serviceTokenFailures.Allow(ip)
			response.RespondError(w, http.StatusUnauthorized, "invalid service token")
			return
		}
		next.ServeHTTP(w, r)
	})
}
