// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/arturo/autohost-cloud-api/internal/core/node"
	"github.com/arturo/autohost-cloud-api/internal/handler"
)

// diagRepo answers by ID: "missing" does not exist, "approved" is not in preview, "broken" fails in the DB.
type diagRepo struct{ node.LogDiagnosticRepository }

func (diagRepo) result(id string) error {
	switch id {
	case "missing":
		return node.ErrDiagnosticNotFound
	case "approved":
		return node.ErrDiagnosticNotPreview
	case "broken":
		return errors.New("pq: connection refused at 10.0.0.5")
	}
	return nil
}
func (r diagRepo) GetByID(_ context.Context, _, id string) (*node.LogDiagnostic, error) {
	if err := r.result(id); err != nil {
		return nil, err
	}
	return &node.LogDiagnostic{ID: id}, nil
}
func (r diagRepo) Approve(_ context.Context, _, id string) error { return r.result(id) }
func (r diagRepo) Reject(_ context.Context, _, id string) error  { return r.result(id) }
func (r diagRepo) Delete(_ context.Context, _, id string) error  { return r.result(id) }

// Unknown diagnostics are 404 and approving one that is not in preview is 409 (all used to be 400 with
// the error text); database errors are 500 without their text.
func TestLogDiagnosticErrors(t *testing.T) {
	h := handler.NewLogDiagnosticHandler(node.NewLogDiagnosticService(diagRepo{}, nil), nil, nil)
	r := chi.NewRouter()
	r.Mount("/v1/log-diagnostics", h.Routes())
	do := func(method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Authorization", "Bearer "+generateToken("u1", "u1@example.com"))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	cases := []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/v1/log-diagnostics/missing", http.StatusNotFound},
		{http.MethodGet, "/v1/log-diagnostics/broken", http.StatusInternalServerError},
		{http.MethodPost, "/v1/log-diagnostics/missing/approve", http.StatusNotFound},
		{http.MethodPost, "/v1/log-diagnostics/approved/approve", http.StatusConflict},
		{http.MethodPost, "/v1/log-diagnostics/approved/reject", http.StatusConflict},
		{http.MethodPost, "/v1/log-diagnostics/broken/reject", http.StatusInternalServerError},
		{http.MethodDelete, "/v1/log-diagnostics/missing", http.StatusNotFound},
		{http.MethodPost, "/v1/log-diagnostics/ok/approve", http.StatusOK},
	}
	for _, c := range cases {
		rec := do(c.method, c.path)
		if rec.Code != c.want {
			t.Errorf("%s %s: status %d, want %d (%s)", c.method, c.path, rec.Code, c.want, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "10.0.0.5") {
			t.Errorf("%s %s leaks the internal error: %s", c.method, c.path, rec.Body.String())
		}
	}
}
