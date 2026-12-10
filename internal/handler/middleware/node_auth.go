// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package middleware

import (
	"context"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
	"log"
	"net/http"
	"strings"

	"github.com/arturo/autohost-cloud-api/internal/core/node"
	"github.com/arturo/autohost-cloud-api/internal/platform"
)

type nodeCtxKey int

const nodeTokenKey nodeCtxKey = iota

// NodeAuth middleware valida el node_token enviado por el agente
func NodeAuth(nodeTokenService *node.NodeTokenService) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			authz := r.Header.Get("Authorization")
			parts := strings.SplitN(authz, " ", 2)
			if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
				response.RespondError(w, http.StatusUnauthorized, "invalid Authorization header")
				return
			}
			plainToken := parts[1]

			// Validar formato del token
			if !strings.HasPrefix(plainToken, platform.TokenApiPrefix) {
				response.RespondError(w, http.StatusUnauthorized, "invalid node token format")
				return
			}

			// Hash del token para buscarlo en BD
			tokenHash := platform.HashTokenApi(plainToken)

			// Buscar token en BD
			nodeToken, err := nodeTokenService.FindNodeTokenByHash(tokenHash)
			if err != nil {
				log.Printf("[NODE_AUTH] token not found: %v", err)
				response.RespondError(w, http.StatusUnauthorized, "invalid node token")
				return
			}

			// Verificar que no esté revocado
			if nodeToken.RevokedAt != nil {
				response.RespondError(w, http.StatusUnauthorized, "node token revoked")
				return
			}

			// Agregar información del token al contexto
			ctx := context.WithValue(r.Context(), nodeTokenKey, nodeToken)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// GetNodeToken obtiene el node token del contexto
func GetNodeToken(ctx context.Context) *node.NodeToken {
	if v := ctx.Value(nodeTokenKey); v != nil {
		if nt, ok := v.(*node.NodeToken); ok {
			return nt
		}
	}
	return nil
}

// ContextWithNodeToken returns ctx carrying an authenticated node token (used by tests and internal callers).
func ContextWithNodeToken(ctx context.Context, nt *node.NodeToken) context.Context {
	return context.WithValue(ctx, nodeTokenKey, nt)
}
