// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
	"log"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/network"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
	grpcserver "github.com/arturo/autohost-cloud-api/internal/grpc"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
)

// NodeNetworkHandler handles agent ingestion and frontend reads of
// network stats (interface counters + listening ports).
type NodeNetworkHandler struct {
	svc     *network.NetworkStatService
	nodeSvc *node.NodeService
	grpc    *grpcserver.NodeAgentServer
	rbacSvc *identity.RBACService
}

func (h *NodeNetworkHandler) SetRBACService(rbac *identity.RBACService) {
	h.rbacSvc = rbac
}

func NewNodeNetworkHandler(svc *network.NetworkStatService, nodeSvc *node.NodeService, grpc *grpcserver.NodeAgentServer) *NodeNetworkHandler {
	return &NodeNetworkHandler{svc: svc, nodeSvc: nodeSvc, grpc: grpc}
}

func (h *NodeNetworkHandler) Routes(nodeAuthMiddleware func(http.Handler) http.Handler) chi.Router {
	r := chi.NewRouter()

	// Agent → POST /v1/agent/network-stats (authenticated with node token)
	r.Group(func(nodeAuth chi.Router) {
		if nodeAuthMiddleware != nil {
			nodeAuth.Use(nodeAuthMiddleware)
		}
		nodeAuth.Post("/", h.IngestStats)
	})

	return r
}

// NodeRoutes returns routes mounted under /v1/node-network/{nodeId}
// and protected by user JWT.
func (h *NodeNetworkHandler) NodeRoutes() chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.Auth)
	r.With(h.nodePerm(identity.PermNetworkRead)).Get("/{nodeId}", h.GetLatest)
	return r
}

// IngestStats receives the POST from the agent and stores the snapshot.
func (h *NodeNetworkHandler) IngestStats(w http.ResponseWriter, r *http.Request) {
	nodeToken := middleware.GetNodeToken(r.Context())
	if nodeToken == nil {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	var payload network.IngestPayload
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid body")
		return
	}

	if err := h.svc.Ingest(r.Context(), nodeToken.NodeID, &payload); err != nil {
		log.Printf("[ERROR] ingest network stats for node %s: %v", nodeToken.NodeID, err)
		response.RespondError(w, http.StatusInternalServerError, "internal error")
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// GetLatest returns the latest network snapshot for a node (user-facing).
func (h *NodeNetworkHandler) GetLatest(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	nodeID := chi.URLParam(r, "nodeId")
	if nodeID == "" {
		response.RespondError(w, http.StatusBadRequest, "missing nodeId")
		return
	}

	if h.nodeSvc != nil {
		n, err := h.nodeSvc.GetByID(nodeID)
		if err != nil || n == nil {
			response.RespondError(w, http.StatusNotFound, "node not found")
			return
		}
		if !checkNodeAccess(r.Context(), h.rbacSvc, n, claims.UserID, identity.PermNetworkRead) {
			response.RespondError(w, http.StatusForbidden, "forbidden")
			return
		}
	}

	// Try on-demand retrieval from connected agent via gRPC
	if h.grpc != nil && h.grpc.IsNodeConnected(nodeID) {
		ctxReq, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		snap, err := h.grpc.RequestNetworkStats(ctxReq, nodeID)
		if err == nil && snap != nil {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(snap)
			return
		}
		log.Printf("[WARN] on-demand network stats for node %s failed (%v), falling back to DB", nodeID, err)
	}

	snap, err := h.svc.GetLatest(r.Context(), nodeID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// Return empty payload when no data yet
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(&network.NodeNetworkStats{NodeID: nodeID})
			return
		}
		log.Printf("[ERROR] get network stats for node %s: %v", nodeID, err)
		response.RespondError(w, http.StatusInternalServerError, "internal error")
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(snap)
}

// nodePerm returns the route-level node authorization middleware (see requireNodePerm).
func (h *NodeNetworkHandler) nodePerm(perm string) func(http.Handler) http.Handler {
	return requireNodePerm(func() *identity.RBACService { return h.rbacSvc }, perm)
}
