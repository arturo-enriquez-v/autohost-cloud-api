// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"net/http"

	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
	"github.com/arturo/autohost-cloud-api/internal/platform/experimental"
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
	// Experimental maps every experimental feature to whether it is enabled.
	Experimental map[string]bool `json:"experimental"`
}

// Get lists the experimental features and whether each is enabled.
// GET /v1/features
func (h *FeaturesHandler) Get(w http.ResponseWriter, r *http.Request) {
	response.RespondJSON(w, http.StatusOK, featuresResponse{Experimental: experimental.Status()})
}
