// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"

	"github.com/arturo/autohost-cloud-api/internal/core/apps"
	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/jobs"
	"github.com/arturo/autohost-cloud-api/internal/dispatcher"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
	"github.com/go-chi/chi/v5"
)

// InstallAppParams is the JSON payload the agent receives for marketplace installs.
type InstallAppParams struct {
	AppName string            `json:"app_name"`
	Compose string            `json:"compose"`
	Env     map[string]string `json:"env"`
	Devices []string          `json:"devices,omitempty"`
	CapAdd  []string          `json:"cap_add,omitempty"`
	PUID    string            `json:"puid,omitempty"`
	PGID    string            `json:"pgid,omitempty"`
}

// MarketplaceHandler handles marketplace app listing and deployment.
type MarketplaceHandler struct {
	jobService      *jobs.JobService
	marketplaceRepo apps.MarketplaceRepository
	dispatcher      dispatcher.ParamDispatcher
	rbacSvc         *identity.RBACService
}

func (h *MarketplaceHandler) SetRBACService(rbac *identity.RBACService) {
	h.rbacSvc = rbac
}

func NewMarketplaceHandler(
	jobService *jobs.JobService,
	marketplaceRepo apps.MarketplaceRepository,
	disp dispatcher.ParamDispatcher,
) *MarketplaceHandler {
	return &MarketplaceHandler{
		jobService:      jobService,
		marketplaceRepo: marketplaceRepo,
		dispatcher:      disp,
	}
}

func (h *MarketplaceHandler) Routes() chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.Auth)
	r.Get("/apps", h.ListApps)
	r.Post("/apps/deploy", h.DeployApp)
	r.With(h.nodePerm(identity.PermContainersRead)).Get("/apps/node/{nodeID}", h.ListNodeApps)
	return r
}

// ListApps returns the static app catalog.
// GET /v1/marketplace/apps
func (h *MarketplaceHandler) ListApps(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(apps.Catalog)
}

// deployAppRequest is the payload from the dashboard.
type deployAppRequest struct {
	NodeID  string            `json:"node_id"`
	AppName string            `json:"app_name"`
	Compose string            `json:"compose,omitempty"`
	EnvVars map[string]string `json:"env_vars"`
	Devices []string          `json:"devices,omitempty"`
	CapAdd  []string          `json:"cap_add,omitempty"`
	PUID    string            `json:"puid,omitempty"`
	PGID    string            `json:"pgid,omitempty"`
}

// DeployApp downloads the compose template from R2 (or uses inline compose), injects env vars,
// creates a job and dispatches it to the agent.
// POST /v1/marketplace/apps/deploy
func (h *MarketplaceHandler) DeployApp(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	var req deployAppRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.NodeID == "" || req.AppName == "" {
		response.RespondError(w, http.StatusBadRequest, "node_id and app_name are required")
		return
	}

	if ok, err := h.rbacSvc.HasNodePermission(r.Context(), claims.UserID, req.NodeID, identity.PermContainersDeploy); err != nil || !ok {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return
	}

	if err := apps.ValidateCapabilities(req.CapAdd); err != nil {
		// Built from the request and fixed text only, safe to return.
		response.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := apps.ValidateDevices(req.Devices); err != nil {
		// Built from the request and fixed text only, safe to return.
		response.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}

	var composeStr string
	env := req.EnvVars
	if req.Compose != "" {
		composeStr = req.Compose
	} else {
		// Validate the app is in the catalog.
		entry, ok := apps.GetCatalogEntry(req.AppName)
		if !ok {
			response.RespondError(w, http.StatusBadRequest, fmt.Sprintf("app %q not found in catalog", req.AppName))
			return
		}

		resolved, err := entry.ResolveEnv(req.EnvVars)
		switch {
		case errors.Is(err, apps.ErrMissingAppSetting), errors.Is(err, apps.ErrInvalidAppSetting):
			// Built from the catalog keys only, safe to return.
			response.RespondError(w, http.StatusBadRequest, err.Error())
			return
		case err != nil:
			log.Printf("[ERROR] marketplace: resolve settings (%s): %v", req.AppName, err)
			response.RespondError(w, http.StatusInternalServerError, "internal error")
			return
		}
		env = resolved

		// Retrieve compose template from local or embedded self-hosted catalog.
		composeContent, err := apps.GetAppTemplate(req.AppName)
		if err != nil {
			log.Printf("[ERROR] marketplace: fetch template (%s): %v", req.AppName, err)
			response.RespondError(w, http.StatusInternalServerError, fmt.Sprintf("could not fetch app template for %q", req.AppName))
			return
		}
		composeStr = composeContent
	}

	// Build the JSON params to send to the agent (and persist in the DB).
	installParams := InstallAppParams{
		AppName: req.AppName,
		Compose: composeStr,
		Env:     env,
		Devices: req.Devices,
		CapAdd:  req.CapAdd,
		PUID:    req.PUID,
		PGID:    req.PGID,
	}
	paramsBytes, err := json.Marshal(installParams)
	if err != nil {
		log.Printf("[ERROR] marketplace: marshal params: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "internal error")
		return
	}
	paramsJSON := string(paramsBytes)

	// Create the tracking record.
	mApp, err := h.marketplaceRepo.Create(&apps.MarketplaceApp{
		NodeID:  req.NodeID,
		AppName: req.AppName,
		Status:  apps.StatusInstalling,
	})
	if err != nil {
		log.Printf("[ERROR] marketplace: create app record: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "could not create marketplace record")
		return
	}

	// Create the job — params are persisted so the node can receive them on reconnect.
	j, err := h.jobService.DispatchWithParams(req.NodeID, "marketplace.install", jobs.CommandTypeInstallApp, paramsJSON)
	if err != nil {
		log.Printf("[ERROR] marketplace: dispatch job: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "could not create job")
		return
	}

	// Link job to marketplace app record.
	if err := h.marketplaceRepo.UpdateJobID(mApp.ID, j.ID); err != nil {
		log.Printf("[WARN] marketplace: update job_id on app %s: %v", mApp.ID, err)
	}

	if err := h.dispatcher.DispatchJobWithParams(
		req.NodeID, j.ID, "marketplace.install",
		jobs.CommandTypeInstallApp, paramsJSON,
	); err != nil {
		log.Printf("[WARN] marketplace: node %s not connected, job %s will be dispatched on reconnect: %v", req.NodeID, j.ID, err)
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]any{
		"marketplace_app_id": mApp.ID,
		"job_id":             j.ID,
		"app_name":           req.AppName,
		"status":             mApp.Status,
	})
}

// ListNodeApps returns all marketplace apps deployed on a node.
// GET /v1/marketplace/apps/node/{nodeID}
func (h *MarketplaceHandler) ListNodeApps(w http.ResponseWriter, r *http.Request) {
	nodeID := chi.URLParam(r, "nodeID")
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if ok, err := h.rbacSvc.HasNodePermission(r.Context(), claims.UserID, nodeID, identity.PermContainersRead); err != nil || !ok {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return
	}
	apps, err := h.marketplaceRepo.FindByNodeID(nodeID)
	if err != nil {
		log.Printf("[ERROR] marketplace: list node apps: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "could not list apps")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(apps)
}

// nodePerm returns the route-level node authorization middleware (see requireNodePerm).
func (h *MarketplaceHandler) nodePerm(perm string) func(http.Handler) http.Handler {
	return requireNodePerm(func() *identity.RBACService { return h.rbacSvc }, perm)
}
