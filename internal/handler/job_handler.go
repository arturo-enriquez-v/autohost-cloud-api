// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"encoding/json"
	"fmt"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
	"log"
	"net/http"
	"strings"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/jobs"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
	"github.com/arturo/autohost-cloud-api/internal/dispatcher"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/go-chi/chi/v5"
)

// JobHandler handles job dispatch and status queries.
type JobHandler struct {
	jobService          *jobs.JobService
	dispatcher          dispatcher.NodeDispatcher
	containerSettingSvc *node.ContainerSettingService
	rbacSvc             *identity.RBACService
}

func (h *JobHandler) SetRBACService(rbac *identity.RBACService) {
	h.rbacSvc = rbac
}

func NewJobHandler(
	jobService *jobs.JobService,
	disp dispatcher.NodeDispatcher,
	containerSettingSvc *node.ContainerSettingService,
) *JobHandler {
	return &JobHandler{
		jobService:          jobService,
		dispatcher:          disp,
		containerSettingSvc: containerSettingSvc,
	}
}

func (h *JobHandler) Routes() chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.Auth)
	r.Post("/", h.Dispatch)
	r.Get("/{id}", h.GetJob)
	r.With(h.nodePerm(identity.PermJobsRead)).Get("/node/{nodeID}", h.ListByNode)
	return r
}

// dispatchJobRequest is the payload from the dashboard.
type dispatchJobRequest struct {
	NodeID      string           `json:"node_id"`
	CommandName string           `json:"command_name"`
	CommandType jobs.CommandType `json:"command_type"` // "default" | "custom"
	Params      string           `json:"params,omitempty"`
}

// Dispatch creates a pending job and sends an execute_job message to the node.
// POST /v1/jobs
func (h *JobHandler) Dispatch(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	var req dispatchJobRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.NodeID == "" || req.CommandName == "" {
		response.RespondError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	// Only allow-listed commands can be dispatched directly, each with its own required permission.
	requiredPerm, policyErr := jobs.ResolveUserJobPermission(req.CommandName, req.Params)
	if policyErr != nil {
		response.RespondError(w, http.StatusBadRequest, policyErr.Error())
		return
	}
	if h.rbacSvc == nil {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return
	}
	if ok, err := h.rbacSvc.HasNodePermission(r.Context(), claims.UserID, req.NodeID, requiredPerm); err != nil || !ok {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return
	}

	// Validate whether container action is locked
	if strings.HasPrefix(req.CommandName, "container.") {
		parts := strings.Split(req.CommandName, ".")
		if len(parts) >= 3 && (parts[1] == "start" || parts[1] == "stop" || parts[1] == "restart" || parts[1] == "remove") {
			containerName := strings.Join(parts[2:], ".")
			if h.containerSettingSvc != nil && h.containerSettingSvc.IsContainerLocked(r.Context(), req.NodeID, containerName) {
				response.RespondError(w, http.StatusForbidden, fmt.Sprintf("action blocked: container '%s' is locked", containerName))
				return
			}
		}
	}

	var j *jobs.Job
	var err error
	if req.Params != "" {
		j, err = h.jobService.DispatchWithParams(req.NodeID, req.CommandName, req.CommandType, req.Params)
	} else {
		j, err = h.jobService.Dispatch(req.NodeID, req.CommandName, req.CommandType)
	}
	if err != nil {
		log.Printf("[ERROR] dispatch job: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "could not create job")
		return
	}

	var dispatchErr error
	if pd, ok := h.dispatcher.(dispatcher.ParamDispatcher); ok && req.Params != "" {
		dispatchErr = pd.DispatchJobWithParams(req.NodeID, j.ID, j.CommandName, j.CommandType, req.Params)
	} else {
		dispatchErr = h.dispatcher.DispatchJob(req.NodeID, j.ID, j.CommandName, j.CommandType)
	}

	if dispatchErr != nil {
		log.Printf("[WARN] node %s not connected, job %s stays pending: %v", req.NodeID, j.ID, dispatchErr)
		// Job stays pending – future: queue and push on reconnect.
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(j)
}

// GetJob returns the current status of a job.
// GET /v1/jobs/{id}
func (h *JobHandler) GetJob(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	id := chi.URLParam(r, "id")
	j, err := h.jobService.GetByID(id)
	if err != nil {
		if err == jobs.ErrJobNotFound {
			response.RespondError(w, http.StatusNotFound, "job not found")
			return
		}
		response.RespondError(w, http.StatusInternalServerError, "could not get job")
		return
	}
	// Job output can contain sensitive data: require jobs:read on the job's node.
	// Respond 404 (not 403) so job IDs of other tenants cannot be probed.
	if h.rbacSvc == nil {
		response.RespondError(w, http.StatusNotFound, "job not found")
		return
	}
	if ok, err := h.rbacSvc.HasNodePermission(r.Context(), claims.UserID, j.NodeID, identity.PermJobsRead); err != nil || !ok {
		response.RespondError(w, http.StatusNotFound, "job not found")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(j)
}

// ListByNode lists all jobs for a node.
// GET /v1/jobs/node/{nodeID}
func (h *JobHandler) ListByNode(w http.ResponseWriter, r *http.Request) {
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
	jobs, err := h.jobService.ListByNode(nodeID)
	if err != nil {
		log.Printf("[ERROR] list jobs: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "could not list jobs")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(jobs)
}

// nodePerm returns the route-level node authorization middleware (see requireNodePerm).
func (h *JobHandler) nodePerm(perm string) func(http.Handler) http.Handler {
	return requireNodePerm(func() *identity.RBACService { return h.rbacSvc }, perm)
}
