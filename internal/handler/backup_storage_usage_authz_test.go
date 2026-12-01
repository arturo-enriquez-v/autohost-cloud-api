// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/handler"
)

// The API host's disk usage is platform information: only admins can read it (it used to answer any
// authenticated user).
func TestBackupStorageUsageIsAdminOnly(t *testing.T) {
	t.Setenv("BACKUP_STORAGE_DIR", t.TempDir())
	h := handler.NewBackupHandler(nil, nil, nil, nil, nil)
	h.SetRBACService(identity.NewRBACService(&connRBACRepo{})) // "admin" is an admin, anyone else a member
	r := chi.NewRouter()
	r.Mount("/v1/backups", h.Routes(nil))

	for user, want := range map[string]int{"member": http.StatusForbidden, "admin": http.StatusOK} {
		req := httptest.NewRequest(http.MethodGet, "/v1/backups/storage-usage", nil)
		req.Header.Set("Authorization", "Bearer "+generateToken(user, user+"@example.com"))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%s: status %d, want %d (%s)", user, rec.Code, want, rec.Body.String())
		}
	}
}
