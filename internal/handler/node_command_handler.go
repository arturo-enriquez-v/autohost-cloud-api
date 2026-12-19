// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"encoding/json"
	"errors"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
	"log"
	"net/http"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/jobs"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/go-chi/chi/v5"
)

// NodeCommandHandler exposes two groups of routes:
//   - Node-facing routes (nodeAuth): register / delete / list own commands
//   - User-facing routes (userAuth): list commands for a given node (dashboard)
type NodeCommandHandler struct {
	service *jobs.NodeCommandService
	rbacSvc *identity.RBACService
}

func NewNodeCommandHandler(service *jobs.NodeCommandService) *NodeCommandHandler {
	return &NodeCommandHandler{service: service}
}

func (h *NodeCommandHandler) SetRBACService(rbac *identity.RBACService) {
	h.rbacSvc = rbac
}

func (h *NodeCommandHandler) Routes(nodeAuthMiddleware func(http.Handler) http.Handler) chi.Router {
	r := chi.NewRouter()

	// Node-facing endpoints (agent calls these)
	r.Group(func(node chi.Router) {
		node.Use(nodeAuthMiddleware)
		node.Post("/", h.Register)
		node.Get("/", h.ListForNode)
		node.Delete("/{id}", h.Delete)
	})

	// User-facing endpoints (dashboard calls these) – authenticated via JWT
	r.With(middleware.Auth, h.nodePerm(identity.PermJobsRead)).Get("/node/{nodeID}", h.ListByNodeID)

	return r
}

// registerCommandRequest is the payload sent by the node agent.
type registerCommandRequest struct {
	Name        string           `json:"name"`
	Description string           `json:"description"`
	Type        jobs.CommandType `json:"type"` // "default" | "custom"
	ScriptPath  string           `json:"script_path,omitempty"`
}

// Register upserts a command for the authenticated node.
// POST /v1/node-commands
func (h *NodeCommandHandler) Register(w http.ResponseWriter, r *http.Request) {
	nodeToken := middleware.GetNodeToken(r.Context())
	if nodeToken == nil {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	var req registerCommandRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	cmd := &jobs.NodeCommand{
		NodeID:      nodeToken.NodeID,
		Name:        req.Name,
		Description: req.Description,
		Type:        req.Type,
		ScriptPath:  req.ScriptPath,
	}

	saved, err := h.service.Register(cmd)
	if errors.Is(err, jobs.ErrInvalidCommandData) {
		response.RespondError(w, http.StatusBadRequest, "name is required")
		return
	}
	if err != nil {
		log.Printf("[ERROR] register node command: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "could not register command")
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(saved)
}

// ListForNode returns all commands registered by the authenticated node.
// GET /v1/node-commands
func (h *NodeCommandHandler) ListForNode(w http.ResponseWriter, r *http.Request) {
	nodeToken := middleware.GetNodeToken(r.Context())
	if nodeToken == nil {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	cmds, err := h.service.ListByNode(nodeToken.NodeID)
	if err != nil {
		log.Printf("[ERROR] list node commands: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "could not list commands")
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(cmds)
}

// Delete removes a command by ID (must belong to the authenticated node).
// DELETE /v1/node-commands/{id}
func (h *NodeCommandHandler) Delete(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	nodeToken := middleware.GetNodeToken(r.Context())
	if nodeToken == nil || nodeToken.NodeID == "" {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	// A node may only delete its own registered commands.
	if err := h.service.DeleteForNode(id, nodeToken.NodeID); err != nil {
		if err == jobs.ErrCommandNotFound {
			response.RespondError(w, http.StatusNotFound, "command not found")
			return
		}
		log.Printf("[ERROR] delete node command: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "could not delete command")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ListByNodeID returns all commands for a specific node (dashboard / user auth).
// GET /v1/node-commands/node/{nodeID}
func (h *NodeCommandHandler) ListByNodeID(w http.ResponseWriter, r *http.Request) {
	nodeID := chi.URLParam(r, "nodeID")
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if ok, err := h.rbacSvc.HasNodePermission(r.Context(), claims.UserID, nodeID, identity.PermJobsRead); err != nil || !ok {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return
	}
	cmds, err := h.service.ListByNode(nodeID)
	if err != nil {
		log.Printf("[ERROR] list commands by nodeID: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "could not list commands")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(cmds)
}

// nodePerm returns the route-level node authorization middleware (see requireNodePerm).
func (h *NodeCommandHandler) nodePerm(perm string) func(http.Handler) http.Handler {
	return requireNodePerm(func() *identity.RBACService { return h.rbacSvc }, perm)
}
