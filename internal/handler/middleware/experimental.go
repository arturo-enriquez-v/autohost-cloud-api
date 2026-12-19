// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package middleware

import (
	"net/http"

	"github.com/arturo/autohost-cloud-api/internal/handler/response"
	"github.com/arturo/autohost-cloud-api/internal/platform/experimental"
)

// RequireFeature answers 404 while the experimental feature is off on this server, as if its routes did
// not exist.
func RequireFeature(key string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !experimental.Enabled(key) {
				response.RespondError(w, http.StatusNotFound, "this feature is not enabled on this server")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
