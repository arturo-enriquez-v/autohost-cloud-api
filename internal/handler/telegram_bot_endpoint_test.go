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

	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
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
