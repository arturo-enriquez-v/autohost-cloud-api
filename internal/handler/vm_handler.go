// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"encoding/json"
	"errors"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
	"log"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/infra"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
)

type VMHandler struct {
	vmService *infra.VMService
	rbacSvc   *identity.RBACService
}

func NewVMHandler(vmService *infra.VMService) *VMHandler {
	return &VMHandler{vmService: vmService}
}

func (h *VMHandler) SetRBACService(rbac *identity.RBACService) {
	h.rbacSvc = rbac
}

// NodeScopedVMRoutes is mounted under /nodes/{nodeId}/vms, where the node ID comes from the parent route.
func (h *VMHandler) NodeScopedVMRoutes() http.Handler {
	r := chi.NewRouter()
	r.Group(func(protected chi.Router) {
		protected.Use(middleware.Auth)
		protected.With(h.nodePerm(identity.PermVMsManage)).Post("/", h.createVM)
		protected.With(h.nodePerm(identity.PermVMsRead)).Get("/", h.listVMs)
	})
	return r
}

// VMRoutes mounts global routes scoped by VM ID (/vms/{vmId}).
func (h *VMHandler) VMRoutes() http.Handler {
	r := chi.NewRouter()
	r.Group(func(protected chi.Router) {
		protected.Use(middleware.Auth)
		protected.Get("/{vmId}", h.getVM)
		protected.Post("/{vmId}/actions", h.actionVM)
		protected.Delete("/{vmId}", h.deleteVM)
	})
	return r
}

func (h *VMHandler) createVM(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	nodeID := chi.URLParam(r, "nodeId")
	if nodeID == "" {
		response.RespondError(w, http.StatusBadRequest, "missing node ID")
		return
	}

	ownerID := claims.UserID
	if ok, err := h.rbacSvc.HasNodePermission(r.Context(), claims.UserID, nodeID, identity.PermVMsManage); err != nil || !ok {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return
	}
	ownerID = h.vmService.ResolveHostOwnerID(nodeID, claims.UserID)

	var req infra.CreateVMRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	created, err := h.vmService.CreateVM(r.Context(), nodeID, ownerID, req)
	if err != nil {
		writeVMError(w, "create vm", err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(created)
}

func (h *VMHandler) listVMs(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	nodeID := chi.URLParam(r, "nodeId")
	ownerID := claims.UserID
	if ok, err := h.rbacSvc.HasNodePermission(r.Context(), claims.UserID, nodeID, identity.PermVMsRead); err != nil || !ok {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return
	}
	ownerID = h.vmService.ResolveHostOwnerID(nodeID, claims.UserID)

	list, err := h.vmService.ListByHost(r.Context(), nodeID, ownerID)
	if err != nil {
		writeVMError(w, "list vms", err)
		return
	}

	if list == nil {
		list = []*infra.VM{}
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(list)
}

func (h *VMHandler) getVM(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	vmID := chi.URLParam(r, "vmId")
	if h.rbacSvc != nil {
		v, err := h.vmService.GetByIDUnchecked(r.Context(), vmID)
		if err != nil || v == nil {
			response.RespondError(w, http.StatusNotFound, "vm not found")
			return
		}
		if ok, err := h.rbacSvc.HasNodePermission(r.Context(), claims.UserID, v.HostNodeID, identity.PermVMsRead); err != nil || !ok {
			response.RespondError(w, http.StatusForbidden, "forbidden")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
		return
	}

	v, err := h.vmService.GetByID(r.Context(), vmID, claims.UserID)
	if err != nil {
		writeVMError(w, "get vm", err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (h *VMHandler) actionVM(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	vmID := chi.URLParam(r, "vmId")
	var body struct {
		Action string `json:"action"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Action == "" {
		response.RespondError(w, http.StatusBadRequest, "invalid action body")
		return
	}

	ownerID := claims.UserID
	if h.rbacSvc != nil {
		v, err := h.vmService.GetByIDUnchecked(r.Context(), vmID)
		if err != nil || v == nil {
			response.RespondError(w, http.StatusNotFound, "vm not found")
			return
		}
		reqPerm := identity.PermVMsAction
		if strings.EqualFold(strings.TrimSpace(body.Action), "destroy") {
			reqPerm = identity.PermVMsManage
		}
		if ok, err := h.rbacSvc.HasNodePermission(r.Context(), claims.UserID, v.HostNodeID, reqPerm); err != nil || !ok {
			response.RespondError(w, http.StatusForbidden, "forbidden")
			return
		}
		ownerID = v.OwnerID
	}

	if err := h.vmService.ActionVM(r.Context(), vmID, ownerID, body.Action); err != nil {
		writeVMError(w, "vm action", err)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok", "action": body.Action})
}

func (h *VMHandler) deleteVM(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	vmID := chi.URLParam(r, "vmId")
	ownerID := claims.UserID
	if h.rbacSvc != nil {
		v, err := h.vmService.GetByIDUnchecked(r.Context(), vmID)
		if err != nil || v == nil {
			response.RespondError(w, http.StatusNotFound, "vm not found")
			return
		}
		if ok, err := h.rbacSvc.HasNodePermission(r.Context(), claims.UserID, v.HostNodeID, identity.PermVMsManage); err != nil || !ok {
			response.RespondError(w, http.StatusForbidden, "forbidden")
			return
		}
		ownerID = v.OwnerID
	}

	if err := h.vmService.ActionVM(r.Context(), vmID, ownerID, "destroy"); err != nil {
		writeVMError(w, "delete vm", err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// writeVMError maps VM service errors to HTTP statuses. Validation errors keep their message; unexpected
// errors (database, job dispatch) are logged and answered with a generic message.
func writeVMError(w http.ResponseWriter, op string, err error) {
	switch {
	case errors.Is(err, infra.ErrVMInvalidSpecs), errors.Is(err, infra.ErrVMUnsupportedAction):
		response.RespondError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, infra.ErrVMNotFound), errors.Is(err, infra.ErrHostNodeNotFound):
		response.RespondError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, infra.ErrVMAlreadyExists):
		response.RespondError(w, http.StatusConflict, err.Error())
	case errors.Is(err, infra.ErrVMUnauthorized):
		response.RespondError(w, http.StatusForbidden, "forbidden")
	default:
		log.Printf("[ERROR] %s: %v", op, err)
		response.RespondError(w, http.StatusInternalServerError, "internal error")
	}
}

// nodePerm returns the route-level node authorization middleware (see requireNodePerm).
func (h *VMHandler) nodePerm(perm string) func(http.Handler) http.Handler {
	return requireNodePerm(func() *identity.RBACService { return h.rbacSvc }, perm)
}
