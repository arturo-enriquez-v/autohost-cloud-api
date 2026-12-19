// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
	"log"
	"net/http"

	"github.com/arturo/autohost-cloud-api/internal/core/apps"
	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/go-chi/chi/v5"
)

type ProjectHandler struct {
	projectService *apps.ProjectService
	nodeService    *node.NodeService
	rbacSvc        *identity.RBACService
}

func NewProjectHandler(projectService *apps.ProjectService, nodeService *node.NodeService) *ProjectHandler {
	return &ProjectHandler{projectService: projectService, nodeService: nodeService}
}

func (h *ProjectHandler) SetRBACService(rbac *identity.RBACService) {
	h.rbacSvc = rbac
}

func (h *ProjectHandler) Routes() chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.Auth)
	r.Get("/", h.List)
	r.Post("/", h.Create)
	r.Get("/{id}", h.Get)
	r.Put("/{id}", h.Update)
	r.Delete("/{id}", h.Delete)
	// Node assignment
	r.With(h.nodePerm(identity.PermNodeUpdate)).Put("/{id}/nodes/{nodeId}", h.AssignNode)
	r.With(h.nodePerm(identity.PermNodeUpdate)).Delete("/{id}/nodes/{nodeId}", h.RemoveNode)
	// Project members & permissions
	r.Get("/{id}/members", h.ListMembers)
	r.Post("/{id}/members", h.AssignMember)
	r.Delete("/{id}/members/{userId}", h.RemoveMember)
	return r
}

