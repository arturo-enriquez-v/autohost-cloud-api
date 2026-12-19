// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"

	"github.com/arturo/autohost-cloud-api/internal/core/apps"
	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
)

// Node IDs of the tests: alice owns the first two, bob the third. carol was granted containers:read only
// on aliceTarget, dave containers:deploy on it.
const (
	aliceSource = "11111111-1111-4111-8111-111111111111"
	aliceTarget = "22222222-2222-4222-8222-222222222222"
	bobNode     = "33333333-3333-4333-8333-333333333333"
	missingNode = "44444444-4444-4444-8444-444444444444"
)

// grantRBACRepo resolves node permissions from owners and explicit grants. Unlisted methods panic.
type grantRBACRepo struct {
	identity.RBACRepository
	owners map[string]string              // nodeID -> owner
	grants map[string]map[string][]string // userID -> nodeID -> permissions
}

func (m *grantRBACRepo) GetUserByID(_ context.Context, id string) (*identity.User, error) {
	return &identity.User{ID: id, Role: identity.RoleMember, IsActive: true}, nil
}

func (m *grantRBACRepo) GetNodeProjectAndOwner(_ context.Context, nodeID string) (*string, *string, bool, error) {
	owner, ok := m.owners[nodeID]
	if !ok {
		return nil, nil, false, nil
	}
	return nil, &owner, true, nil
}

func (m *grantRBACRepo) GetUserNodePermission(_ context.Context, userID, nodeID string) (*identity.NodePermissionGrant, error) {
	perms, ok := m.grants[userID][nodeID]
	if !ok {
		return nil, nil
	}
	return &identity.NodePermissionGrant{UserID: userID, NodeID: nodeID, RolePreset: identity.NodePresetCustom, Permissions: perms}, nil
}

func (m *grantRBACRepo) GetProjectMembership(_ context.Context, _, _ string) (*identity.ProjectMembership, error) {
	return nil, nil
}

type fakeMigrator struct {
	started    []string // "user source->target app mode"
	startErr   error
	migrations map[string]*apps.AppMigration
}

func (f *fakeMigrator) Start(userID, source, target, appName string, mode apps.MigrationMode, _ bool) (*apps.AppMigration, error) {
	if f.startErr != nil {
		return nil, f.startErr
	}
	f.started = append(f.started, userID+" "+source+"->"+target+" "+appName+" "+string(mode))
	return &apps.AppMigration{ID: "m-new", AppName: appName, SourceNodeID: source, TargetNodeID: target, Mode: mode, Status: apps.MigrationExporting}, nil
}

func (f *fakeMigrator) Get(id string) (*apps.AppMigration, error) {
	if m, ok := f.migrations[id]; ok {
		return m, nil
	}
	return nil, apps.ErrMigrationNotFound
}

func (f *fakeMigrator) ListByNode(nodeID string) ([]*apps.AppMigration, error) {
	var out []*apps.AppMigration
	for _, m := range f.migrations {
		if m.SourceNodeID == nodeID || m.TargetNodeID == nodeID {
			out = append(out, m)
		}
	}
	return out, nil
}

// migrationTestSecret signs the tests' tokens. The middleware keeps the first JWT_SECRET it reads, so the
// tests sign with the one the package's tests already set, if any.
func migrationTestSecret() string {
	if s := os.Getenv("JWT_SECRET"); s != "" {
		return s
	}
	_ = os.Setenv("JWT_SECRET", "app-migration-test-secret-0123456789abcdef")
	return os.Getenv("JWT_SECRET")
}

func migrationToken(t *testing.T, userID string) string {
	t.Helper()
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, &middleware.Claims{
		UserID:           userID,
		RegisteredClaims: jwt.RegisteredClaims{ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))},
	})
	s, err := tok.SignedString([]byte(migrationTestSecret()))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func newMigrationRouter(t *testing.T, f *fakeMigrator) http.Handler {
	t.Helper()
	h := &AppMigrationHandler{migrations: f}
	h.SetRBACService(identity.NewRBACService(&grantRBACRepo{
		owners: map[string]string{aliceSource: "alice", aliceTarget: "alice", bobNode: "bob"},
		grants: map[string]map[string][]string{
			"carol": {aliceSource: {identity.PermContainersDeploy}, aliceTarget: {identity.PermContainersRead}},
			"dave":  {aliceSource: {identity.PermContainersRead}, aliceTarget: {identity.PermContainersDeploy}},
		},
	}))
	r := chi.NewRouter()
	r.Mount("/v1/nodes/{nodeId}/migrations", h.NodeScopedRoutes())
	return r
}

func doMigrationRequest(t *testing.T, r http.Handler, user, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+migrationToken(t, user))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func startBody(app, target, mode string) string {
	b, _ := json.Marshal(map[string]string{"app_name": app, "target_node_id": target, "mode": mode})
	return string(b)
}

