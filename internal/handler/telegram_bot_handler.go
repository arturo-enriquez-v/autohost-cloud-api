// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"regexp"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
	"github.com/arturo/autohost-cloud-api/internal/platform"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

// telegramTestLimiter caps test messages per user: the API sends them from its own IP.
var telegramTestLimiter = middleware.NewRateLimiter(10, 10*time.Minute)

// Shapes of a @BotFather token ("123456:ABC-...") and of a chat ID (numeric, or "@channel").
var (
	telegramBotTokenRe = regexp.MustCompile(`^(bot)?[0-9]{1,20}:[A-Za-z0-9_-]{20,100}$`)
	telegramChatIDRe   = regexp.MustCompile(`^(-?[0-9]{1,20}|@[A-Za-z0-9_]{4,64})$`)
)

type TelegramBotHandler struct {
	service *identity.TelegramBotService
	send    func(botToken, chatID, message string) error
	limiter *middleware.RateLimiter
}

func NewTelegramBotHandler(service *identity.TelegramBotService) *TelegramBotHandler {
	return &TelegramBotHandler{service: service, send: platform.SendTelegramMessage, limiter: telegramTestLimiter}
}

func (h *TelegramBotHandler) Routes() chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.Auth)
	r.Get("/", h.List)
	r.Post("/", h.Create)
	r.Post("/test", h.Test)
	r.Post("/{id}/test", h.TestSaved)
	r.Put("/{id}", h.Update)
	r.Delete("/{id}", h.Delete)
	return r
}

func (h *TelegramBotHandler) List(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	bots, err := h.service.ListByUserID(claims.UserID)
	if err != nil {
		http.Error(w, "could not fetch telegram bots", http.StatusInternalServerError)
		return
	}

	for _, b := range bots {
		b.WithTokenHint()
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(bots)
}

type createBotRequest struct {
	Name     string `json:"name"`
	BotToken string `json:"bot_token"`
	ChatID   string `json:"chat_id"`
}

func (h *TelegramBotHandler) Create(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	var req createBotRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == "" || req.BotToken == "" || req.ChatID == "" {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if !telegramBotTokenRe.MatchString(req.BotToken) || !telegramChatIDRe.MatchString(req.ChatID) {
		response.RespondError(w, http.StatusBadRequest, "invalid bot token or chat id format")
		return
	}

	bot := &identity.TelegramBot{
		UserID:   claims.UserID,
		Name:     req.Name,
		BotToken: req.BotToken,
		ChatID:   req.ChatID,
	}

	created, err := h.service.Create(bot)
	if err != nil {
		http.Error(w, "could not create telegram bot", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(created.WithTokenHint())
}

func (h *TelegramBotHandler) Update(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	botID := chi.URLParam(r, "id")
	if botID == "" {
		http.Error(w, "missing bot id", http.StatusBadRequest)
		return
	}

	var req createBotRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Name == "" || req.ChatID == "" {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if (req.BotToken != "" && !telegramBotTokenRe.MatchString(req.BotToken)) || !telegramChatIDRe.MatchString(req.ChatID) {
		response.RespondError(w, http.StatusBadRequest, "invalid bot token or chat id format")
		return
	}
	// Clients never see the saved token: an empty one means "keep it".
	if req.BotToken == "" {
		existing, ok := h.ownBot(w, botID, claims.UserID)
		if !ok {
			return
		}
		req.BotToken = existing.BotToken
	}

	bot := &identity.TelegramBot{
		ID:       botID,
		UserID:   claims.UserID,
		Name:     req.Name,
		BotToken: req.BotToken,
		ChatID:   req.ChatID,
	}

	updated, err := h.service.Update(bot)
	if err != nil {
		if errors.Is(err, identity.ErrNotFound) {
			http.Error(w, "telegram bot not found", http.StatusNotFound)
			return
		}
		http.Error(w, "could not update telegram bot", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(updated.WithTokenHint())
}

func (h *TelegramBotHandler) Delete(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	botID := chi.URLParam(r, "id")
	if botID == "" {
		http.Error(w, "missing bot id", http.StatusBadRequest)
		return
	}

	err := h.service.Delete(botID, claims.UserID)
	if err != nil {
		if errors.Is(err, identity.ErrNotFound) {
			http.Error(w, "telegram bot not found", http.StatusNotFound)
			return
		}
		http.Error(w, "could not delete telegram bot", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

type testBotRequest struct {
	BotToken string `json:"bot_token"`
	ChatID   string `json:"chat_id"`
}

func (h *TelegramBotHandler) Test(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	var req testBotRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.BotToken == "" || req.ChatID == "" {
		http.Error(w, "bot token and chat id are required", http.StatusBadRequest)
		return
	}

	if !telegramBotTokenRe.MatchString(req.BotToken) || !telegramChatIDRe.MatchString(req.ChatID) {
		response.RespondError(w, http.StatusBadRequest, "invalid bot token or chat id format")
		return
	}
	h.sendTest(w, claims.UserID, req.BotToken, req.ChatID)
}

// ownBot loads one of the caller's bots, answering 404 for a missing, malformed or foreign ID.
func (h *TelegramBotHandler) ownBot(w http.ResponseWriter, botID, userID string) (*identity.TelegramBot, bool) {
	if _, err := uuid.Parse(botID); err != nil {
		http.Error(w, "telegram bot not found", http.StatusNotFound)
		return nil, false
	}
	bot, err := h.service.FindByID(botID)
	if errors.Is(err, identity.ErrNotFound) || (err == nil && bot.UserID != userID) {
		http.Error(w, "telegram bot not found", http.StatusNotFound)
		return nil, false
	}
	if err != nil {
		log.Printf("[ERROR] telegram-bots: load %s: %v", botID, err)
		http.Error(w, "could not load telegram bot", http.StatusInternalServerError)
		return nil, false
	}
	return bot, true
}

// TestSaved sends a test message with one of the caller's saved bots, so the browser never needs its token.
// POST /v1/telegram-bots/{id}/test
func (h *TelegramBotHandler) TestSaved(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	bot, ok := h.ownBot(w, chi.URLParam(r, "id"), claims.UserID)
	if !ok {
		return
	}
	h.sendTest(w, claims.UserID, bot.BotToken, bot.ChatID)
}

// sendTest sends the test message, limited per user, without returning Telegram's error.
func (h *TelegramBotHandler) sendTest(w http.ResponseWriter, userID, botToken, chatID string) {
	sendTelegramTest(w, h.limiter, h.send, userID, botToken, chatID)
}

// sendTelegramTest is shared with the node alert test: same message, limit and error handling.
func sendTelegramTest(w http.ResponseWriter, limiter *middleware.RateLimiter, send func(botToken, chatID, message string) error, userID, botToken, chatID string) {
	if ok, retry := limiter.Allow("user:" + userID); !ok {
		middleware.WriteRateLimited(w, retry)
		return
	}
	msg := "✅ <b>AutoHost Test Notification</b>\nYour Telegram bot configuration is working correctly!"
	if err := send(botToken, chatID, msg); err != nil {
		log.Printf("[telegram-bots] test message for user %s failed: %v", userID, err)
		response.RespondError(w, http.StatusBadRequest, "Telegram did not accept the message: check the bot token, the chat ID and that the bot can write to that chat")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "ok", "message": "Test notification sent successfully"})
}