func (h *ProjectHandler) List(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	if h.rbacSvc != nil {
		if checkAdminAccess(r.Context(), h.rbacSvc, claims.UserID) {
			projects, err := h.projectService.GetAll()
			if err == nil && len(projects) > 0 {
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(projects)
				return
			}
		} else {
			// Member user: return only projects they are assigned to or have node permissions in
			uPerms, err := h.rbacSvc.GetUserWithPermissions(claims.UserID)
			if err == nil && uPerms != nil {
				allowedProjIDs := make(map[string]bool)
				for _, pm := range uPerms.Projects {
					allowedProjIDs[pm.ProjectID] = true
				}
				for _, np := range uPerms.NodePermissions {
					if np.ProjectID != nil && *np.ProjectID != "" {
						allowedProjIDs[*np.ProjectID] = true
					}
				}
				out := make([]*apps.Project, 0, len(allowedProjIDs))
				allProjs, _ := h.projectService.GetAll()
				if len(allProjs) > 0 {
					for _, p := range allProjs {
						if allowedProjIDs[p.ID] {
							out = append(out, p)
						}
					}
				} else {
					for pid := range allowedProjIDs {
						if p, err := h.projectService.GetByID(pid); err == nil && p != nil {
							out = append(out, p)
						}
					}
				}
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(out)
				return
			}
		}
	}

	projects, err := h.projectService.GetByUser(claims.UserID)
	if err != nil {
		log.Printf("[ERROR] list projects: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "could not list projects")
		return
	}
	if projects == nil {
		projects = []*apps.Project{}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(projects)
}

func (h *ProjectHandler) Create(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if h.rbacSvc != nil && !checkAdminAccess(r.Context(), h.rbacSvc, claims.UserID) {
		response.RespondError(w, http.StatusForbidden, "forbidden: only administrators can create projects")
		return
	}

	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == "" {
		response.RespondError(w, http.StatusBadRequest, "name is required")
		return
	}
	p, err := h.projectService.Create(claims.UserID, req.Name)
	if err != nil {
		log.Printf("[ERROR] create project: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "could not create project")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(p)
}

func (h *ProjectHandler) Get(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	id := chi.URLParam(r, "id")
	p, err := h.projectService.GetByID(id)
	if err != nil {
		if errors.Is(err, apps.ErrProjectNotFound) {
			response.RespondError(w, http.StatusNotFound, "project not found")
			return
		}
		response.RespondError(w, http.StatusInternalServerError, "could not get project")
		return
	}

	allowed := p.UserID == claims.UserID
	if !allowed && h.rbacSvc != nil {
		isAdmin, isMember, _ := h.rbacSvc.CanAccessProject(r.Context(), claims.UserID, id)
		allowed = isAdmin || isMember
	}
	if !allowed {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(p)
}

func (h *ProjectHandler) Update(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	id := chi.URLParam(r, "id")
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == "" {
		response.RespondError(w, http.StatusBadRequest, "name is required")
		return
	}

	var p *apps.Project
	var err error
	if h.rbacSvc != nil && checkAdminAccess(r.Context(), h.rbacSvc, claims.UserID) {
		p, err = h.projectService.UpdateAsAdmin(id, req.Name)
	} else {
		p, err = h.projectService.Update(id, claims.UserID, req.Name)
	}
	if err != nil {
		if errors.Is(err, apps.ErrProjectNotFound) {
			response.RespondError(w, http.StatusNotFound, "project not found")
			return
		}
		if errors.Is(err, apps.ErrUnauthorized) {
			response.RespondError(w, http.StatusForbidden, "forbidden")
			return
		}
		response.RespondError(w, http.StatusInternalServerError, "could not update project")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(p)
}

func (h *ProjectHandler) Delete(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	id := chi.URLParam(r, "id")
	var err error
	if h.rbacSvc != nil && checkAdminAccess(r.Context(), h.rbacSvc, claims.UserID) {
		err = h.projectService.DeleteAsAdmin(id)
	} else {
		err = h.projectService.Delete(id, claims.UserID)
	}
	if err != nil {
		if errors.Is(err, apps.ErrProjectNotFound) {
			response.RespondError(w, http.StatusNotFound, "project not found")
			return
		}
		if errors.Is(err, apps.ErrUnauthorized) {
			response.RespondError(w, http.StatusForbidden, "forbidden")
			return
		}
		response.RespondError(w, http.StatusInternalServerError, "could not delete project")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *ProjectHandler) canManageProject(ctx context.Context, userID string, p *apps.Project) bool {
	if p != nil && p.UserID == userID {
		return true
	}
	return checkAdminAccess(ctx, h.rbacSvc, userID)
}

func (h *ProjectHandler) AssignNode(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	projectID := chi.URLParam(r, "id")
	nodeID := chi.URLParam(r, "nodeId")

	p, err := h.projectService.GetByID(projectID)
	if err != nil {
		if errors.Is(err, apps.ErrProjectNotFound) {
			response.RespondError(w, http.StatusNotFound, "project not found")
			return
		}
		response.RespondError(w, http.StatusInternalServerError, "could not get project")
		return
	}
	if !h.canManageProject(r.Context(), claims.UserID, p) {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return
	}

	if err := h.nodeService.AssignToProject(nodeID, projectID); err != nil {
		log.Printf("[ERROR] assign node to project: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "could not assign node")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *ProjectHandler) RemoveNode(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	projectID := chi.URLParam(r, "id")
	nodeID := chi.URLParam(r, "nodeId")

	p, err := h.projectService.GetByID(projectID)
	if err != nil {
		if errors.Is(err, apps.ErrProjectNotFound) {
			response.RespondError(w, http.StatusNotFound, "project not found")
			return
		}
		response.RespondError(w, http.StatusInternalServerError, "could not get project")
		return
	}
	if !h.canManageProject(r.Context(), claims.UserID, p) {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return
	}

	// Only detach the node from this project: without this check, managing any project would allow
	// detaching a node from a different project (revoking the access its members inherit).
	n, err := h.nodeService.GetByID(nodeID)
	if err != nil || n == nil || n.ProjectID == nil || *n.ProjectID != projectID {
		response.RespondError(w, http.StatusNotFound, "node not found in this project")
		return
	}

	if err := h.nodeService.RemoveFromProject(nodeID); err != nil {
		log.Printf("[ERROR] remove node from project: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "could not remove node")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ListMembers lists all users assigned to a project and their node permissions within the project.
// GET /v1/projects/{id}/members
func (h *ProjectHandler) ListMembers(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if h.rbacSvc == nil {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode([]any{})
		return
	}

	projectID := chi.URLParam(r, "id")
	p, err := h.projectService.GetByID(projectID)
	if err != nil {
		if errors.Is(err, apps.ErrProjectNotFound) {
			response.RespondError(w, http.StatusNotFound, "project not found")
			return
		}
		response.RespondError(w, http.StatusInternalServerError, "could not get project")
		return
	}
	if !h.canManageProject(r.Context(), claims.UserID, p) {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return
	}

	members, err := h.rbacSvc.ListProjectMembers(projectID)
	if err != nil {
		log.Printf("[ERROR] list project members %s: %v", projectID, err)
		response.RespondError(w, http.StatusInternalServerError, "could not list project members")
		return
	}
	if members == nil {
		members = []*identity.ProjectMemberDetail{}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(members)
}

type assignProjectMemberReq struct {
	UserID             string                              `json:"user_id"`
	DefaultRole        string                              `json:"default_role"`
	AllNodes           bool                                `json:"all_nodes"`
	DefaultPermissions []string                            `json:"default_permissions,omitempty"`
	NodePermissions    []identity.NodePermissionGrantInput `json:"node_permissions,omitempty"`
}

// AssignMember assigns or updates a user in a project along with optional node permissions.
// POST /v1/projects/{id}/members
func (h *ProjectHandler) AssignMember(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if h.rbacSvc == nil {
		response.RespondError(w, http.StatusServiceUnavailable, "rbac service unavailable")
		return
	}

	projectID := chi.URLParam(r, "id")
	p, err := h.projectService.GetByID(projectID)
	if err != nil {
		if errors.Is(err, apps.ErrProjectNotFound) {
			response.RespondError(w, http.StatusNotFound, "project not found")
			return
		}
		response.RespondError(w, http.StatusInternalServerError, "could not get project")
		return
	}
	if !h.canManageProject(r.Context(), claims.UserID, p) {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return
	}

	var req assignProjectMemberReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.UserID == "" {
		response.RespondError(w, http.StatusBadRequest, "user_id is required")
		return
	}

	if err := h.rbacSvc.AssignProjectMember(claims.UserID, projectID, req.UserID, req.DefaultRole, req.AllNodes, req.DefaultPermissions, req.NodePermissions); err != nil {
		if errors.Is(err, identity.ErrUserNotFound) || errors.Is(err, identity.ErrNodeNotFound) {
			response.RespondError(w, http.StatusNotFound, err.Error())
			return
		}
		if errors.Is(err, identity.ErrNodeNotInProject) {
			response.RespondError(w, http.StatusBadRequest, err.Error())
			return
		}
		log.Printf("[ERROR] assign project member: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "could not assign project member")
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// RemoveMember removes a user from a project and revokes their node permissions in that project.
// DELETE /v1/projects/{id}/members/{userId}
func (h *ProjectHandler) RemoveMember(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if h.rbacSvc == nil {
		response.RespondError(w, http.StatusServiceUnavailable, "rbac service unavailable")
		return
	}

	projectID := chi.URLParam(r, "id")
	targetUserID := chi.URLParam(r, "userId")
	p, err := h.projectService.GetByID(projectID)
	if err != nil {
		if errors.Is(err, apps.ErrProjectNotFound) {
			response.RespondError(w, http.StatusNotFound, "project not found")
			return
		}
		response.RespondError(w, http.StatusInternalServerError, "could not get project")
		return
	}
	if !h.canManageProject(r.Context(), claims.UserID, p) {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return
	}

	if err := h.rbacSvc.RemoveProjectMember(projectID, targetUserID); err != nil {
		log.Printf("[ERROR] remove project member: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "could not remove project member")
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// nodePerm returns the route-level node authorization middleware (see requireNodePerm).
// Assigning a node to (or removing it from) a project changes who inherits access to it, so the caller
// must control the node itself, not only the project.
func (h *ProjectHandler) nodePerm(perm string) func(http.Handler) http.Handler {
	return requireNodePerm(func() *identity.RBACService { return h.rbacSvc }, perm)
}
