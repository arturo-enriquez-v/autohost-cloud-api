// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/arturo/autohost-cloud-api/internal/core/connectors"
	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
	"github.com/arturo/autohost-cloud-api/internal/platform/secretbox"
)

// connectorRunLimiter bounds runs and tests per user: each one makes a request to an external API from
// the server.
var connectorRunLimiter = middleware.NewRateLimiter(60, time.Minute)

// ConnectorHandler serves /v1/connectors, /v1/connector-groups and /v1/connector-variables. Connectors,
// groups and variables belong to the user who created them: only they and admins can see or use them.
type ConnectorHandler struct {
	svc  *connectors.Service
	rbac *identity.RBACService
}

func NewConnectorHandler(svc *connectors.Service) *ConnectorHandler {
	return &ConnectorHandler{svc: svc}
}

func (h *ConnectorHandler) SetRBACService(rbac *identity.RBACService) { h.rbac = rbac }

func (h *ConnectorHandler) Routes() chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.Auth)
	r.Get("/", h.List)
	r.Post("/", h.Create)
	r.Post("/test", h.Test)
	r.Get("/{id}", h.Get)
	r.Put("/{id}", h.Update)
	r.Delete("/{id}", h.Delete)
	r.Post("/{id}/run", h.Run)
	r.Get("/{id}/runs", h.ListRuns)
	return r
}

// canAccess reports whether the caller may see and use something owned by ownerID: its owner or an
// admin. Anything else answers 404, so IDs of other users' connectors are not confirmed.
func (h *ConnectorHandler) canAccess(r *http.Request, ownerID string) bool {
	userID := middleware.GetClaims(r.Context()).UserID
	return ownerID != "" && (ownerID == userID || checkAdminAccess(r.Context(), h.rbac, userID))
}

// loadConnector returns the connector in {id}, or writes a 404 and returns nil.
func (h *ConnectorHandler) loadConnector(w http.ResponseWriter, r *http.Request) *connectors.Connector {
	c, err := h.svc.Get(r.Context(), chi.URLParam(r, "id"))
	if err == nil && !h.canAccess(r, c.OwnerID) {
		err = connectors.ErrNotFound
	}
	if err != nil {
		writeConnectorError(w, err, "get connector")
		return nil
	}
	return c
}

func writeConnectorError(w http.ResponseWriter, err error, op string) {
	switch {
	case errors.Is(err, connectors.ErrInvalid), errors.Is(err, connectors.ErrInvalidParams),
		errors.Is(err, connectors.ErrSecretOriginChanged), errors.Is(err, connectors.ErrVariableValueRequired),
		errors.Is(err, connectors.ErrVariableOrigin):
		response.RespondError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, connectors.ErrNotFound):
		response.RespondError(w, http.StatusNotFound, "connector not found")
	case errors.Is(err, connectors.ErrVariableNotFound):
		response.RespondError(w, http.StatusNotFound, "variable not found")
	case errors.Is(err, connectors.ErrGroupNotFound):
		response.RespondError(w, http.StatusNotFound, "group not found")
	case errors.Is(err, connectors.ErrNameExists), errors.Is(err, connectors.ErrSecretRequired),
		errors.Is(err, connectors.ErrVariableExists), errors.Is(err, connectors.ErrVariableInUse),
		errors.Is(err, connectors.ErrGroupExists), errors.Is(err, connectors.ErrGroupInUse):
		response.RespondError(w, http.StatusConflict, err.Error())
	case errors.Is(err, connectors.ErrSecretsNotConfigured):
		response.RespondError(w, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, connectors.ErrUpstream):
		// 424, not 502: Cloudflare replaces 502 responses with its own page, and the message (blocked
		// address, timeout...) is what tells the user what to fix.
		response.RespondError(w, http.StatusFailedDependency, err.Error())
	case errors.Is(err, secretbox.ErrDecrypt):
		log.Printf("[ERROR] connectors: %s: stored credentials do not decrypt (was %s changed?)", op, secretbox.EnvKey)
		response.RespondError(w, http.StatusInternalServerError, "could not decrypt the connector's credentials")
	default:
		log.Printf("[ERROR] connectors: %s: %v", op, err)
		response.RespondError(w, http.StatusInternalServerError, "could not "+op)
	}
}

