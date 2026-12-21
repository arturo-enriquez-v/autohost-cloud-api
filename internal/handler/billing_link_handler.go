// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
	"github.com/arturo/autohost-cloud-api/internal/platform/billingticket"
	"github.com/go-chi/chi/v5"
)

// The billing service lives at BILLING_URL. Signed-in users get a link there carrying a ticket signed with
// BILLING_SERVICE_TOKEN (see billingticket), so the service knows who they are without their session.
// Without both variables the routes do not exist.

// CheckBillingLinkConfig reports a BILLING_URL that is not an absolute http(s) URL, or that is set
// without a usable BILLING_SERVICE_TOKEN to sign the tickets with.
func CheckBillingLinkConfig() error {
	raw := strings.TrimSpace(os.Getenv("BILLING_URL"))
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return errors.New("BILLING_URL must be an absolute http(s) URL")
	}
	if len(billingSecret()) < middleware.MinServiceTokenLength {
		return errors.New("BILLING_URL needs BILLING_SERVICE_TOKEN to sign the links")
	}
	return nil
}

func billingSecret() string { return strings.TrimSpace(os.Getenv("BILLING_SERVICE_TOKEN")) }

// billingURL is BILLING_URL without a trailing slash, or "" while links are off.
func billingURL() string {
	if CheckBillingLinkConfig() != nil {
		return ""
	}
	return strings.TrimRight(strings.TrimSpace(os.Getenv("BILLING_URL")), "/")
}

// LinkRoutes mounts at /v1/billing.
func (h *InternalBillingHandler) LinkRoutes() chi.Router {
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if billingURL() == "" {
				response.RespondError(w, http.StatusNotFound, "not found")
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	// A link works for whoever opens it, so only a browser session gets one: not API tokens, nor MCP.
	r.Use(middleware.Auth, middleware.RequireSession)
	r.Post("/link", h.CreateLink)
	return r
}

type billingLinkResponse struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
}

// POST /v1/billing/link  {"action": "checkout", "plan_id": "pro"} or {"action": "portal"}
func (h *InternalBillingHandler) CreateLink(w http.ResponseWriter, r *http.Request) {
	userID, ok := middleware.RequireUserID(w, r)
	if !ok {
		return
	}
	var in struct {
		Action string `json:"action"`
		PlanID string `json:"plan_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	in.PlanID = strings.TrimSpace(in.PlanID)
	switch in.Action {
	case billingticket.ActionCheckout:
		if in.PlanID == "" {
			response.RespondError(w, http.StatusBadRequest, "plan_id required")
			return
		}
		if _, err := h.plans.GetPlan(in.PlanID); errors.Is(err, identity.ErrPlanNotFound) {
			response.RespondError(w, http.StatusBadRequest, "unknown plan_id")
			return
		} else if err != nil {
			log.Printf("[ERROR] billing link: load plan %q: %v", in.PlanID, err)
			response.RespondError(w, http.StatusInternalServerError, "internal error")
			return
		}
	case billingticket.ActionPortal:
		in.PlanID = ""
	default:
		response.RespondError(w, http.StatusBadRequest, "action must be checkout or portal")
		return
	}

	u, found := h.user(w, userID)
	if !found {
		return
	}
	if !u.IsActive {
		response.RespondError(w, http.StatusForbidden, "account disabled")
		return
	}
	c := billingticket.Claims{UserID: u.ID, Email: u.Email, Action: in.Action, Target: in.PlanID}
	if u.Name != nil {
		c.Name = *u.Name
	}
	if u.PlanID != nil {
		c.PlanID = *u.PlanID
	}
	now := time.Now()
	ticket, err := billingticket.Sign(billingSecret(), c, now)
	if err != nil {
		log.Printf("[ERROR] billing link: sign ticket for user %s: %v", userID, err)
		response.RespondError(w, http.StatusInternalServerError, "internal error")
		return
	}
	response.RespondJSON(w, http.StatusOK, billingLinkResponse{
		URL:       fmt.Sprintf("%s/start?ticket=%s", billingURL(), url.QueryEscape(ticket)),
		ExpiresAt: now.Add(billingticket.TTL).UTC().Truncate(time.Second),
	})
}
