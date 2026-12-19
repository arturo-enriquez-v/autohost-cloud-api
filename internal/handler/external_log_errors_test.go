// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/arturo/autohost-cloud-api/internal/core/node"
	"github.com/arturo/autohost-cloud-api/internal/handler"
)

// extLogErrRepo: nothing exists to delete or revoke, and storing an entry fails in the database.
type extLogErrRepo struct{ *extLogMemRepo }

func (extLogErrRepo) DeleteLog(context.Context, string, string) error {
	return node.ErrExternalLogNotFound
}
func (extLogErrRepo) RevokeToken(context.Context, string, string) error {
	return node.ErrExternalLogTokenNotFound
}
func (extLogErrRepo) InsertLog(context.Context, *node.ExternalLog) (*node.ExternalLog, error) {
	return nil, errors.New(`pq: duplicate key "external_logs_pkey" at 10.0.0.5`)
}

// Unknown entries and tokens are 404 (they were 400), and database errors are 500 without their text
// (they were 400 with it, concatenated into the JSON).
func TestExternalLogErrors(t *testing.T) {
	repo := extLogErrRepo{&extLogMemRepo{tokens: map[string]*node.ExternalLogToken{}}}
	h := handler.NewExternalLogHandler(node.NewExternalLogService(repo), nil)
	r := chi.NewRouter()
	r.Mount("/v1/external-logs/ingest", h.IngestRoutes())
	r.Mount("/v1/external-logs", h.UserLogRoutes())
	r.Mount("/v1/external-log-tokens", h.UserTokenRoutes())
	user := generateToken("u1", "u1@example.com")
	do := func(method, path, auth, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+auth)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	created := do(http.MethodPost, "/v1/external-log-tokens", user, `{"name":"svc"}`)
	var tok struct {
		RawToken string `json:"raw_token"`
	}
	_ = json.Unmarshal(created.Body.Bytes(), &tok)

	cases := []struct {
		name, method, path, auth, body string
		want                           int
	}{
		{"delete unknown entry", http.MethodDelete, "/v1/external-logs/x", user, "", http.StatusNotFound},
		{"revoke unknown token", http.MethodDelete, "/v1/external-log-tokens/x", user, "", http.StatusNotFound},
		{"token without name", http.MethodPost, "/v1/external-log-tokens", user, `{"name":" "}`, http.StatusBadRequest},
		{"entry without title", http.MethodPost, "/v1/external-logs/ingest", tok.RawToken, `{"level":"info"}`, http.StatusBadRequest},
		{"database error", http.MethodPost, "/v1/external-logs/ingest", tok.RawToken, `{"title":"x"}`, http.StatusInternalServerError},
		{"alias route removed", http.MethodPost, "/v1/external-logs/ingest/ingest", tok.RawToken, `{"title":"x"}`, http.StatusNotFound},
		{"bad token", http.MethodPost, "/v1/external-logs/ingest", `ahl_sec_"quoted`, `{"title":"x"}`, http.StatusUnauthorized},
	}
	for _, c := range cases {
		rec := do(c.method, c.path, c.auth, c.body)
		if rec.Code != c.want {
			t.Errorf("%s: status %d, want %d (%s)", c.name, rec.Code, c.want, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "10.0.0.5") {
			t.Errorf("%s leaks the internal error: %s", c.name, rec.Body.String())
		}
		if rec.Code >= 400 && c.name != "alias route removed" && !json.Valid(rec.Body.Bytes()) {
			t.Errorf("%s: body is not valid JSON: %s", c.name, rec.Body.String())
		}
	}
}
