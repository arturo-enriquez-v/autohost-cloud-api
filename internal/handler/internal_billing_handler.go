// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// InternalBillingHandler serves the billing service (subscriptions on a hosted server): it reads plans and
// users and moves users between plans. It is authenticated with BILLING_SERVICE_TOKEN, not a user session,
// and does not exist while that token is not configured.
type InternalBillingHandler struct {
	plans *identity.PlanService
	auth  *identity.AuthService
}

func NewInternalBillingHandler(plans *identity.PlanService, auth *identity.AuthService) *InternalBillingHandler {
	return &InternalBillingHandler{plans: plans, auth: auth}
}

// Routes mounts at /v1/internal.
func (h *InternalBillingHandler) Routes() chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.RequireServiceToken)
	r.Get("/plans", h.ListPlans)
	r.Get("/users/{userId}", h.GetUser)
	r.Put("/users/{userId}/plan", h.SetUserPlan)
	return r
}

type internalUser struct {
	ID       string  `json:"id"`
	Email    string  `json:"email"`
	Name     *string `json:"name"`
	Role     string  `json:"role"`
	IsActive bool    `json:"is_active"`
	PlanID   *string `json:"plan_id"`
}

// GET /v1/internal/plans
func (h *InternalBillingHandler) ListPlans(w http.ResponseWriter, r *http.Request) {
	plans, err := h.plans.ListPlans()
	if err != nil {
		log.Printf("[ERROR] internal: list plans: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "internal error")
		return
	}
	response.RespondJSON(w, http.StatusOK, plans)
}

// GET /v1/internal/users/{userId}
func (h *InternalBillingHandler) GetUser(w http.ResponseWriter, r *http.Request) {
	u, ok := h.user(w, chi.URLParam(r, "userId"))
	if !ok {
		return
	}
	response.RespondJSON(w, http.StatusOK, u)
}

// PUT /v1/internal/users/{userId}/plan  {"plan_id": "pro"}
//
// Unlike the admin endpoint, plan_id is required: a user without a plan has no limits, so a billing
// mistake must not be able to leave one that way.
func (h *InternalBillingHandler) SetUserPlan(w http.ResponseWriter, r *http.Request) {
	var in struct {
		PlanID string `json:"plan_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || strings.TrimSpace(in.PlanID) == "" {
		response.RespondError(w, http.StatusBadRequest, "plan_id required")
		return
	}
	userID := chi.URLParam(r, "userId")
	if _, err := uuid.Parse(userID); err != nil {
		response.RespondError(w, http.StatusNotFound, "user not found")
		return
	}
	err := h.plans.SetUserPlan(userID, in.PlanID)
	switch {
	case errors.Is(err, identity.ErrPlanNotFound):
		response.RespondError(w, http.StatusBadRequest, "unknown plan_id")
		return
	case errors.Is(err, identity.ErrUserNotFound):
		response.RespondError(w, http.StatusNotFound, "user not found")
		return
	case err != nil:
		log.Printf("[ERROR] internal: set plan of user %s: %v", userID, err)
		response.RespondError(w, http.StatusInternalServerError, "internal error")
		return
	}
	log.Printf("[INFO] billing service moved user %s to plan %s", userID, strings.TrimSpace(in.PlanID))
	u, ok := h.user(w, userID)
	if !ok {
		return
	}
	response.RespondJSON(w, http.StatusOK, u)
}

// user loads a user with their plan, or writes the error response.
func (h *InternalBillingHandler) user(w http.ResponseWriter, userID string) (*internalUser, bool) {
	if _, err := uuid.Parse(userID); err != nil {
		response.RespondError(w, http.StatusNotFound, "user not found")
		return nil, false
	}
	u, err := h.auth.GetByID(userID)
	if err == nil && u == nil {
		err = identity.ErrUserNotFound
	}
	var up *identity.UserPlan
	if err == nil {
		up, err = h.plans.GetUserPlan(userID)
	}
	if errors.Is(err, identity.ErrUserNotFound) {
		response.RespondError(w, http.StatusNotFound, "user not found")
		return nil, false
	}
	if err != nil {
		log.Printf("[ERROR] internal: load user %s: %v", userID, err)
		response.RespondError(w, http.StatusInternalServerError, "internal error")
		return nil, false
	}
	out := &internalUser{ID: u.ID, Email: u.Email, Name: u.Name, Role: u.Role, IsActive: u.IsActive}
	if up != nil && up.Plan != nil {
		out.PlanID = &up.Plan.ID
	}
	return out, true
}
