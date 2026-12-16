// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/core/apps"
	"github.com/arturo/autohost-cloud-api/internal/core/jobs"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
)

type mockMarketplaceRepo struct {
	created []*apps.MarketplaceApp
}

func (m *mockMarketplaceRepo) Create(app *apps.MarketplaceApp) (*apps.MarketplaceApp, error) {
	app.ID = "test-app-id-123"
	m.created = append(m.created, app)
	return app, nil
}

func (m *mockMarketplaceRepo) FindByNodeID(nodeID string) ([]*apps.MarketplaceApp, error) {
	return nil, nil
}

func (m *mockMarketplaceRepo) DeleteByNodeAndName(string, string) error { return nil }

func (m *mockMarketplaceRepo) FindByJobID(jobID string) (*apps.MarketplaceApp, error) {
	return nil, nil
}

func (m *mockMarketplaceRepo) UpdateStatus(id string, status apps.AppStatus) error {
	return nil
}

func (m *mockMarketplaceRepo) UpdateJobID(id, jobID string) error {
	return nil
}

type mockJobRepo struct {
	created []*jobs.Job
}

func (m *mockJobRepo) Create(j *jobs.Job) (*jobs.Job, error) {
	j.ID = "job-id-1"
	m.created = append(m.created, j)
	return j, nil
}
func (m *mockJobRepo) FindByID(id string) (*jobs.Job, error)           { return nil, nil }
func (m *mockJobRepo) FindByNodeID(nodeID string) ([]*jobs.Job, error) { return nil, nil }
func (m *mockJobRepo) FindPendingByNodeID(string) ([]*jobs.Job, error) {
	return nil, nil
}
func (m *mockJobRepo) MarkDispatched(string, time.Time) error { return nil }
func (m *mockJobRepo) UpdateStatus(id string, status jobs.JobStatus, output, errMsg string) error {
	return nil
}

type mockParamDispatcher struct {
	lastParams string
}

func (d *mockParamDispatcher) DispatchJob(nodeID, jobID, commandName string, commandType jobs.CommandType) error {
	return nil
}

func (d *mockParamDispatcher) DispatchJobWithParams(nodeID, jobID, commandName string, commandType jobs.CommandType, params string) error {
	d.lastParams = params
	return nil
}

func TestMarketplaceHandler_ListApps(t *testing.T) {
	h := NewMarketplaceHandler(nil, &mockMarketplaceRepo{}, nil)

	req := httptest.NewRequest(http.MethodGet, "/v1/marketplace/apps", nil)
	w := httptest.NewRecorder()

	h.ListApps(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", w.Code)
	}

	var catalog []apps.AppCatalogEntry
	if err := json.Unmarshal(w.Body.Bytes(), &catalog); err != nil {
		t.Fatalf("failed to decode catalog response: %v", err)
	}

	if len(catalog) == 0 {
		t.Fatalf("expected non-empty catalog")
	}
}

func TestMarketplaceHandler_DeployApp_AuthRequired(t *testing.T) {
	h := NewMarketplaceHandler(nil, &mockMarketplaceRepo{}, nil)

	req := httptest.NewRequest(http.MethodPost, "/v1/marketplace/apps/deploy", nil)
	w := httptest.NewRecorder()

	h.DeployApp(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized, got %d", w.Code)
	}
}

