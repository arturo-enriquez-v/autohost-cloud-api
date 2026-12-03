// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/handler"
)

type reportSettingsMem struct {
	identity.ReportSettingsRepository
	hour *int
}

func (m *reportSettingsMem) Upsert(_ string, _ bool, hour int, _ []string) error {
	m.hour = &hour
	return nil
}

// Out-of-range hours are rejected instead of being stored as 8 while the response echoed the input, and a
// report cannot be "queued" when there is no queue.
func TestNodeReportSettingsAndTrigger(t *testing.T) {
	settings := &reportSettingsMem{}
	h := handler.NewNodeReportHandler(nil, nil, nil, nil, nil, identity.NewReportSettingsService(settings), nil, nil)
	r := chi.NewRouter()
	r.Mount("/v1/reports", h.Routes())
	do := func(method, path, body string) int {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+generateToken("u1", "u1@example.com"))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec.Code
	}

	if code := do(http.MethodPut, "/v1/reports/settings", `{"enabled":true,"hour_utc":30}`); code != http.StatusBadRequest || settings.hour != nil {
		t.Fatalf("hour 30: status %d, stored %v", code, settings.hour)
	}
	if code := do(http.MethodPut, "/v1/reports/settings", `{"enabled":true,"hour_utc":23}`); code != http.StatusOK || settings.hour == nil || *settings.hour != 23 {
		t.Fatalf("hour 23: status %d, stored %v", code, settings.hour)
	}
	if code := do(http.MethodPost, "/v1/reports/node-status/trigger", ""); code != http.StatusServiceUnavailable {
		t.Fatalf("trigger without redis: status %d, want 503", code)
	}
}
