// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/arturo/autohost-cloud-api/internal/core/connectors"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
)

// VariableRoutes serves /v1/connector-variables: values shared by the caller's connectors and groups.
// A variable belongs to the user who created it; only they and admins can see or change it.
func (h *ConnectorHandler) VariableRoutes() chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.Auth)
	r.Get("/", h.ListVariables)
	r.Post("/", h.CreateVariable)
	r.Get("/{id}", h.GetVariable)
	r.Put("/{id}", h.UpdateVariable)
	r.Delete("/{id}", h.DeleteVariable)
	return r
}

// loadVariable returns the variable in {id}, or writes a 404 and returns nil.
func (h *ConnectorHandler) loadVariable(w http.ResponseWriter, r *http.Request) *connectors.Variable {
	v, err := h.svc.GetVariable(r.Context(), chi.URLParam(r, "id"))
	if err == nil && !h.canAccess(r, v.OwnerID) {
		err = connectors.ErrVariableNotFound
	}
	if err != nil {
		writeConnectorError(w, err, "get variable")
		return nil
	}
	return v
}

// ListVariables returns the caller's variables. Secret values are never returned.
func (h *ConnectorHandler) ListVariables(w http.ResponseWriter, r *http.Request) {
	list, err := h.svc.ListVariables(r.Context(), middleware.GetClaims(r.Context()).UserID)
	if err != nil {
		writeConnectorError(w, err, "list variables")
		return
	}
	if list == nil {
		list = []*connectors.Variable{}
	}
	response.RespondJSON(w, http.StatusOK, list)
}

func (h *ConnectorHandler) GetVariable(w http.ResponseWriter, r *http.Request) {
	if v := h.loadVariable(w, r); v != nil {
		response.RespondJSON(w, http.StatusOK, v)
	}
}

func (h *ConnectorHandler) CreateVariable(w http.ResponseWriter, r *http.Request) {
	var in connectors.VariableInput
	if err := decodeJSON(r, &in); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	v, err := h.svc.CreateVariable(r.Context(), in, middleware.GetClaims(r.Context()).UserID)
	if err != nil {
		writeConnectorError(w, err, "create variable")
		return
	}
	response.RespondJSON(w, http.StatusCreated, v)
}

func (h *ConnectorHandler) UpdateVariable(w http.ResponseWriter, r *http.Request) {
	existing := h.loadVariable(w, r)
	if existing == nil {
		return
	}
	var in connectors.VariableInput
	if err := decodeJSON(r, &in); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	v, err := h.svc.UpdateVariable(r.Context(), existing, in)
	if err != nil {
		writeConnectorError(w, err, "update variable")
		return
	}
	response.RespondJSON(w, http.StatusOK, v)
}

func (h *ConnectorHandler) DeleteVariable(w http.ResponseWriter, r *http.Request) {
	v := h.loadVariable(w, r)
	if v == nil {
		return
	}
	if err := h.svc.DeleteVariable(r.Context(), v); err != nil {
		writeConnectorError(w, err, "delete variable")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
