// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/go-chi/chi/v5"
)

func telegramTestRequest(h *TelegramBotHandler, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/test", bytes.NewBufferString(body))
	req = req.WithContext(middleware.ContextWithClaims(req.Context(), &middleware.Claims{UserID: "u1"}))
	rec := httptest.NewRecorder()
	h.Test(rec, req)
	return rec
}

// The test endpoint sends from the API's own IP with any token: it checks the format, limits each user and
// does not return Telegram's error.
func TestTelegramBotTest(t *testing.T) {
	var sent int
	h := &TelegramBotHandler{
		limiter: middleware.NewRateLimiter(2, time.Minute),
		send: func(token, chat, msg string) error {
			sent++
			if chat == "13" {
				return errors.New("telegram: unexpected status 400 internal-detail")
			}
			return nil
		},
	}
	const token = "123456:ABCdefGHIjklMNOpqrSTUvwx_yz-01"

	if rec := telegramTestRequest(h, `{"bot_token":"x/../../evil","chat_id":"1"}`); rec.Code != http.StatusBadRequest || sent != 0 {
		t.Fatalf("malformed token: status %d, sent %d", rec.Code, sent)
	}
	if rec := telegramTestRequest(h, `{"bot_token":"`+token+`","chat_id":"1; drop"}`); rec.Code != http.StatusBadRequest || sent != 0 {
		t.Fatalf("malformed chat id: status %d, sent %d", rec.Code, sent)
	}
	if rec := telegramTestRequest(h, `{"bot_token":"`+token+`","chat_id":"-100123"}`); rec.Code != http.StatusOK {
		t.Fatalf("valid request: status %d (%s)", rec.Code, rec.Body.String())
	}
	rec := telegramTestRequest(h, `{"bot_token":"`+token+`","chat_id":"13"}`)
	if rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), "internal-detail") {
		t.Fatalf("telegram failure: status %d, body %s", rec.Code, rec.Body.String())
	}
	if rec := telegramTestRequest(h, `{"bot_token":"`+token+`","chat_id":"@my_channel"}`); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("over the limit: status %d", rec.Code)
	}
	if sent != 2 {
		t.Fatalf("sent %d messages, want 2", sent)
	}
}

// memBotRepo is an in-memory TelegramBotRepository.
type memBotRepo struct {
	bots map[string]*identity.TelegramBot
}

func (r *memBotRepo) Create(b *identity.TelegramBot) (*identity.TelegramBot, error) {
	r.bots[b.ID] = b
	return b, nil
}
func (r *memBotRepo) Update(b *identity.TelegramBot) (*identity.TelegramBot, error) {
	cur, ok := r.bots[b.ID]
	if !ok || cur.UserID != b.UserID {
		return nil, identity.ErrNotFound
	}
	cp := *b
	r.bots[b.ID] = &cp
	return &cp, nil
}
func (r *memBotRepo) Delete(string, string) error { return nil }
func (r *memBotRepo) FindByID(id string) (*identity.TelegramBot, error) {
	if b, ok := r.bots[id]; ok {
		cp := *b
		return &cp, nil
	}
	return nil, identity.ErrNotFound
}
func (r *memBotRepo) ListByUserID(userID string) ([]*identity.TelegramBot, error) {
	var out []*identity.TelegramBot
	for _, b := range r.bots {
		if b.UserID == userID {
			cp := *b
			out = append(out, &cp)
		}
	}
	return out, nil
}

// Saved bot tokens never leave the server: lists show a hint, updates keep the token when it is left
// empty, and the saved bot is tested on the server, only by its owner.
func TestTelegramBotsKeepTokensServerSide(t *testing.T) {
	const botID = "33333333-3333-4333-8333-333333333333"
	const token = "123456:ABCdefGHIjklMNOpqrSTUvwx_yz-01"
	repo := &memBotRepo{bots: map[string]*identity.TelegramBot{
		botID: {ID: botID, UserID: "u1", Name: "alerts", BotToken: token, ChatID: "-100"},
	}}
	var sent []string
	h := &TelegramBotHandler{
		service: identity.NewTelegramBotService(repo),
		limiter: middleware.NewRateLimiter(10, time.Minute),
		send:    func(tok, chat, _ string) error { sent = append(sent, tok+"|"+chat); return nil },
	}
	// The handlers behind Routes(), with the caller's claims set as the auth middleware would.
	r := chi.NewRouter()
	r.Get("/v1/telegram-bots", h.List)
	r.Put("/v1/telegram-bots/{id}", h.Update)
	r.Post("/v1/telegram-bots/{id}/test", h.TestSaved)
	do := func(method, user, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req = req.WithContext(middleware.ContextWithClaims(req.Context(), &middleware.Claims{UserID: user}))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	rec := do(http.MethodGet, "u1", "/v1/telegram-bots", "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "ABCdef") || !strings.Contains(rec.Body.String(), `"bot_token_hint":"…z-01"`) {
		t.Fatalf("list: status %d, body %s", rec.Code, rec.Body.String())
	}

	rec = do(http.MethodPut, "u1", "/v1/telegram-bots/"+botID, `{"name":"renamed","chat_id":"-200"}`)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "ABCdef") {
		t.Fatalf("update: status %d, body %s", rec.Code, rec.Body.String())
	}
	if b := repo.bots[botID]; b.BotToken != token || b.ChatID != "-200" || b.Name != "renamed" {
		t.Fatalf("update without token: stored %+v", b)
	}
	if rec := do(http.MethodPut, "u2", "/v1/telegram-bots/"+botID, `{"name":"x","chat_id":"-1"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("update of another user's bot: status %d, want 404", rec.Code)
	}

	if rec := do(http.MethodPost, "u2", "/v1/telegram-bots/"+botID+"/test", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("test of another user's bot: status %d, want 404", rec.Code)
	}
	if rec := do(http.MethodPost, "u1", "/v1/telegram-bots/not-a-uuid/test", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("malformed id: status %d, want 404", rec.Code)
	}
	if rec := do(http.MethodPost, "u1", "/v1/telegram-bots/"+botID+"/test", ""); rec.Code != http.StatusOK {
		t.Fatalf("test of own bot: status %d (%s)", rec.Code, rec.Body.String())
	}
	if len(sent) != 1 || sent[0] != token+"|-200" {
		t.Fatalf("sent %v, want the saved token and chat", sent)
	}
}
