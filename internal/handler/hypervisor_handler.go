// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"encoding/json"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
	grpcserver "github.com/arturo/autohost-cloud-api/internal/grpc"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
)

// HypervisorHandler exposes the virtualization capacity reported by a node's
// agent (KVM + libvirt). Only the node owner can read it.
type HypervisorHandler struct {
	grpc    *grpcserver.NodeAgentServer
	nodeSvc *node.NodeService
	rbacSvc *identity.RBACService
}

func NewHypervisorHandler(grpc *grpcserver.NodeAgentServer, nodeSvc *node.NodeService) *HypervisorHandler {
	return &HypervisorHandler{grpc: grpc, nodeSvc: nodeSvc}
}

func (h *HypervisorHandler) SetRBACService(rbac *identity.RBACService) {
	h.rbacSvc = rbac
}

func (h *HypervisorHandler) Routes() http.Handler {
	r := chi.NewRouter()
	r.Group(func(protected chi.Router) {
		protected.Use(middleware.Auth)
		protected.With(h.nodePerm(identity.PermVMsRead)).Get("/{nodeId}", h.get)
	})
	return r
}

type hypervisorResponse struct {
	// Reported is false when the agent never announced hypervisor support
	// (regular node, or agent not connected since the feature was added).
	Reported bool                       `json:"reported"`
	Info     *grpcserver.HypervisorInfo `json:"info,omitempty"`
}

// get handles GET /v1/hypervisors/{nodeId}.
func (h *HypervisorHandler) get(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	nodeID := chi.URLParam(r, "nodeId")

	if h.nodeSvc != nil {
		n, err := h.nodeSvc.GetByID(nodeID)
		if err != nil || n == nil {
			response.RespondError(w, http.StatusNotFound, "node not found")
			return
		}
		if !checkNodeAccess(r.Context(), h.rbacSvc, n, claims.UserID, identity.PermVMsRead) {
			response.RespondError(w, http.StatusForbidden, "forbidden")
			return
		}
	}

	resp := hypervisorResponse{}
	if h.grpc != nil {
		if info, ok := h.grpc.GetHypervisorInfo(r.Context(), nodeID); ok {
			resp.Reported = true
			resp.Info = info
		}
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// nodePerm returns the route-level node authorization middleware (see requireNodePerm).
func (h *HypervisorHandler) nodePerm(perm string) func(http.Handler) http.Handler {
	return requireNodePerm(func() *identity.RBACService { return h.rbacSvc }, perm)
}
