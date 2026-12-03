// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
	"github.com/go-chi/chi/v5"
)

// externalLogIngestLimiter caps the entries one ingestion token can send, so a leaked token cannot fill
// the table.
var externalLogIngestLimiter = middleware.NewRateLimiter(600, time.Minute)

type ExternalLogHandler struct {
	service *node.ExternalLogService
	nodeSvc *node.NodeService
	rbacSvc *identity.RBACService
}

func NewExternalLogHandler(service *node.ExternalLogService, nodeSvc *node.NodeService) *ExternalLogHandler {
	return &ExternalLogHandler{service: service, nodeSvc: nodeSvc}
}

func (h *ExternalLogHandler) SetRBACService(rbac *identity.RBACService) {
	h.rbacSvc = rbac
}

// canLogToNode reports whether entries of userID may point at nodeID: they need to see that node's logs.
func (h *ExternalLogHandler) canLogToNode(ctx context.Context, userID, nodeID string) bool {
	if h.nodeSvc == nil && h.rbacSvc == nil {
		return false
	}
	_, status := checkNodeIDAccess(ctx, h.rbacSvc, h.nodeSvc, nodeID, userID, identity.PermLogsRead)
	return status == http.StatusOK
}

// ingestRateLimit limits each ingestion token (after ExternalLogAuth).
func ingestRateLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token := middleware.GetExternalLogToken(r.Context()); token != nil {
			if ok, retry := externalLogIngestLimiter.Allow("token:" + token.ID); !ok {
				middleware.WriteRateLimited(w, retry)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (h *ExternalLogHandler) resolveIngestURL(r *http.Request) string {
	if h.nodeSvc != nil {
		if localNode, err := h.nodeSvc.FindLocalNode(); err == nil && localNode != nil {
			if localNode.IPVPN != nil && *localNode.IPVPN != "" {
				return fmt.Sprintf("http://%s:8080/v1/external-logs/ingest", *localNode.IPVPN)
			}
			if localNode.IPLocal != "" {
				return fmt.Sprintf("http://%s:8080/v1/external-logs/ingest", localNode.IPLocal)
			}
		}
	}

	if extURL := os.Getenv("NEXT_PUBLIC_API_URL"); extURL != "" {
		return strings.TrimRight(extURL, "/") + "/v1/external-logs/ingest"
	}

	if r != nil && r.Host != "" {
		proto := "http"
		if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
			proto = "https"
		}
		return fmt.Sprintf("%s://%s/v1/external-logs/ingest", proto, r.Host)
	}

	return "http://localhost:8080/v1/external-logs/ingest"
}

func (h *ExternalLogHandler) IngestRoutes() chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.ExternalLogAuth(h.service))
	r.Use(ingestRateLimit)
	r.Post("/", h.IngestLog)
	return r
}

func (h *ExternalLogHandler) UserLogRoutes() chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.Auth)
	r.Get("/", h.ListLogs)
	r.Delete("/", h.ClearLogs)
	r.Delete("/{id}", h.DeleteLog)
	return r
}

func (h *ExternalLogHandler) UserTokenRoutes() chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.Auth)
	r.Get("/", h.ListTokens)
	r.Post("/", h.CreateToken)
	r.Delete("/{id}", h.RevokeToken)
	return r
}

// IngestLog receives a log entry from an external application or third party using an ingestion token.
func (h *ExternalLogHandler) IngestLog(w http.ResponseWriter, r *http.Request) {
	token := middleware.GetExternalLogToken(r.Context())
	if token == nil {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}

	var input node.IngestLogInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		http.Error(w, `{"error":"invalid json body"}`, http.StatusBadRequest)
		return
	}

	// An entry may name a node only if the token's owner can see it, and never move a token bound to a
	// node to another one.
	if input.NodeID != nil {
		if nodeID := strings.TrimSpace(*input.NodeID); nodeID != "" {
			if token.NodeID != nil && *token.NodeID != "" {
				if nodeID != *token.NodeID {
					response.RespondError(w, http.StatusBadRequest, "node_id does not match the token's node")
					return
				}
			} else if !h.canLogToNode(r.Context(), token.UserID, nodeID) {
				response.RespondError(w, http.StatusForbidden, "forbidden: no access to node_id")
				return
			}
		}
	}

	logEntry, err := h.service.IngestLog(r.Context(), token, input)
	if err != nil {
		writeExternalLogError(w, "ingest log", err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"success": true,
		"log":     logEntry,
	})
}

