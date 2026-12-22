// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"log"
	"net/http"
	"sort"

	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
	"github.com/arturo/autohost-cloud-api/internal/platform/experimental"
	"github.com/arturo/autohost-cloud-api/internal/platform/servertunnel"
	"github.com/go-chi/chi/v5"
)

// FeaturesHandler tells clients which optional features this server offers.
type FeaturesHandler struct{}

func NewFeaturesHandler() *FeaturesHandler { return &FeaturesHandler{} }

func (h *FeaturesHandler) Routes() chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.Auth)
	r.Get("/", h.Get)
	return r
}

type featuresResponse struct {
	// Experimental maps every experimental feature to whether the caller can use it: the server offers it
	// and the caller's plan includes it.
	Experimental map[string]bool `json:"experimental"`
	// UpgradeRequired lists the features the server offers but the caller's plan does not include.
	UpgradeRequired []string `json:"upgrade_required"`
	// ServerCloudflareTunnel is whether the API runs its own Cloudflare Tunnel (/v1/cloudflare-tunnel).
	ServerCloudflareTunnel bool `json:"server_cloudflare_tunnel"`
}

// Get lists the experimental features and whether the caller can use each.
// GET /v1/features
func (h *FeaturesHandler) Get(w http.ResponseWriter, r *http.Request) {
	userID, ok := middleware.RequireUserID(w, r)
	if !ok {
		return
	}
	out := featuresResponse{
		Experimental: experimental.Status(), UpgradeRequired: []string{}, ServerCloudflareTunnel: servertunnel.Enabled(),
	}
	for key, on := range out.Experimental {
		if !on {
			continue
		}
		has, err := planLimits.HasFeature(userID, key)
		if err != nil {
			log.Printf("[ERROR] features: plan of user %s: %v", userID, err)
			response.RespondError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if !has {
			out.Experimental[key] = false
			out.UpgradeRequired = append(out.UpgradeRequired, key)
		}
	}
	sort.Strings(out.UpgradeRequired)
	response.RespondJSON(w, http.StatusOK, out)
}
