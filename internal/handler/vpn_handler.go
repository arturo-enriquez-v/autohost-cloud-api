// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"encoding/json"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
	"log"
	"net/http"

	"github.com/arturo/autohost-cloud-api/internal/core/node"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/go-chi/chi/v5"
)

// VPNHandler receives the VPN address that agents obtain when they join Headscale.
type VPNHandler struct {
	nodeSvc *node.NodeService
}

func NewVPNHandler(nodeSvc *node.NodeService) *VPNHandler {
	return &VPNHandler{nodeSvc: nodeSvc}
}

func (h *VPNHandler) Routes(nodeAuthMiddleware func(http.Handler) http.Handler) chi.Router {
	r := chi.NewRouter()

	r.Group(func(nodeAuth chi.Router) {
		if nodeAuthMiddleware != nil {
			nodeAuth.Use(nodeAuthMiddleware)
		}
		nodeAuth.Post("/status", h.UpdateVPNStatus)
	})

	return r
}

func (h *VPNHandler) UpdateVPNStatus(w http.ResponseWriter, r *http.Request) {
	nodeToken := middleware.GetNodeToken(r.Context())
	if nodeToken == nil {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	var req struct {
		IPVPN string `json:"ip_vpn"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	ipVPN, err := normalizeVPNAddress(req.IPVPN)
	if err != nil {
		response.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}
	req.IPVPN = ipVPN

	if err := h.nodeSvc.UpdateVPNIP(nodeToken.NodeID, req.IPVPN); err != nil {
		log.Printf("[ERROR] update vpn ip for node %s: %v", nodeToken.NodeID, err)
		response.RespondError(w, http.StatusInternalServerError, "could not update vpn status")
		return
	}

	log.Printf("📌 VPN status updated for node %s -> ip_vpn: %q", nodeToken.NodeID, req.IPVPN)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]string{
		"status": "ok",
		"ip_vpn": req.IPVPN,
	})
}
