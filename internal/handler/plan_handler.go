// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// PlanHandler exposes each user's usage and limits, and the admin endpoints that manage plans.
type PlanHandler struct {
	service *identity.PlanService
	rbac    *identity.RBACService
}

func NewPlanHandler(service *identity.PlanService, rbac *identity.RBACService) *PlanHandler {
	return &PlanHandler{service: service, rbac: rbac}
}

func (h *PlanHandler) Routes() chi.Router {
	r := chi.NewRouter()

	r.Group(func(r chi.Router) {
		r.Use(middleware.Auth)
		r.Get("/", h.GetUsage)
		r.Get("/usage", h.GetUsage)
	})

	return r
}

// GetUsage godoc
// GET /v1/usage (and GET /v1/plans/usage)
// Returns the authenticated user's current resource utilization figures.
func (h *PlanHandler) GetUsage(w http.ResponseWriter, r *http.Request) {
	userID, ok := middleware.RequireUserID(w, r)
	if !ok {
		return
	}
	usage, err := h.service.GetUsage(userID)
	if err != nil {
		log.Printf("[ERROR] plan usage for user %s: %v", userID, err)
		response.RespondError(w, http.StatusInternalServerError, "failed to retrieve usage")
		return
	}
	response.RespondJSON(w, http.StatusOK, usage)
}

// AdminRoutes mounts at /v1/admin: plan management and plan assignment, for admins only.
func (h *PlanHandler) AdminRoutes() chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.Auth)
	r.Use(h.requireAdmin)
	r.Get("/plans", h.ListPlans)
	r.Post("/plans", h.CreatePlan)
	r.Get("/plans/{planId}", h.GetPlan)
	r.Put("/plans/{planId}", h.UpdatePlan)
	r.Delete("/plans/{planId}", h.DeletePlan)
	r.Put("/users/{userId}/plan", h.SetUserPlan)
	return r
}

func (h *PlanHandler) requireAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		userID, ok := middleware.RequireUserID(w, r)
		if !ok {
			return
		}
		if !checkAdminAccess(r.Context(), h.rbac, userID) {
			response.RespondError(w, http.StatusForbidden, "forbidden: admin only")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// GET /v1/admin/plans
func (h *PlanHandler) ListPlans(w http.ResponseWriter, r *http.Request) {
	plans, err := h.service.ListPlans()
	if err != nil {
		log.Printf("[ERROR] list plans: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "could not list plans")
		return
	}
	response.RespondJSON(w, http.StatusOK, plans)
}

// GET /v1/admin/plans/{planId}
func (h *PlanHandler) GetPlan(w http.ResponseWriter, r *http.Request) {
	plan, err := h.service.GetPlan(chi.URLParam(r, "planId"))
	if err != nil {
		writePlanError(w, "get plan", err)
		return
	}
	response.RespondJSON(w, http.StatusOK, plan)
}

// POST /v1/admin/plans
func (h *PlanHandler) CreatePlan(w http.ResponseWriter, r *http.Request) {
	var in identity.PlanInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid json body")
		return
	}
	plan, err := h.service.CreatePlan(in)
	if err != nil {
		writePlanError(w, "create plan", err)
		return
	}
	response.RespondJSON(w, http.StatusCreated, plan)
}

// PUT /v1/admin/plans/{planId}
func (h *PlanHandler) UpdatePlan(w http.ResponseWriter, r *http.Request) {
	var in identity.PlanInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid json body")
		return
	}
	plan, err := h.service.UpdatePlan(chi.URLParam(r, "planId"), in)
	if err != nil {
		writePlanError(w, "update plan", err)
		return
	}
	response.RespondJSON(w, http.StatusOK, plan)
}

// DELETE /v1/admin/plans/{planId}
func (h *PlanHandler) DeletePlan(w http.ResponseWriter, r *http.Request) {
	if err := h.service.DeletePlan(chi.URLParam(r, "planId")); err != nil {
		writePlanError(w, "delete plan", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// PUT /v1/admin/users/{userId}/plan  {"plan_id": "free"} (null or "" removes the plan)
func (h *PlanHandler) SetUserPlan(w http.ResponseWriter, r *http.Request) {
	var in struct {
		PlanID *string `json:"plan_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid json body")
		return
	}
	userID := chi.URLParam(r, "userId")
	if _, err := uuid.Parse(userID); err != nil {
		response.RespondError(w, http.StatusNotFound, "user not found")
		return
	}
	planID := ""
	if in.PlanID != nil {
		planID = *in.PlanID
	}
	if err := h.service.SetUserPlan(userID, planID); err != nil {
		if errors.Is(err, identity.ErrPlanNotFound) {
			response.RespondError(w, http.StatusBadRequest, "unknown plan_id")
			return
		}
		writePlanError(w, "set user plan", err)
		return
	}
	var out struct {
		UserID string  `json:"user_id"`
		PlanID *string `json:"plan_id"`
	}
	out.UserID = userID
	if planID != "" {
		out.PlanID = &planID
	}
	response.RespondJSON(w, http.StatusOK, out)
}

func writePlanError(w http.ResponseWriter, action string, err error) {
	switch {
	case errors.Is(err, identity.ErrInvalidPlan):
		response.RespondError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, identity.ErrPlanNotFound):
		response.RespondError(w, http.StatusNotFound, "plan not found")
	case errors.Is(err, identity.ErrUserNotFound):
		response.RespondError(w, http.StatusNotFound, "user not found")
	case errors.Is(err, identity.ErrPlanExists):
		response.RespondError(w, http.StatusConflict, err.Error())
	case errors.Is(err, identity.ErrPlanInUse):
		response.RespondError(w, http.StatusConflict, "plan is assigned to users: move them to another plan first")
	default:
		log.Printf("[ERROR] %s: %v", action, err)
		response.RespondError(w, http.StatusInternalServerError, "internal error")
	}
}
