// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/network"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
)

// nodeTunnels is the part of network.NodeTunnelService the handler uses.
type nodeTunnels interface {
	Get(nodeID string) (*network.NodeTunnelView, error)
	StartLogin(nodeID string) (*network.NodeTunnelView, error)
	Disconnect(nodeID string) (*network.NodeTunnelView, error)
	UpsertRoute(nodeID string, in network.NodeTunnelRouteInput) (*network.NodeTunnelView, error)
	DeleteRoute(nodeID, hostname string) (*network.NodeTunnelView, error)
}

// NodeTunnelHandler serves the Cloudflare Tunnel that runs on a node with the user's own Cloudflare account
// (/v1/nodes/{nodeId}/cloudflare-tunnel).
type NodeTunnelHandler struct {
	tunnels nodeTunnels
	rbacSvc *identity.RBACService
}

func NewNodeTunnelHandler(svc *network.NodeTunnelService) *NodeTunnelHandler {
	return &NodeTunnelHandler{tunnels: svc}
}

func (h *NodeTunnelHandler) SetRBACService(rbac *identity.RBACService) { h.rbacSvc = rbac }

// NodeScopedRoutes is mounted under /nodes/{nodeId}/cloudflare-tunnel.
func (h *NodeTunnelHandler) NodeScopedRoutes() http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.Auth)
	r.With(h.nodePerm(identity.PermNetworkRead)).Get("/", h.get)
	r.With(h.nodePerm(identity.PermNetworkManage)).Post("/login", h.login)
	r.With(h.nodePerm(identity.PermNetworkManage)).Post("/disconnect", h.disconnect)
	r.With(h.nodePerm(identity.PermNetworkManage)).Put("/routes", h.upsertRoute)
	r.With(h.nodePerm(identity.PermNetworkManage)).Delete("/routes/{hostname}", h.deleteRoute)
	return r
}

func (h *NodeTunnelHandler) nodePerm(perm string) func(http.Handler) http.Handler {
	return requireNodePerm(func() *identity.RBACService { return h.rbacSvc }, perm)
}

// allowed repeats the route-level check (defense in depth); a missing node or a failed check deny.
func (h *NodeTunnelHandler) allowed(w http.ResponseWriter, r *http.Request, perm string) (string, bool) {
	claims := middleware.GetClaims(r.Context())
	nodeID := nodeIDParam(r)
	if claims == nil || h.rbacSvc == nil {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return "", false
	}
	ok, err := h.rbacSvc.HasNodePermission(r.Context(), claims.UserID, nodeID, perm)
	if err != nil {
		log.Printf("[AUTHZ] permission check %s on node %s for user %s failed: %v", perm, nodeID, claims.UserID, err)
	}
	if err != nil || !ok {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return "", false
	}
	return nodeID, true
}

func (h *NodeTunnelHandler) respond(w http.ResponseWriter, nodeID string, status int, view *network.NodeTunnelView, err error) {
	switch {
	case err == nil:
		response.RespondJSON(w, status, view)
	case errors.Is(err, network.ErrNodeTunnelNodeOffline):
		response.RespondError(w, http.StatusConflict, "the node is not connected")
	case errors.Is(err, network.ErrNodeTunnelRouteNotFound):
		response.RespondError(w, http.StatusNotFound, "route not found")
	case errors.Is(err, network.ErrNodeTunnelInvalidRoute), errors.Is(err, network.ErrNodeTunnelReservedPort),
		errors.Is(err, network.ErrNodeTunnelHostOutOfZone), errors.Is(err, network.ErrNodeTunnelTooManyRoutes):
		// These messages are built by the service from the request and the zone; nothing internal.
		response.RespondError(w, http.StatusBadRequest, err.Error())
	default:
		log.Printf("[ERROR] node tunnel %s: %v", nodeID, err)
		response.RespondError(w, http.StatusInternalServerError, "could not update the node's tunnel")
	}
}

// get returns the node's tunnel and routes, and asks the node for a fresh status if the stored one is old.
func (h *NodeTunnelHandler) get(w http.ResponseWriter, r *http.Request) {
	nodeID, ok := h.allowed(w, r, identity.PermNetworkRead)
	if !ok {
		return
	}
	view, err := h.tunnels.Get(nodeID)
	h.respond(w, nodeID, http.StatusOK, view, err)
}

// login asks the node to start a Cloudflare login; the link arrives with the node's next status.
func (h *NodeTunnelHandler) login(w http.ResponseWriter, r *http.Request) {
	nodeID, ok := h.allowed(w, r, identity.PermNetworkManage)
	if !ok {
		return
	}
	view, err := h.tunnels.StartLogin(nodeID)
	h.respond(w, nodeID, http.StatusAccepted, view, err)
}

// disconnect removes the node's tunnel, its DNS records and the Cloudflare login, and forgets its routes.
func (h *NodeTunnelHandler) disconnect(w http.ResponseWriter, r *http.Request) {
	nodeID, ok := h.allowed(w, r, identity.PermNetworkManage)
	if !ok {
		return
	}
	view, err := h.tunnels.Disconnect(nodeID)
	h.respond(w, nodeID, http.StatusAccepted, view, err)
}

type upsertNodeTunnelRouteRequest struct {
	Hostname      string `json:"hostname"`
	Port          int    `json:"port"`
	ContainerName string `json:"container_name"`
}

// upsertRoute publishes a hostname on a local port of the node (or changes its port).
func (h *NodeTunnelHandler) upsertRoute(w http.ResponseWriter, r *http.Request) {
	nodeID, ok := h.allowed(w, r, identity.PermNetworkManage)
	if !ok {
		return
	}
	var req upsertNodeTunnelRouteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	claims := middleware.GetClaims(r.Context())
	view, err := h.tunnels.UpsertRoute(nodeID, network.NodeTunnelRouteInput{
		Hostname: req.Hostname, Port: req.Port, ContainerName: req.ContainerName, UserID: claims.UserID,
	})
	h.respond(w, nodeID, http.StatusOK, view, err)
}

// deleteRoute stops publishing a hostname.
func (h *NodeTunnelHandler) deleteRoute(w http.ResponseWriter, r *http.Request) {
	nodeID, ok := h.allowed(w, r, identity.PermNetworkManage)
	if !ok {
		return
	}
	view, err := h.tunnels.DeleteRoute(nodeID, chi.URLParam(r, "hostname"))
	h.respond(w, nodeID, http.StatusOK, view, err)
}
