// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
	"github.com/arturo/autohost-cloud-api/internal/platform"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type NodeAlertHandler struct {
	service     *node.NodeAlertService
	nodeService *node.NodeService
	rbacSvc     *identity.RBACService
	bots        *identity.TelegramBotService
	send        func(botToken, chatID, message string) error
	limiter     *middleware.RateLimiter
}

func NewNodeAlertHandler(service *node.NodeAlertService, nodeService *node.NodeService, bots *identity.TelegramBotService) *NodeAlertHandler {
	return &NodeAlertHandler{service: service, nodeService: nodeService, bots: bots, send: platform.SendTelegramMessage, limiter: telegramTestLimiter}
}

func (h *NodeAlertHandler) SetRBACService(rbac *identity.RBACService) {
	h.rbacSvc = rbac
}

// SetTelegramSender replaces how test messages are sent (tests use a fake).
func (h *NodeAlertHandler) SetTelegramSender(send func(botToken, chatID, message string) error) {
	h.send = send
}

func (h *NodeAlertHandler) Routes() chi.Router {
	r := chi.NewRouter()
	r.With(middleware.Auth, h.nodePerm(identity.PermAlertsRead)).Get("/{nodeId}", h.GetByNode)
	r.With(middleware.Auth, h.nodePerm(identity.PermAlertsManage)).Put("/{nodeId}", h.UpsertByNode)
	r.With(middleware.Auth, h.nodePerm(identity.PermAlertsManage)).Post("/{nodeId}/test", h.TestByNode)
	return r
}

func (h *NodeAlertHandler) GetByNode(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	nodeID := chi.URLParam(r, "nodeId")

	// Verify the requesting user has alerts:read permission on this node.
	n, err := h.nodeService.GetByID(nodeID)
	if err != nil || n == nil || !checkNodeAccess(r.Context(), h.rbacSvc, n, claims.UserID, identity.PermAlertsRead) {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return
	}

	alert, err := h.service.FindByNodeID(nodeID)
	if err != nil {
		if errors.Is(err, node.ErrNodeAlertNotFound) {
			// Return empty config (node has no alerts configured yet)
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(&node.NodeAlert{NodeID: nodeID, AlertOnBackupFailure: true})
			return
		}
		response.RespondError(w, http.StatusInternalServerError, "could not fetch alert config")
		return
	}

	// The token itself is never sent; users who may change the config see which one is saved.
	if checkNodeAccess(r.Context(), h.rbacSvc, n, claims.UserID, identity.PermAlertsManage) {
		alert.TelegramBotTokenHint = identity.TokenHint(alert.TelegramBotToken)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(alert)
}

type upsertAlertRequest struct {
	TelegramBotID    *string  `json:"telegram_bot_id"`
	TelegramBotToken string   `json:"telegram_bot_token"`
	TelegramChatID   string   `json:"telegram_chat_id"`
	CPUThreshold     *float32 `json:"cpu_threshold"`
	RAMThreshold     *float32 `json:"ram_threshold"`
	DiskThreshold    *float32 `json:"disk_threshold"`
	AlertOnOffline   bool     `json:"alert_on_offline"`
	// Omitted: keep the saved value, or on (the default) for a new config.
	AlertOnBackupFailure *bool `json:"alert_on_backup_failure"`
}

func (h *NodeAlertHandler) UpsertByNode(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	nodeID := chi.URLParam(r, "nodeId")

	// Verify the requesting user has alerts:manage permission on this node.
	n, err := h.nodeService.GetByID(nodeID)
	if err != nil || n == nil || !checkNodeAccess(r.Context(), h.rbacSvc, n, claims.UserID, identity.PermAlertsManage) {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return
	}

	var req upsertAlertRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.RespondError(w, http.StatusBadRequest, "bad request")
		return
	}
	if (req.TelegramBotToken != "" && !telegramBotTokenRe.MatchString(req.TelegramBotToken)) ||
		(req.TelegramChatID != "" && !telegramChatIDRe.MatchString(req.TelegramChatID)) {
		response.RespondError(w, http.StatusBadRequest, "invalid bot token or chat id format")
		return
	}

	existing, err := h.service.FindByNodeID(nodeID)
	if err != nil && !errors.Is(err, node.ErrNodeAlertNotFound) {
		log.Printf("[ERROR] node-alerts: load config of %s: %v", nodeID, err)
		response.RespondError(w, http.StatusInternalServerError, "could not save alert config")
		return
	}
	if req.TelegramBotID != nil && *req.TelegramBotID != "" {
		// A saved bot is one of the caller's, or the one the node already uses (e.g. the owner's bot, kept
		// by a member who only changes thresholds). Anyone else's would send alerts through their bot.
		keeps := existing != nil && existing.TelegramBotID != nil && *existing.TelegramBotID == *req.TelegramBotID
		if !keeps && !h.ownsBot(*req.TelegramBotID, claims.UserID) {
			response.RespondError(w, http.StatusBadRequest, "telegram bot not found")
			return
		}
	} else if req.TelegramBotToken == "" && req.TelegramChatID != "" && existing != nil && existing.TelegramBotID == nil {
		// Clients never see the saved token: an empty one with a chat ID means "keep it".
		req.TelegramBotToken = existing.TelegramBotToken
	}

	alert := &node.NodeAlert{
		NodeID:           nodeID,
		TelegramBotID:    req.TelegramBotID,
		TelegramBotToken: req.TelegramBotToken,
		TelegramChatID:   req.TelegramChatID,
		CPUThreshold:     req.CPUThreshold,
		RAMThreshold:     req.RAMThreshold,
		DiskThreshold:    req.DiskThreshold,
		AlertOnOffline:   req.AlertOnOffline,
	}
	switch {
	case req.AlertOnBackupFailure != nil:
		alert.AlertOnBackupFailure = *req.AlertOnBackupFailure
	case existing != nil:
		alert.AlertOnBackupFailure = existing.AlertOnBackupFailure
	default:
		alert.AlertOnBackupFailure = true
	}

	result, err := h.service.Upsert(alert)
	if err != nil {
		response.RespondError(w, http.StatusInternalServerError, "could not save alert config")
		return
	}
	result.TelegramBotTokenHint = identity.TokenHint(result.TelegramBotToken)

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(result)
}

