// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"encoding/json"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
	"net/http"
	"strconv"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/go-chi/chi/v5"
)

// AlertEventHandler serves the persisted alert history.
type AlertEventHandler struct {
	service *node.AlertEventService
	access  alertAccess
}

// SetAlertAccess lets members of shared nodes see those nodes' alerts.
func (h *AlertEventHandler) SetAlertAccess(rbac *identity.RBACService, nodes *node.NodeService) {
	h.access = alertAccess{rbac: rbac, nodes: nodes}
}

func NewAlertEventHandler(service *node.AlertEventService) *AlertEventHandler {
	return &AlertEventHandler{service: service}
}

func (h *AlertEventHandler) Routes() chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.Auth)
	r.Get("/", h.List)
	return r
}

// maxAlertEventsPage caps ?limit= so one request cannot load the whole alert history.
const maxAlertEventsPage = 200

type listAlertsResponse struct {
	Events []*node.AlertEvent `json:"events"`
	Total  int                `json:"total"`
}

// List returns alert events for the authenticated user.
// GET /v1/alert-events?limit=20&offset=0&node_id=...&from=2024-01-01&to=2024-01-31
func (h *AlertEventHandler) List(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	limit := 20
	offset := 0
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = min(n, maxAlertEventsPage)
		}
	}
	if v := r.URL.Query().Get("offset"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			offset = n
		}
	}

	var filter node.AlertFilter
	if v := r.URL.Query().Get("node_id"); v != "" {
		filter.NodeID = v
	}
	if v := r.URL.Query().Get("from"); v != "" {
		if t, err := time.Parse("2006-01-02", v); err == nil {
			from := t.UTC()
			filter.From = &from
		}
	}
	if v := r.URL.Query().Get("to"); v != "" {
		if t, err := time.Parse("2006-01-02", v); err == nil {
			// Include the full last day.
			to := t.UTC().Add(24*time.Hour - time.Second)
			filter.To = &to
		}
	}

	filter.VisibleNodeIDs = h.access.visibleNodeIDs(r.Context(), claims.UserID)
	events, total, err := h.service.ListFiltered(claims.UserID, filter, limit, offset)
	if err != nil {
		response.RespondError(w, http.StatusInternalServerError, "could not fetch alert events")
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(listAlertsResponse{Events: events, Total: total})
}
