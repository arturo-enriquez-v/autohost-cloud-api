// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"encoding/json"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
	"net/http"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/go-chi/chi/v5"
)

type NotificationHandler struct {
	repo   identity.NotificationMarkerRepository
	access alertAccess
}

// SetAlertAccess lets members of shared nodes see those nodes' alerts in the summary.
func (h *NotificationHandler) SetAlertAccess(rbac *identity.RBACService, nodes *node.NodeService) {
	h.access = alertAccess{rbac: rbac, nodes: nodes}
}

func NewNotificationHandler(repo identity.NotificationMarkerRepository) *NotificationHandler {
	return &NotificationHandler{repo: repo}
}

func (h *NotificationHandler) Routes() chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.Auth)
	r.Get("/summary", h.GetSummary)
	r.Post("/ack", h.Acknowledge)
	return r
}

func (h *NotificationHandler) GetSummary(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	summary, err := h.repo.GetSummary(r.Context(), claims.UserID, h.access.visibleNodeIDs(r.Context(), claims.UserID))
	if err != nil {
		response.RespondError(w, http.StatusInternalServerError, "failed to get notifications summary")
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(summary)
}

type ackRequest struct {
	Scope string `json:"scope"` // "alerts" | "logs" | "all"
}

func (h *NotificationHandler) Acknowledge(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	var req ackRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if req.Scope == "" {
		req.Scope = "all"
	}
	if req.Scope != "alerts" && req.Scope != "logs" && req.Scope != "all" {
		response.RespondError(w, http.StatusBadRequest, "invalid scope: must be 'alerts', 'logs' or 'all'")
		return
	}

	if err := h.repo.Acknowledge(r.Context(), claims.UserID, req.Scope); err != nil {
		response.RespondError(w, http.StatusInternalServerError, "failed to acknowledge notifications")
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]bool{"success": true})
}