func decodeJSON(r *http.Request, dst any) error {
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	if err := dec.Decode(dst); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

func allowRun(w http.ResponseWriter, userID string) bool {
	if ok, retry := connectorRunLimiter.Allow(userID); !ok {
		middleware.WriteRateLimited(w, retry)
		return false
	}
	return true
}

// List returns the caller's connectors.
func (h *ConnectorHandler) List(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	list, err := h.svc.ListByOwner(r.Context(), claims.UserID)
	if err != nil {
		writeConnectorError(w, err, "list connectors")
		return
	}
	if list == nil {
		list = []*connectors.Connector{}
	}
	response.RespondJSON(w, http.StatusOK, list)
}

func (h *ConnectorHandler) Get(w http.ResponseWriter, r *http.Request) {
	if c := h.loadConnector(w, r); c != nil {
		response.RespondJSON(w, http.StatusOK, c)
	}
}

// Create stores a connector of the caller; its group, if any, must be the caller's too.
func (h *ConnectorHandler) Create(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	var in connectors.Input
	if err := decodeJSON(r, &in); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	c, err := h.svc.Create(r.Context(), in, claims.UserID)
	if err != nil {
		writeConnectorError(w, err, "create connector")
		return
	}
	response.RespondJSON(w, http.StatusCreated, c)
}

// Update replaces a connector; it keeps its owner and can only move to another group of that owner.
func (h *ConnectorHandler) Update(w http.ResponseWriter, r *http.Request) {
	existing := h.loadConnector(w, r)
	if existing == nil {
		return
	}
	var in connectors.Input
	if err := decodeJSON(r, &in); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	c, err := h.svc.Update(r.Context(), existing, in)
	if err != nil {
		writeConnectorError(w, err, "update connector")
		return
	}
	response.RespondJSON(w, http.StatusOK, c)
}

func (h *ConnectorHandler) Delete(w http.ResponseWriter, r *http.Request) {
	c := h.loadConnector(w, r)
	if c == nil {
		return
	}
	if err := h.svc.Delete(r.Context(), c.ID); err != nil {
		writeConnectorError(w, err, "delete connector")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type runRequest struct {
	Params map[string]any `json:"params"`
}

// Run executes a connector of the caller (or any, for admins).
func (h *ConnectorHandler) Run(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	c := h.loadConnector(w, r)
	if c == nil {
		return
	}
	var req runRequest
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	// Unknown fields are refused: a client (or a model) sending {"texto": "..."} instead of
	// {"params": {"texto": "..."}} would otherwise run the connector with its defaults without noticing.
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		msg := "invalid JSON body"
		if strings.HasPrefix(err.Error(), "json: unknown field") {
			msg = "unknown field " + strings.TrimPrefix(err.Error(), "json: unknown field ") +
				`: send the values inside "params", e.g. {"params": {"name": "value"}}`
		}
		response.RespondError(w, http.StatusBadRequest, msg)
		return
	}
	if !allowRun(w, claims.UserID) {
		return
	}
	res, err := h.svc.Run(r.Context(), c, req.Params, claims.UserID)
	if err != nil {
		writeConnectorError(w, err, "run connector")
		return
	}
	response.RespondJSON(w, http.StatusOK, res)
}

// testRequest nests the definition: its "params" (declared parameters) would otherwise clash with the
// parameter values.
type testRequest struct {
	Connector connectors.Input `json:"connector"`
	// ConnectorID lets an edit form test with the stored credentials without sending them again.
	ConnectorID string         `json:"connector_id"`
	Params      map[string]any `json:"params"`
}

// Test executes an unsaved definition. Nothing is cached or recorded. It runs as a connector of the
// caller or, when editing one (connector_id), of that connector's owner: the group and variables used are
// that owner's, so nobody can test with credentials of a user whose connectors they cannot open.
func (h *ConnectorHandler) Test(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	var req testRequest
	if err := decodeJSON(r, &req); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	ownerID := claims.UserID
	var existing *connectors.Connector
	if req.ConnectorID != "" {
		c, err := h.svc.Get(r.Context(), req.ConnectorID)
		if err == nil && !h.canAccess(r, c.OwnerID) {
			err = connectors.ErrNotFound
		}
		if err != nil {
			writeConnectorError(w, err, "test connector")
			return
		}
		existing, ownerID = c, c.OwnerID
	}
	if !allowRun(w, claims.UserID) {
		return
	}
	res, err := h.svc.Test(r.Context(), req.Connector, ownerID, existing, req.Params)
	if err != nil {
		writeConnectorError(w, err, "test connector")
		return
	}
	response.RespondJSON(w, http.StatusOK, res)
}

func (h *ConnectorHandler) ListRuns(w http.ResponseWriter, r *http.Request) {
	c := h.loadConnector(w, r)
	if c == nil {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	runs, err := h.svc.ListRuns(r.Context(), c.ID, limit)
	if err != nil {
		writeConnectorError(w, err, "list connector runs")
		return
	}
	if runs == nil {
		runs = []*connectors.Run{}
	}
	response.RespondJSON(w, http.StatusOK, runs)
}