func TestStartAppMigration_Authorization(t *testing.T) {
	cases := []struct {
		name   string
		user   string
		source string
		target string
		want   int
	}{
		{"owner of both nodes", "alice", aliceSource, aliceTarget, http.StatusAccepted},
		// The target comes from the body: without this check anyone could install on someone else's node.
		{"target owned by another user", "alice", aliceSource, bobNode, http.StatusForbidden},
		{"target that does not exist", "alice", aliceSource, missingNode, http.StatusForbidden},
		{"only containers:read on the target", "carol", aliceSource, aliceTarget, http.StatusForbidden},
		{"only containers:read on the source", "dave", aliceSource, aliceTarget, http.StatusForbidden},
		{"source owned by another user", "bob", aliceSource, bobNode, http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeMigrator{}
			r := newMigrationRouter(t, f)
			rec := doMigrationRequest(t, r, tc.user, http.MethodPost, "/v1/nodes/"+tc.source+"/migrations/", startBody("joplin", tc.target, "move"))
			if rec.Code != tc.want {
				t.Fatalf("status %d, want %d (%s)", rec.Code, tc.want, rec.Body.String())
			}
			if tc.want != http.StatusAccepted && len(f.started) > 0 {
				t.Fatalf("a denied request started a migration: %v", f.started)
			}
			if tc.want == http.StatusAccepted && (len(f.started) != 1 || f.started[0] != "alice "+aliceSource+"->"+aliceTarget+" joplin move") {
				t.Fatalf("unexpected start: %v", f.started)
			}
		})
	}
}

func TestStartAppMigration_Validation(t *testing.T) {
	cases := map[string]string{
		"malformed body":   "{",
		"invalid app name": startBody("../etc", aliceTarget, "clone"),
		"invalid target":   startBody("joplin", "not-a-uuid", "clone"),
		"invalid mode":     startBody("joplin", aliceTarget, "teleport"),
		"same node":        startBody("joplin", aliceSource, "clone"),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			f := &fakeMigrator{}
			rec := doMigrationRequest(t, newMigrationRouter(t, f), "alice", http.MethodPost, "/v1/nodes/"+aliceSource+"/migrations/", body)
			if rec.Code != http.StatusBadRequest || len(f.started) > 0 {
				t.Fatalf("status %d, started %v, want 400 and nothing started (%s)", rec.Code, f.started, rec.Body.String())
			}
		})
	}

	f := &fakeMigrator{}
	rec := doMigrationRequest(t, newMigrationRouter(t, f), "alice", http.MethodPost, "/v1/nodes/"+aliceSource+"/migrations/", `{"app_name":"joplin","target_node_id":"`+aliceTarget+`"}`)
	if rec.Code != http.StatusAccepted || len(f.started) != 1 || !strings.HasSuffix(f.started[0], " clone") {
		t.Fatalf("expected the mode to default to clone: %d %v", rec.Code, f.started)
	}
}

func TestStartAppMigration_Errors(t *testing.T) {
	cases := []struct {
		err  error
		want int
	}{
		{apps.ErrMigrationAppNotFound, http.StatusNotFound},
		{apps.ErrMigrationAppOnTarget, http.StatusConflict},
		{apps.ErrMigrationInProgress, http.StatusConflict},
		{apps.ErrMigrationNodeOffline, http.StatusConflict},
		{errors.New("pq: connection refused"), http.StatusInternalServerError},
	}
	for _, tc := range cases {
		f := &fakeMigrator{startErr: tc.err}
		rec := doMigrationRequest(t, newMigrationRouter(t, f), "alice", http.MethodPost, "/v1/nodes/"+aliceSource+"/migrations/", startBody("joplin", aliceTarget, "clone"))
		if rec.Code != tc.want {
			t.Errorf("%v: status %d, want %d", tc.err, rec.Code, tc.want)
		}
		if strings.Contains(rec.Body.String(), "pq:") {
			t.Errorf("internal error leaked to the client: %s", rec.Body.String())
		}
	}
}

func TestGetAppMigration_OnlyThroughItsNodes(t *testing.T) {
	f := &fakeMigrator{migrations: map[string]*apps.AppMigration{
		"m-alice": {ID: "m-alice", SourceNodeID: aliceSource, TargetNodeID: aliceTarget},
		"m-bob":   {ID: "m-bob", SourceNodeID: bobNode, TargetNodeID: missingNode},
	}}
	r := newMigrationRouter(t, f)

	if rec := doMigrationRequest(t, r, "alice", http.MethodGet, "/v1/nodes/"+aliceTarget+"/migrations/m-alice", ""); rec.Code != http.StatusOK {
		t.Fatalf("target node: status %d", rec.Code)
	}
	// bob's migration is not reachable through alice's node.
	if rec := doMigrationRequest(t, r, "alice", http.MethodGet, "/v1/nodes/"+aliceSource+"/migrations/m-bob", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("other user's migration: status %d, want 404", rec.Code)
	}
	if rec := doMigrationRequest(t, r, "alice", http.MethodGet, "/v1/nodes/"+bobNode+"/migrations/m-bob", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("other user's node: status %d, want 403", rec.Code)
	}

	rec := doMigrationRequest(t, r, "alice", http.MethodGet, "/v1/nodes/"+aliceSource+"/migrations/", "")
	var list []apps.AppMigration
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &list) != nil || len(list) != 1 || list[0].ID != "m-alice" {
		t.Fatalf("list: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doMigrationRequest(t, r, "bob", http.MethodGet, "/v1/nodes/"+aliceSource+"/migrations/", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("list on another user's node: status %d, want 403", rec.Code)
	}
}