// ListLogs returns filtered external logs for the authenticated user.
func (h *ExternalLogHandler) ListLogs(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}

	limit := 50
	offset := 0
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	if v := r.URL.Query().Get("offset"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			offset = n
		}
	}

	var filter node.LogFilter
	if v := r.URL.Query().Get("node_id"); v != "" {
		filter.NodeID = &v
	}
	if v := r.URL.Query().Get("level"); v != "" {
		filter.Level = &v
	}
	if v := r.URL.Query().Get("tag"); v != "" {
		filter.Tag = &v
	}
	if v := r.URL.Query().Get("search"); v != "" {
		filter.Search = &v
	}
	if v := r.URL.Query().Get("from"); v != "" {
		if t, err := time.Parse("2006-01-02", v); err == nil {
			from := t.UTC()
			filter.From = &from
		}
	}
	if v := r.URL.Query().Get("to"); v != "" {
		if t, err := time.Parse("2006-01-02", v); err == nil {
			to := t.UTC().Add(24*time.Hour - time.Second)
			filter.To = &to
		}
	}

	logs, total, err := h.service.ListLogs(r.Context(), claims.UserID, filter, limit, offset)
	if err != nil {
		http.Error(w, `{"error":"could not fetch external logs"}`, http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"logs":  logs,
		"total": total,
	})
}

// DeleteLog deletes a single log entry.
func (h *ExternalLogHandler) DeleteLog(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}

	logID := chi.URLParam(r, "id")
	if logID == "" {
		http.Error(w, `{"error":"missing log id"}`, http.StatusBadRequest)
		return
	}

	if err := h.service.DeleteLog(r.Context(), claims.UserID, logID); err != nil {
		writeExternalLogError(w, "delete log", err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]bool{"success": true})
}

// ClearLogs deletes all external logs for the user.
func (h *ExternalLogHandler) ClearLogs(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}

	if err := h.service.ClearLogs(r.Context(), claims.UserID); err != nil {
		http.Error(w, `{"error":"could not clear logs"}`, http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]bool{"success": true})
}

// ListTokens returns all external log tokens for the user.
func (h *ExternalLogHandler) ListTokens(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}

	tokens, err := h.service.ListTokens(r.Context(), claims.UserID)
	if err != nil {
		http.Error(w, `{"error":"could not fetch tokens"}`, http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"tokens":     tokens,
		"ingest_url": h.resolveIngestURL(r),
	})
}

// CreateToken generates a new external log token.
func (h *ExternalLogHandler) CreateToken(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}

	var input node.CreateTokenInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		http.Error(w, `{"error":"invalid json body"}`, http.StatusBadRequest)
		return
	}
	if input.NodeID != nil {
		if nodeID := strings.TrimSpace(*input.NodeID); nodeID == "" {
			input.NodeID = nil
		} else if !h.canLogToNode(r.Context(), claims.UserID, nodeID) {
			response.RespondError(w, http.StatusForbidden, "forbidden: no access to node_id")
			return
		} else {
			input.NodeID = &nodeID
		}
	}

	res, err := h.service.CreateToken(r.Context(), claims.UserID, input)
	if err != nil {
		writeExternalLogError(w, "create token", err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"raw_token":  res.RawToken,
		"token":      res.Token,
		"ingest_url": h.resolveIngestURL(r),
	})
}

// RevokeToken revokes an external log token.
func (h *ExternalLogHandler) RevokeToken(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}

	tokenID := chi.URLParam(r, "id")
	if tokenID == "" {
		http.Error(w, `{"error":"missing token id"}`, http.StatusBadRequest)
		return
	}

	if err := h.service.RevokeToken(r.Context(), claims.UserID, tokenID); err != nil {
		writeExternalLogError(w, "revoke token", err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]bool{"success": true})
}

// writeExternalLogError maps the external log service's errors to HTTP: unknown entries or tokens are 404,
// invalid input 400; anything else is logged and answered with a fixed 500.
func writeExternalLogError(w http.ResponseWriter, op string, err error) {
	switch {
	case errors.Is(err, node.ErrExternalLogNotFound), errors.Is(err, node.ErrExternalLogTokenNotFound):
		response.RespondError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, node.ErrInvalidExternalLog):
		response.RespondError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), node.ErrInvalidExternalLog.Error()+": "))
	default:
		log.Printf("[ERROR] external logs: %s: %v", op, err)
		response.RespondError(w, http.StatusInternalServerError, "could not "+op)
	}
}
