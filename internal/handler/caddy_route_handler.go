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

	"github.com/arturo/autohost-cloud-api/internal/core/apps"
	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/jobs"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
	"github.com/arturo/autohost-cloud-api/internal/dispatcher"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/go-chi/chi/v5"
)

// CaddyRouteHandler manages Caddy reverse-proxy routes for a node.
type CaddyRouteHandler struct {
	service    *apps.CaddyRouteService
	jobService *jobs.JobService
	dispatcher dispatcher.ParamDispatcher
	nodeSvc    *node.NodeService
	rbacSvc    *identity.RBACService
}

func (h *CaddyRouteHandler) SetRBACService(rbac *identity.RBACService) {
	h.rbacSvc = rbac
}

func NewCaddyRouteHandler(
	service *apps.CaddyRouteService,
	jobService *jobs.JobService,
	disp dispatcher.ParamDispatcher,
	nodeSvc *node.NodeService,
) *CaddyRouteHandler {
	return &CaddyRouteHandler{
		service:    service,
		jobService: jobService,
		dispatcher: disp,
		nodeSvc:    nodeSvc,
	}
}

func (h *CaddyRouteHandler) Routes() chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.Auth)
	r.With(h.nodePerm(identity.PermNetworkRead)).Get("/{nodeId}", h.List)
	r.With(h.nodePerm(identity.PermNetworkManage)).Put("/{nodeId}", h.Upsert)
	r.With(h.nodePerm(identity.PermNetworkManage)).Delete("/{nodeId}/{domain}", h.Delete)
	return r
}

// List returns all Caddy routes stored for the given node.
// GET /v1/caddy-routes/{nodeId}
func (h *CaddyRouteHandler) List(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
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
		if !checkNodeAccess(r.Context(), h.rbacSvc, n, claims.UserID, identity.PermNetworkRead) {
			response.RespondError(w, http.StatusForbidden, "forbidden")
			return
		}
	}

	routes, err := h.service.ListByNode(nodeID)
	if err != nil {
		log.Printf("[ERROR] list caddy routes for node %s: %v", nodeID, err)
		response.RespondError(w, http.StatusInternalServerError, "could not list caddy routes")
		return
	}
	if routes == nil {
		routes = []*apps.CaddyRoute{}
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(routes)
}

type upsertCaddyRouteRequest struct {
	Domain   string `json:"domain"`
	Upstream string `json:"upstream"`
	TLSMode  string `json:"tls_mode"` // "auto", "internal", "http_only"
}

// Upsert creates or updates a Caddy reverse-proxy route and dispatches it to the agent.
// PUT /v1/caddy-routes/{nodeId}
func (h *CaddyRouteHandler) Upsert(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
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
		if !checkNodeAccess(r.Context(), h.rbacSvc, n, claims.UserID, identity.PermNetworkManage) {
			response.RespondError(w, http.StatusForbidden, "forbidden")
			return
		}
	}

	var req upsertCaddyRouteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	req.Domain = strings.ToLower(strings.TrimSpace(req.Domain))
	req.Upstream = strings.TrimSpace(req.Upstream)
	if req.Domain == "" || req.Upstream == "" {
		response.RespondError(w, http.StatusBadRequest, "domain and upstream are required")
		return
	}
	tlsMode := strings.ToLower(strings.TrimSpace(req.TLSMode))
	if tlsMode == "" {
		tlsMode = "auto"
	}
	if tlsMode != "auto" && tlsMode != "internal" && tlsMode != "http_only" {
		response.RespondError(w, http.StatusBadRequest, "invalid tls_mode: must be auto, internal, or http_only")
		return
	}

	// Persist the route in the DB.
	saved, err := h.service.Upsert(&apps.CaddyRoute{
		NodeID:   nodeID,
		UserID:   claims.UserID,
		Domain:   req.Domain,
		Upstream: req.Upstream,
		TLSMode:  tlsMode,
	})
	if err != nil {
		log.Printf("[ERROR] upsert caddy route for node %s: %v", nodeID, err)
		response.RespondError(w, http.StatusInternalServerError, "could not save caddy route")
		return
	}

	h.dispatchCaddyJob(nodeID, "caddy.upsert-route", map[string]string{
		"domain":   req.Domain,
		"upstream": req.Upstream,
		"tls_mode": tlsMode,
	})

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(saved)
}

// Delete removes a Caddy route from the DB and asks the agent to delete it on the node.
// DELETE /v1/caddy-routes/{nodeId}/{domain}
func (h *CaddyRouteHandler) Delete(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	nodeID := chi.URLParam(r, "nodeId")
	// Domains are stored lowercased (see Upsert).
	domain := strings.ToLower(strings.TrimSpace(chi.URLParam(r, "domain")))

	if h.nodeSvc != nil {
		n, err := h.nodeSvc.GetByID(nodeID)
		if err != nil || n == nil {
			response.RespondError(w, http.StatusNotFound, "node not found")
			return
		}
		if !checkNodeAccess(r.Context(), h.rbacSvc, n, claims.UserID, identity.PermNetworkManage) {
			response.RespondError(w, http.StatusForbidden, "forbidden")
			return
		}
	}

	if err := h.service.Delete(nodeID, domain); err != nil {
		if errors.Is(err, apps.ErrCaddyRouteNotFound) {
			response.RespondError(w, http.StatusNotFound, "route not found")
			return
		}
		log.Printf("[ERROR] delete caddy route %s for node %s: %v", domain, nodeID, err)
		response.RespondError(w, http.StatusInternalServerError, "could not delete caddy route")
		return
	}

	h.dispatchCaddyJob(nodeID, "caddy.delete-route", map[string]string{"domain": domain})

	w.WriteHeader(http.StatusNoContent)
}

// dispatchCaddyJob records a Caddy job with its params (so it can be re-sent if the node is offline) and
// sends it to the agent. Failures are logged: the route is already saved and the job stays pending.
func (h *CaddyRouteHandler) dispatchCaddyJob(nodeID, command string, params map[string]string) {
	if h.jobService == nil {
		return
	}
	raw, _ := json.Marshal(params)
	j, err := h.jobService.DispatchWithParams(nodeID, command, jobs.CommandTypeDefault, string(raw))
	if err != nil {
		log.Printf("[WARN] create %s job for node %s: %v", command, nodeID, err)
		return
	}
	if h.dispatcher == nil {
		return
	}
	if err := h.dispatcher.DispatchJobWithParams(nodeID, j.ID, command, jobs.CommandTypeDefault, string(raw)); err != nil {
		log.Printf("[WARN] dispatch %s to node %s: %v", command, nodeID, err)
	}
}

// nodePerm returns the route-level node authorization middleware (see requireNodePerm).
func (h *CaddyRouteHandler) nodePerm(perm string) func(http.Handler) http.Handler {
	return requireNodePerm(func() *identity.RBACService { return h.rbacSvc }, perm)
}