// nodePerm returns the route-level node authorization middleware (see requireNodePerm).
func (h *NodeAlertHandler) nodePerm(perm string) func(http.Handler) http.Handler {
	return requireNodePerm(func() *identity.RBACService { return h.rbacSvc }, perm)
}

// ownsBot reports whether the saved Telegram bot exists and belongs to userID.
func (h *NodeAlertHandler) ownsBot(botID, userID string) bool {
	if h.bots == nil {
		return false
	}
	if _, err := uuid.Parse(botID); err != nil {
		return false
	}
	bot, err := h.bots.FindByID(botID)
	return err == nil && bot != nil && bot.UserID == userID
}

// TestByNode sends a test message with the node's saved Telegram settings, so the browser never needs the
// token. An optional telegram_chat_id tries another chat with the same bot before saving it.
// POST /v1/node-alerts/{nodeId}/test
func (h *NodeAlertHandler) TestByNode(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	nodeID := chi.URLParam(r, "nodeId")
	n, err := h.nodeService.GetByID(nodeID)
	if err != nil || n == nil || !checkNodeAccess(r.Context(), h.rbacSvc, n, claims.UserID, identity.PermAlertsManage) {
		response.RespondError(w, http.StatusForbidden, "forbidden")
		return
	}

	var req struct {
		TelegramChatID string `json:"telegram_chat_id"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			response.RespondError(w, http.StatusBadRequest, "invalid request body")
			return
		}
	}
	if req.TelegramChatID != "" && !telegramChatIDRe.MatchString(req.TelegramChatID) {
		response.RespondError(w, http.StatusBadRequest, "invalid chat id format")
		return
	}

	alert, err := h.service.FindByNodeID(nodeID)
	if err != nil && !errors.Is(err, node.ErrNodeAlertNotFound) {
		log.Printf("[ERROR] node-alerts: load config of %s: %v", nodeID, err)
		response.RespondError(w, http.StatusInternalServerError, "could not load alert config")
		return
	}
	if alert == nil || alert.TelegramBotToken == "" {
		response.RespondError(w, http.StatusBadRequest, "no Telegram bot token is saved for this node")
		return
	}
	chatID := alert.TelegramChatID
	if req.TelegramChatID != "" {
		chatID = req.TelegramChatID
	}
	if chatID == "" {
		response.RespondError(w, http.StatusBadRequest, "no Telegram chat ID is saved for this node")
		return
	}
	sendTelegramTest(w, h.limiter, h.send, claims.UserID, alert.TelegramBotToken, chatID)
}