func TestMarketplaceHandler_DeployApp_ValidatesCatalog(t *testing.T) {
	h := NewMarketplaceHandler(nil, &mockMarketplaceRepo{}, nil)
	h.SetRBACService(newOwnerRBAC("user-1", "node-1"))

	body := []byte(`{"node_id": "node-1", "app_name": "unknown_app_xyz"}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/marketplace/apps/deploy", bytes.NewReader(body))
	ctx := middleware.ContextWithClaims(req.Context(), &middleware.Claims{
		UserID: "user-1",
	})
	req = req.WithContext(ctx)

	w := httptest.NewRecorder()
	h.DeployApp(w, req)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request for unknown app, got %d: %s", w.Code, w.Body.String())
	}
}

func TestMarketplaceHandler_DeployApp_SuccessSelfHosted(t *testing.T) {
	jobRepo := &mockJobRepo{}
	jobService := jobs.NewJobService(jobRepo)
	appRepo := &mockMarketplaceRepo{}
	disp := &mockParamDispatcher{}

	h := NewMarketplaceHandler(jobService, appRepo, disp)
	h.SetRBACService(newOwnerRBAC("user-1", "node-1"))

	body := []byte(`{"node_id": "node-1", "app_name": "joplin", "env_vars": {"service-name": "joplin", "port": "22300", "postgres-password": "pw"}}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/marketplace/apps/deploy", bytes.NewReader(body))
	ctx := middleware.ContextWithClaims(req.Context(), &middleware.Claims{
		UserID: "user-1",
	})
	req = req.WithContext(ctx)

	w := httptest.NewRecorder()
	h.DeployApp(w, req)

	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d: %s", w.Code, w.Body.String())
	}

	// Verify params sent to dispatcher contain the compose template loaded locally without R2
	var params InstallAppParams
	if err := json.Unmarshal([]byte(disp.lastParams), &params); err != nil {
		t.Fatalf("failed to unmarshal dispatched params: %v", err)
	}

	if params.AppName != "joplin" {
		t.Errorf("expected AppName 'joplin', got %q", params.AppName)
	}
	if len(params.Compose) == 0 {
		t.Errorf("expected non-empty compose template embedded/loaded locally")
	}
	if params.Env["port"] != "22300" {
		t.Errorf("expected port '22300', got %q", params.Env["port"])
	}
}

func TestMarketplaceHandler_DeployApp_RejectsBadSettings(t *testing.T) {
	cases := map[string]string{
		"missing required":         `{"node_id": "node-1", "app_name": "postgres", "env_vars": {}}`,
		"breaks template":          `{"node_id": "node-1", "app_name": "postgres", "env_vars": {"postgres-password": "a\"b"}}`,
		"bad service name":         `{"node_id": "node-1", "app_name": "postgres", "env_vars": {"service-name": "db: x", "postgres-password": "pw"}}`,
		"forbidden device":         `{"node_id": "node-1", "app_name": "jellyfin", "env_vars": {}, "devices": ["/dev/sda:/dev/sda"]}`,
		"forbidden capability":     `{"node_id": "node-1", "app_name": "mine", "compose": "services: {}", "cap_add": ["SYS_ADMIN"]}`,
		"device on custom compose": `{"node_id": "node-1", "app_name": "mine", "compose": "services: {}", "devices": ["/dev/mem"]}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			disp := &mockParamDispatcher{}
			h := NewMarketplaceHandler(jobs.NewJobService(&mockJobRepo{}), &mockMarketplaceRepo{}, disp)
			h.SetRBACService(newOwnerRBAC("user-1", "node-1"))

			req := httptest.NewRequest(http.MethodPost, "/v1/marketplace/apps/deploy", bytes.NewReader([]byte(body)))
			req = req.WithContext(middleware.ContextWithClaims(req.Context(), &middleware.Claims{UserID: "user-1"}))
			w := httptest.NewRecorder()
			h.DeployApp(w, req)

			if w.Code != http.StatusBadRequest {
				t.Fatalf("expected 400, got %d: %s", w.Code, w.Body.String())
			}
			var body struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Error == "" {
				t.Fatalf("expected a JSON error, got %q", w.Body.String())
			}
			if disp.lastParams != "" {
				t.Fatal("no job must be dispatched")
			}
		})
	}
}

func TestMarketplaceHandler_DeployApp_GeneratesSecrets(t *testing.T) {
	disp := &mockParamDispatcher{}
	h := NewMarketplaceHandler(jobs.NewJobService(&mockJobRepo{}), &mockMarketplaceRepo{}, disp)
	h.SetRBACService(newOwnerRBAC("user-1", "node-1"))

	body := []byte(`{"node_id": "node-1", "app_name": "homarr", "env_vars": {"service-name": "homarr", "port": "7575"}}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/marketplace/apps/deploy", bytes.NewReader(body))
	req = req.WithContext(middleware.ContextWithClaims(req.Context(), &middleware.Claims{UserID: "user-1"}))
	w := httptest.NewRecorder()
	h.DeployApp(w, req)

	if w.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", w.Code, w.Body.String())
	}
	var params InstallAppParams
	if err := json.Unmarshal([]byte(disp.lastParams), &params); err != nil {
		t.Fatal(err)
	}
	if len(params.Env["encryption-key"]) != 64 {
		t.Fatalf("expected a generated 64-char encryption key, got %q", params.Env["encryption-key"])
	}
}
