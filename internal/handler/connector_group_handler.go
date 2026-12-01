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

// GroupRoutes serves /v1/connector-groups: sets of methods (connectors) of the same external API that
// share its base URL, headers and credentials. A group belongs to the user who created it; only they and
// admins can see or change it.
func (h *ConnectorHandler) GroupRoutes() chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.Auth)
	r.Get("/", h.ListGroups)
	r.Post("/", h.CreateGroup)
	r.Get("/{id}", h.GetGroup)
	r.Put("/{id}", h.UpdateGroup)
	r.Delete("/{id}", h.DeleteGroup)
	return r
}

// loadGroup returns the group in {id}, or writes a 404 and returns nil.
func (h *ConnectorHandler) loadGroup(w http.ResponseWriter, r *http.Request) *connectors.Group {
	g, err := h.svc.GetGroup(r.Context(), chi.URLParam(r, "id"))
	if err == nil && !h.canAccess(r, g.OwnerID) {
		err = connectors.ErrGroupNotFound
	}
	if err != nil {
		writeConnectorError(w, err, "get group")
		return nil
	}
	return g
}

// ListGroups returns the caller's groups. Credentials are never returned.
func (h *ConnectorHandler) ListGroups(w http.ResponseWriter, r *http.Request) {
	list, err := h.svc.ListGroups(r.Context(), middleware.GetClaims(r.Context()).UserID)
	if err != nil {
		writeConnectorError(w, err, "list groups")
		return
	}
	if list == nil {
		list = []*connectors.Group{}
	}
	response.RespondJSON(w, http.StatusOK, list)
}

func (h *ConnectorHandler) GetGroup(w http.ResponseWriter, r *http.Request) {
	if g := h.loadGroup(w, r); g != nil {
		response.RespondJSON(w, http.StatusOK, g)
	}
}

func (h *ConnectorHandler) CreateGroup(w http.ResponseWriter, r *http.Request) {
	var in connectors.GroupInput
	if err := decodeJSON(r, &in); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	g, err := h.svc.CreateGroup(r.Context(), in, middleware.GetClaims(r.Context()).UserID)
	if err != nil {
		writeConnectorError(w, err, "create group")
		return
	}
	response.RespondJSON(w, http.StatusCreated, g)
}

func (h *ConnectorHandler) UpdateGroup(w http.ResponseWriter, r *http.Request) {
	existing := h.loadGroup(w, r)
	if existing == nil {
		return
	}
	var in connectors.GroupInput
	if err := decodeJSON(r, &in); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	g, err := h.svc.UpdateGroup(r.Context(), existing, in)
	if err != nil {
		writeConnectorError(w, err, "update group")
		return
	}
	response.RespondJSON(w, http.StatusOK, g)
}

// DeleteGroup removes a group with its methods and their run history.
func (h *ConnectorHandler) DeleteGroup(w http.ResponseWriter, r *http.Request) {
	g := h.loadGroup(w, r)
	if g == nil {
		return
	}
	if err := h.svc.DeleteGroup(r.Context(), g.ID); err != nil {
		writeConnectorError(w, err, "delete group")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
