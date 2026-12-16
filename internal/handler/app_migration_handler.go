// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"regexp"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/arturo/autohost-cloud-api/internal/core/apps"
	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
)

// migrationAppNameRe mirrors the agent's app name rule.
var migrationAppNameRe = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// appMigrator is the part of apps.MigrationRunner the handler uses.
type appMigrator interface {
	Start(userID, sourceNodeID, targetNodeID, appName string, mode apps.MigrationMode, replaceTargetData bool) (*apps.AppMigration, error)
	Get(id string) (*apps.AppMigration, error)
	ListByNode(nodeID string) ([]*apps.AppMigration, error)
}

// AppMigrationHandler moves or clones apps from a node to another (/v1/nodes/{nodeId}/migrations).
type AppMigrationHandler struct {
	migrations appMigrator
	rbacSvc    *identity.RBACService
}

func NewAppMigrationHandler(runner *apps.MigrationRunner) *AppMigrationHandler {
	return &AppMigrationHandler{migrations: runner}
}

func (h *AppMigrationHandler) SetRBACService(rbac *identity.RBACService) {
	h.rbacSvc = rbac
}

// NodeScopedRoutes is mounted under /nodes/{nodeId}/migrations.
func (h *AppMigrationHandler) NodeScopedRoutes() http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.Auth)
	r.With(h.nodePerm(identity.PermContainersDeploy)).Post("/", h.start)
	r.With(h.nodePerm(identity.PermContainersRead)).Get("/", h.list)
	r.With(h.nodePerm(identity.PermContainersRead)).Get("/{migrationId}", h.get)
	return r
}

func (h *AppMigrationHandler) nodePerm(perm string) func(http.Handler) http.Handler {
	return requireNodePerm(func() *identity.RBACService { return h.rbacSvc }, perm)
}

// hasNodePerm checks perm on a node; a missing node or a failed check deny.
func (h *AppMigrationHandler) hasNodePerm(r *http.Request, userID, nodeID, perm string) bool {
	if h.rbacSvc == nil {
		return false
	}
	ok, err := h.rbacSvc.HasNodePermission(r.Context(), userID, nodeID, perm)
	if err != nil {
		log.Printf("[AUTHZ] permission check %s on node %s for user %s failed: %v", perm, nodeID, userID, err)
	}
	return err == nil && ok
}

type startMigrationRequest struct {
	AppName      string `json:"app_name"`
	TargetNodeID string `json:"target_node_id"`
	Mode         string `json:"mode"`
	// ReplaceTargetData deletes data a previous install of the app left on the target node.
	ReplaceTargetData bool `json:"replace_target_data"`
}

// start begins moving or cloning an app of the node to another node.
// POST /v1/nodes/{nodeId}/migrations
func (h *AppMigrationHandler) start(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	sourceID := nodeIDParam(r)
	if !h.hasNodePerm(r, claims.UserID, sourceID, identity.PermContainersDeploy) {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return
	}

	var req startMigrationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if !migrationAppNameRe.MatchString(req.AppName) {
		response.RespondError(w, http.StatusBadRequest, "invalid app_name")
		return
	}
	if _, err := uuid.Parse(req.TargetNodeID); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid target_node_id")
		return
	}
	mode := apps.MigrationMode(req.Mode)
	if mode == "" {
		mode = apps.MigrationModeClone
	}
	if mode != apps.MigrationModeClone && mode != apps.MigrationModeMove {
		response.RespondError(w, http.StatusBadRequest, apps.ErrInvalidMigrationMode.Error())
		return
	}
	if req.TargetNodeID == sourceID {
		response.RespondError(w, http.StatusBadRequest, apps.ErrMigrationSameNode.Error())
		return
	}
	// The target comes from the body: the route only authorized the source. Installing an app there needs
	// the same permission as deploying one; a node that does not exist is denied the same way.
	if !h.hasNodePerm(r, claims.UserID, req.TargetNodeID, identity.PermContainersDeploy) {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return
	}

	m, err := h.migrations.Start(claims.UserID, sourceID, req.TargetNodeID, req.AppName, mode, req.ReplaceTargetData)
	switch {
	case errors.Is(err, apps.ErrMigrationAppNotFound):
		response.RespondError(w, http.StatusNotFound, apps.ErrMigrationAppNotFound.Error())
		return
	case errors.Is(err, apps.ErrMigrationAppOnTarget),
		errors.Is(err, apps.ErrMigrationInProgress),
		errors.Is(err, apps.ErrMigrationNodeOffline):
		// Sentinel messages, safe to return.
		response.RespondError(w, http.StatusConflict, err.Error())
		return
	case errors.Is(err, apps.ErrMigrationSameNode), errors.Is(err, apps.ErrInvalidMigrationMode):
		response.RespondError(w, http.StatusBadRequest, err.Error())
		return
	case err != nil:
		log.Printf("[ERROR] app migration: start %s from node %s: %v", req.AppName, sourceID, err)
		response.RespondError(w, http.StatusInternalServerError, "could not start the migration")
		return
	}
	response.RespondJSON(w, http.StatusAccepted, m)
}

// list returns the newest migrations from or to the node.
// GET /v1/nodes/{nodeId}/migrations
func (h *AppMigrationHandler) list(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	nodeID := nodeIDParam(r)
	if !h.hasNodePerm(r, claims.UserID, nodeID, identity.PermContainersRead) {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return
	}
	list, err := h.migrations.ListByNode(nodeID)
	if err != nil {
		log.Printf("[ERROR] app migration: list for node %s: %v", nodeID, err)
		response.RespondError(w, http.StatusInternalServerError, "could not list migrations")
		return
	}
	if list == nil {
		list = []*apps.AppMigration{}
	}
	response.RespondJSON(w, http.StatusOK, list)
}

// get returns a migration from or to the node.
// GET /v1/nodes/{nodeId}/migrations/{migrationId}
func (h *AppMigrationHandler) get(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	nodeID := nodeIDParam(r)
	if !h.hasNodePerm(r, claims.UserID, nodeID, identity.PermContainersRead) {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return
	}
	m, err := h.migrations.Get(chi.URLParam(r, "migrationId"))
	if errors.Is(err, apps.ErrMigrationNotFound) || (err == nil && m.SourceNodeID != nodeID && m.TargetNodeID != nodeID) {
		// A migration between other nodes is not found through this one.
		response.RespondError(w, http.StatusNotFound, "migration not found")
		return
	}
	if err != nil {
		log.Printf("[ERROR] app migration: get: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "could not get the migration")
		return
	}
	response.RespondJSON(w, http.StatusOK, m)
}
