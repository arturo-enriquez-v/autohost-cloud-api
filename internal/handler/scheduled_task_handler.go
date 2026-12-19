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

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/jobs"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/go-chi/chi/v5"
)

type ScheduledTaskHandler struct {
	service *jobs.ScheduledTaskService
	nodeSvc *node.NodeService
	rbac    *identity.RBACService
}

func NewScheduledTaskHandler(service *jobs.ScheduledTaskService) *ScheduledTaskHandler {
	return &ScheduledTaskHandler{service: service}
}

func (h *ScheduledTaskHandler) SetRBACService(rbac *identity.RBACService, nodeSvc *node.NodeService) {
	h.rbac = rbac
	h.nodeSvc = nodeSvc
}

func (h *ScheduledTaskHandler) Routes() chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.Auth)
	r.Get("/", h.List)
	r.Post("/", h.Create)
	r.Put("/{id}", h.Update)
	r.Delete("/{id}", h.Delete)
	r.Patch("/{id}/toggle", h.Toggle)
	return r
}

// List returns all scheduled tasks owned by the authenticated user.
// GET /v1/scheduled-tasks
func (h *ScheduledTaskHandler) List(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	tasks, err := h.service.ListByUserID(claims.UserID)
	if err != nil {
		log.Printf("[ERROR] list scheduled tasks: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "could not list tasks")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(tasks)
}

type createTaskRequest struct {
	NodeID          string            `json:"node_id"`
	CommandID       string            `json:"command_id"`
	CommandName     string            `json:"command_name"`
	ScheduleType    jobs.ScheduleType `json:"schedule_type"`
	IntervalSeconds *int              `json:"interval_seconds"`
	RunAtTime       *string           `json:"run_at_time"`
	Enabled         *bool             `json:"enabled"`
}

// Create registers a new scheduled task.
// POST /v1/scheduled-tasks
func (h *ScheduledTaskHandler) Create(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	var req createTaskRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.NodeID == "" || req.CommandID == "" || req.CommandName == "" || req.ScheduleType == "" {
		response.RespondError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if h.nodeSvc != nil {
		if _, status := checkNodeIDAccess(r.Context(), h.rbac, h.nodeSvc, req.NodeID, claims.UserID, identity.PermJobsManage); status != http.StatusOK {
			response.RespondError(w, status, "forbidden")
			return
		}
	}
	if status, msg := h.authorizeScheduledCommand(r.Context(), claims.UserID, req.NodeID, req.CommandName); status != http.StatusOK {
		response.RespondError(w, status, msg)
		return
	}

	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	task := &jobs.ScheduledTask{
		UserID:          claims.UserID,
		NodeID:          req.NodeID,
		CommandID:       req.CommandID,
		CommandName:     req.CommandName,
		ScheduleType:    req.ScheduleType,
		IntervalSeconds: req.IntervalSeconds,
		RunAtTime:       req.RunAtTime,
		Enabled:         enabled,
	}

	release, ok := acquireLimit(w, claims.UserID, identity.ResourceScheduledTasks, 1)
	defer release()
	if !ok {
		return
	}
	created, err := h.service.Create(task)
	if err != nil {
		if errors.Is(err, jobs.ErrInvalidTaskData) {
			response.RespondError(w, http.StatusBadRequest, err.Error())
			return
		}
		log.Printf("[ERROR] create scheduled task: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "could not create task")
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(created)
}

type updateTaskRequest struct {
	CommandID       string            `json:"command_id"`
	CommandName     string            `json:"command_name"`
	ScheduleType    jobs.ScheduleType `json:"schedule_type"`
	IntervalSeconds *int              `json:"interval_seconds"`
	RunAtTime       *string           `json:"run_at_time"`
	Enabled         bool              `json:"enabled"`
}

// authorizeScheduledCommand applies the same allow-list as POST /v1/jobs (scheduled tasks never carry
// params) and checks the caller holds the permission the command requires on the node.
func (h *ScheduledTaskHandler) authorizeScheduledCommand(ctx context.Context, userID, nodeID, commandName string) (int, string) {
	perm, err := jobs.ResolveUserJobPermission(commandName, "")
	if err != nil {
		return http.StatusBadRequest, err.Error()
	}
	if h.rbac == nil {
		return http.StatusForbidden, "forbidden"
	}
	if ok, err := h.rbac.HasNodePermission(ctx, userID, nodeID, perm); err != nil || !ok {
		return http.StatusForbidden, "forbidden"
	}
	return http.StatusOK, ""
}

// Update modifies an existing scheduled task.
// PUT /v1/scheduled-tasks/{id}
func (h *ScheduledTaskHandler) Update(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	id := chi.URLParam(r, "id")

	existing, err := h.service.FindByID(id)
	if err != nil {
		if errors.Is(err, jobs.ErrTaskNotFound) {
			response.RespondError(w, http.StatusNotFound, "not found")
			return
		}
		response.RespondError(w, http.StatusInternalServerError, "could not fetch task")
		return
	}
	if existing.UserID != claims.UserID {
		response.RespondError(w, http.StatusNotFound, "not found")
		return
	}

	var req updateTaskRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.CommandID == "" || req.CommandName == "" || req.ScheduleType == "" {
		response.RespondError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if status, msg := h.authorizeScheduledCommand(r.Context(), claims.UserID, existing.NodeID, req.CommandName); status != http.StatusOK {
		response.RespondError(w, status, msg)
		return
	}

	existing.CommandID = req.CommandID
	existing.CommandName = req.CommandName
	existing.ScheduleType = req.ScheduleType
	existing.IntervalSeconds = req.IntervalSeconds
	existing.RunAtTime = req.RunAtTime
	existing.Enabled = req.Enabled

	updated, err := h.service.Update(existing)
	if err != nil {
		if errors.Is(err, jobs.ErrInvalidTaskData) {
			response.RespondError(w, http.StatusBadRequest, err.Error())
			return
		}
		log.Printf("[ERROR] update scheduled task: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "could not update task")
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(updated)
}

// Delete removes a scheduled task.
// DELETE /v1/scheduled-tasks/{id}
func (h *ScheduledTaskHandler) Delete(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	id := chi.URLParam(r, "id")
	task, err := h.service.FindByID(id)
	if err != nil {
		if errors.Is(err, jobs.ErrTaskNotFound) {
			response.RespondError(w, http.StatusNotFound, "not found")
			return
		}
		response.RespondError(w, http.StatusInternalServerError, "could not fetch task")
		return
	}
	if task.UserID != claims.UserID {
		response.RespondError(w, http.StatusNotFound, "not found")
		return
	}

	if err := h.service.Delete(id); err != nil {
		log.Printf("[ERROR] delete scheduled task: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "could not delete task")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Toggle enables or disables a scheduled task.
// PATCH /v1/scheduled-tasks/{id}/toggle
func (h *ScheduledTaskHandler) Toggle(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil || claims.UserID == "" {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	id := chi.URLParam(r, "id")

	task, err := h.service.FindByID(id)
	if err != nil {
		if errors.Is(err, jobs.ErrTaskNotFound) {
			response.RespondError(w, http.StatusNotFound, "not found")
			return
		}
		response.RespondError(w, http.StatusInternalServerError, "could not fetch task")
		return
	}
	if task.UserID != claims.UserID {
		response.RespondError(w, http.StatusNotFound, "not found")
		return
	}

	task.Enabled = !task.Enabled
	// Enabling makes the task run on the caller's behalf again: they must still be allowed to run it.
	if task.Enabled {
		if status, msg := h.authorizeScheduledCommand(r.Context(), claims.UserID, task.NodeID, task.CommandName); status != http.StatusOK {
			response.RespondError(w, status, msg)
			return
		}
	}
	updated, err := h.service.Update(task)
	if err != nil {
		log.Printf("[ERROR] toggle scheduled task: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "could not toggle task")
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(updated)
}
