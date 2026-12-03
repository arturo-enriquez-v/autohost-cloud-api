// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/arturo/autohost-cloud-api/internal/core/apps"
	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/jobs"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
	"github.com/arturo/autohost-cloud-api/internal/handler"
)

type caddyDeleteRepo struct {
	MockCaddyRouteRepo
	deleted []string
}

func (m *caddyDeleteRepo) Delete(_, domain string) error {
	m.deleted = append(m.deleted, domain)
	return nil
}

// caddyJobRepo records the jobs created.
type caddyJobRepo struct {
	jobs.JobRepository
	created []*jobs.Job
}

func (m *caddyJobRepo) Create(j *jobs.Job) (*jobs.Job, error) {
	j.ID = "job-1"
	m.created = append(m.created, j)
	return j, nil
}
func (m *caddyJobRepo) MarkDispatched(string, time.Time) error { return nil }

// Deleting a route lowercases the domain like the PUT does, stores it in the job's params (so the job can
// be re-sent after a reconnect) and does not panic without a job service.
func TestCaddyRouteDelete(t *testing.T) {
	owner := "admin" // connRBACRepo: an admin passes the node permission checks
	nodeSvc := node.NewNodeService(&MockNodeRepo{nodes: map[string]*node.Node{"node-a": {ID: "node-a", OwnerID: &owner}}})

	del := func(h *handler.CaddyRouteHandler) int {
		h.SetRBACService(identity.NewRBACService(&connRBACRepo{}))
		r := chi.NewRouter()
		r.Mount("/v1/caddy-routes", h.Routes())
		req := httptest.NewRequest(http.MethodDelete, "/v1/caddy-routes/node-a/App.Example.COM", nil)
		req.Header.Set("Authorization", "Bearer "+generateToken(owner, "a@example.com"))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec.Code
	}

	routes := &caddyDeleteRepo{}
	jobRepo := &caddyJobRepo{}
	if code := del(handler.NewCaddyRouteHandler(apps.NewCaddyRouteService(routes), jobs.NewJobService(jobRepo), nil, nodeSvc)); code != http.StatusNoContent {
		t.Fatalf("status %d, want 204", code)
	}
	if len(routes.deleted) != 1 || routes.deleted[0] != "app.example.com" {
		t.Fatalf("deleted %v, want [app.example.com]", routes.deleted)
	}
	if len(jobRepo.created) != 1 || jobRepo.created[0].Params != `{"domain":"app.example.com"}` {
		t.Fatalf("job params not stored: %+v", jobRepo.created)
	}

	if code := del(handler.NewCaddyRouteHandler(apps.NewCaddyRouteService(&caddyDeleteRepo{}), nil, nil, nodeSvc)); code != http.StatusNoContent {
		t.Fatalf("without job service: status %d, want 204", code)
	}
}
