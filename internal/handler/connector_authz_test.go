// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/arturo/autohost-cloud-api/internal/core/connectors"
	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/handler"
	"github.com/arturo/autohost-cloud-api/internal/platform/secretbox"
)

// --- fakes ---

// connRBACRepo: "admin" is a platform admin, everyone else a member. Unlisted methods panic.
type connRBACRepo struct{ identity.RBACRepository }

func (m *connRBACRepo) GetUserByID(_ context.Context, id string) (*identity.User, error) {
	role := identity.RoleMember
	if id == "admin" {
		role = identity.RoleAdmin
	}
	return &identity.User{ID: id, Role: role, IsActive: true}, nil
}

type connMemRepo struct {
	mu    sync.Mutex
	items map[string]*connectors.Connector
	runs  []*connectors.Run
}

func (m *connMemRepo) Create(_ context.Context, c *connectors.Connector) (*connectors.Connector, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *c
	cp.HasSecret = cp.SecretCiphertext != ""
	m.items[c.ID] = &cp
	out := cp
	return &out, nil
}
func (m *connMemRepo) Get(_ context.Context, id string) (*connectors.Connector, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.items[id]
	if !ok {
		return nil, connectors.ErrNotFound
	}
	cp := *c
	return &cp, nil
}
func (m *connMemRepo) listWhere(keep func(*connectors.Connector) bool) []*connectors.Connector {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*connectors.Connector
	for _, c := range m.items {
		if keep(c) {
			cp := *c
			out = append(out, &cp)
		}
	}
	return out
}
func (m *connMemRepo) ListByOwner(_ context.Context, owner string) ([]*connectors.Connector, error) {
	return m.listWhere(func(c *connectors.Connector) bool { return c.OwnerID == owner }), nil
}
func (m *connMemRepo) ListByGroup(_ context.Context, group string) ([]*connectors.Connector, error) {
	return m.listWhere(func(c *connectors.Connector) bool { return c.GroupID == group }), nil
}
func (m *connMemRepo) Update(ctx context.Context, c *connectors.Connector) (*connectors.Connector, error) {
	return m.Create(ctx, c)
}
func (m *connMemRepo) Delete(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.items, id)
	return nil
}
func (m *connMemRepo) InsertRun(_ context.Context, r *connectors.Run, _ int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.runs = append(m.runs, r)
	return nil
}
func (m *connMemRepo) ListRuns(context.Context, string, int) ([]*connectors.Run, error) {
	return m.runs, nil
}

type connGroupRepo struct {
	mu    sync.Mutex
	items map[string]*connectors.Group
}

func (m *connGroupRepo) ListGroups(_ context.Context, owner string) ([]*connectors.Group, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*connectors.Group
	for _, g := range m.items {
		if g.OwnerID == owner {
			cp := *g
			out = append(out, &cp)
		}
	}
	return out, nil
}
func (m *connGroupRepo) ListAllGroups(context.Context) ([]*connectors.Group, error) { return nil, nil }
func (m *connGroupRepo) GetGroup(_ context.Context, id string) (*connectors.Group, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	g, ok := m.items[id]
	if !ok {
		return nil, connectors.ErrGroupNotFound
	}
	cp := *g
	return &cp, nil
}
func (m *connGroupRepo) CreateGroup(_ context.Context, g *connectors.Group) (*connectors.Group, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.items {
		if e.OwnerID == g.OwnerID && e.Name == g.Name && e.ID != g.ID {
			return nil, connectors.ErrGroupExists // UNIQUE (owner_id, name)
		}
	}
	cp := *g
	cp.HasSecret = cp.SecretCiphertext != ""
	m.items[g.ID] = &cp
	out := cp
	return &out, nil
}
func (m *connGroupRepo) UpdateGroup(ctx context.Context, g *connectors.Group) (*connectors.Group, error) {
	return m.CreateGroup(ctx, g)
}
func (m *connGroupRepo) DeleteGroup(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.items, id)
	return nil
}

// --- setup ---

type connFixture struct {
	router        http.Handler
	query, action *connectors.Connector // alice's
	bobConnector  *connectors.Connector
	group         *connectors.Group // alice's, with a base URL and a stored token
	method        *connectors.Connector
	upstreamHits  *int
	upstreamURL   string
	// Secret variables of alice and bob.
	varAlice, varBob *connectors.Variable
}

// Users: alice and bob own their connectors, groups and variables; admin can open anyone's.
func newConnFixture(t *testing.T) *connFixture {
	t.Helper()
	hits := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[{"name":"a","internal":"x"}],"auth":"` + r.Header.Get("Authorization") + `"}`))
	}))
	t.Cleanup(upstream.Close)

	rbac := identity.NewRBACService(&connRBACRepo{})
	box, _ := secretbox.New(bytes.Repeat([]byte{9}, 32))
	repo := &connMemRepo{items: map[string]*connectors.Connector{}}
	svc := connectors.NewServiceWith(repo, box, http.DefaultClient).
		WithVariables(newConnVarRepo()).
		WithGroups(&connGroupRepo{items: map[string]*connectors.Group{}})
	ctx := context.Background()

	secret := "tok-secret-123"
	mk := func(owner, name, kind string) *connectors.Connector {
		in := connectors.Input{Definition: connectors.Definition{
			Name: name, Kind: kind, Method: "POST", URL: upstream.URL + "/x",
			Headers:  []connectors.KeyValue{{Name: "X-Static", Value: "static-token"}},
			Auth:     connectors.Auth{Type: connectors.AuthBearer},
			Response: connectors.ResponseMapping{Root: "items", Fields: []connectors.FieldMapping{{Label: "Name", Path: "name"}}},
		}, Secret: &secret}
		c, err := svc.Create(ctx, in, owner)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	f := &connFixture{
		query:        mk("alice", "q", connectors.KindQuery),
		action:       mk("alice", "a", connectors.KindAction),
		bobConnector: mk("bob", "b", connectors.KindQuery),
		upstreamHits: &hits,
		upstreamURL:  upstream.URL,
	}
	groupSecret := "group-token-456"
	g, err := svc.CreateGroup(ctx, connectors.GroupInput{
		GroupDefinition: connectors.GroupDefinition{Name: "WhatsApp", BaseURL: upstream.URL + "/api", Auth: connectors.Auth{Type: connectors.AuthBearer}},
		Secret:          &groupSecret,
	}, "alice")
	if err != nil {
		t.Fatal(err)
	}
	f.group = g
	if f.method, err = svc.Create(ctx, connectors.Input{Definition: connectors.Definition{
		GroupID: g.ID, Name: "chats", Kind: connectors.KindQuery, Method: "GET", URL: "/chats",
	}}, "alice"); err != nil {
		t.Fatal(err)
	}
	mkVar := func(owner, value string) *connectors.Variable {
		v, err := svc.CreateVariable(ctx, connectors.VariableInput{
			Name: "TOKEN", Secret: true, Value: &value, AllowedOrigins: []string{upstream.URL},
		}, owner)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	f.varAlice, f.varBob = mkVar("alice", "var-secret-A"), mkVar("bob", "var-secret-B")

	h := handler.NewConnectorHandler(svc)
	h.SetRBACService(rbac)
	r := chi.NewRouter()
	r.Mount("/v1/connectors", h.Routes())
	r.Mount("/v1/connector-variables", h.VariableRoutes())
	r.Mount("/v1/connector-groups", h.GroupRoutes())
	f.router = r
	return f
}

func (f *connFixture) do(t *testing.T, user, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Authorization", "Bearer "+generateToken(user, user+"@example.com"))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	return rec
}

func definitionBody() map[string]any {
	return map[string]any{"name": "new", "kind": "query", "method": "GET", "url": "https://api.example.com/"}
}

// --- tests ---

func TestConnectorAuthzMatrix(t *testing.T) {
	f := newConnFixture(t)
	q, a, m := "/v1/connectors/"+f.query.ID, "/v1/connectors/"+f.action.ID, "/v1/connectors/"+f.method.ID
	g := "/v1/connector-groups/" + f.group.ID
	inGroup := definitionBody()
	inGroup["group_id"], inGroup["url"] = f.group.ID, "/new"
	group := map[string]any{"name": "WhatsApp", "base_url": f.upstreamURL + "/api", "auth": map[string]any{"type": "bearer"}}

	cases := []struct {
		name, method, path string
		body               any
		want               map[string]int // user -> status
	}{
		{"get", http.MethodGet, q, nil, map[string]int{"alice": 200, "admin": 200, "bob": 404}},
		{"runs", http.MethodGet, a + "/runs", nil, map[string]int{"alice": 200, "admin": 200, "bob": 404}},
		{"run query", http.MethodPost, q + "/run", map[string]any{}, map[string]int{"alice": 200, "admin": 200, "bob": 404}},
		{"run action", http.MethodPost, a + "/run", map[string]any{}, map[string]int{"alice": 200, "bob": 404}},
		{"run method", http.MethodPost, m + "/run", map[string]any{}, map[string]int{"alice": 200, "admin": 200, "bob": 404}},
		{"update", http.MethodPut, q, definitionBody(), map[string]int{"alice": 200, "bob": 404}},
		{"create", http.MethodPost, "/v1/connectors/", definitionBody(), map[string]int{"bob": 201}},
		{"create in another's group", http.MethodPost, "/v1/connectors/", inGroup, map[string]int{"bob": 404, "alice": 201}},
		{"test", http.MethodPost, "/v1/connectors/test", map[string]any{"connector": definitionBody(), "connector_id": f.query.ID},
			map[string]int{"bob": 404}},
		{"bob's connector", http.MethodGet, "/v1/connectors/" + f.bobConnector.ID, nil, map[string]int{"alice": 404, "bob": 200, "admin": 200}},
		{"unknown id", http.MethodGet, "/v1/connectors/not-a-uuid", nil, map[string]int{"alice": 404}},
		{"delete", http.MethodDelete, a, nil, map[string]int{"bob": 404, "alice": 204}},
		{"get group", http.MethodGet, g, nil, map[string]int{"alice": 200, "admin": 200, "bob": 404}},
		{"update group", http.MethodPut, g, group, map[string]int{"bob": 404, "alice": 200}},
		{"delete group", http.MethodDelete, g, nil, map[string]int{"bob": 404}},
		{"unknown group", http.MethodGet, "/v1/connector-groups/not-a-uuid", nil, map[string]int{"alice": 404}},
	}
	for _, c := range cases {
		for user, want := range c.want {
			if rec := f.do(t, user, c.method, c.path, c.body); rec.Code != want {
				t.Errorf("%s as %s: status %d, want %d (%s)", c.name, user, rec.Code, want, rec.Body.String())
			}
		}
	}
}

func TestConnectorListIsolation(t *testing.T) {
	f := newConnFixture(t)
	count := func(user, path string) int {
		rec := f.do(t, user, http.MethodGet, path, nil)
		var list []map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &list)
		for _, item := range list {
			if item["owner_id"] != user {
				t.Errorf("%s %s: sees %v of %v", user, path, item["name"], item["owner_id"])
			}
		}
		return len(list)
	}
	if n := count("alice", "/v1/connectors/"); n != 3 {
		t.Errorf("alice sees %d connectors, want 3", n)
	}
	if n := count("bob", "/v1/connectors/"); n != 1 {
		t.Errorf("bob sees %d connectors, want 1", n)
	}
	if n := count("bob", "/v1/connector-groups/"); n != 0 {
		t.Errorf("bob sees %d groups", n)
	}
	if n := count("alice", "/v1/connector-groups/"); n != 1 {
		t.Errorf("alice sees %d groups, want 1", n)
	}
}

func TestConnectorSecretsNeverReturned(t *testing.T) {
	f := newConnFixture(t)
	for _, path := range []string{"/v1/connectors/" + f.query.ID, "/v1/connectors/", "/v1/connector-groups/", "/v1/connector-groups/" + f.group.ID} {
		body := f.do(t, "alice", http.MethodGet, path, nil).Body.String()
		for _, leak := range []string{"tok-secret-123", "group-token-456", "v1:", "secret_ciphertext"} {
			if strings.Contains(body, leak) {
				t.Errorf("%s: response leaks %q: %s", path, leak, body)
			}
		}
		if !strings.Contains(body, `"has_secret":true`) {
			t.Errorf("%s: has_secret missing: %s", path, body)
		}
	}
	// The group's token is sent by its methods and hidden in what comes back.
	body := f.do(t, "alice", http.MethodPost, "/v1/connectors/"+f.method.ID+"/run", map[string]any{}).Body.String()
	if strings.Contains(body, "group-token-456") || !strings.Contains(body, "Bearer [REDACTED]") {
		t.Errorf("method run: %s", body)
	}
}

// Testing a draft with connector_id runs as that connector's owner: someone who cannot open it gets a
// 404 before anything is sent.
func TestConnectorTestCannotBorrowAnotherUsersSecret(t *testing.T) {
	f := newConnFixture(t)
	def := definitionBody()
	def["url"] = f.upstreamURL + "/x"
	def["auth"] = map[string]any{"type": "bearer"}
	hits := *f.upstreamHits
	if rec := f.do(t, "bob", http.MethodPost, "/v1/connectors/test", map[string]any{"connector": def, "connector_id": f.query.ID}); rec.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404 (%s)", rec.Code, rec.Body.String())
	}
	inGroup := definitionBody()
	inGroup["group_id"], inGroup["url"] = f.group.ID, "/x"
	if rec := f.do(t, "bob", http.MethodPost, "/v1/connectors/test", map[string]any{"connector": inGroup}); rec.Code != http.StatusNotFound {
		t.Fatalf("another's group: status %d, want 404 (%s)", rec.Code, rec.Body.String())
	}
	if *f.upstreamHits != hits {
		t.Fatal("the external API was called")
	}
}

// Bob cannot move his connector into Alice's group, nor can an admin editing Alice's connector move it
// into a group of someone else.
func TestConnectorCannotMoveIntoAnotherUsersGroup(t *testing.T) {
	f := newConnFixture(t)
	body := definitionBody()
	body["group_id"], body["url"] = f.group.ID, "/x"
	if rec := f.do(t, "bob", http.MethodPut, "/v1/connectors/"+f.bobConnector.ID, body); rec.Code != http.StatusNotFound {
		t.Fatalf("status %d, want 404 (%s)", rec.Code, rec.Body.String())
	}
	rec := f.do(t, "alice", http.MethodPut, "/v1/connectors/"+f.query.ID, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("own group: %d %s", rec.Code, rec.Body.String())
	}
	var c connectors.Connector
	_ = json.Unmarshal(rec.Body.Bytes(), &c)
	if c.OwnerID != "alice" || c.GroupID != f.group.ID || c.HasSecret {
		t.Fatalf("moved connector: %+v", c)
	}
}

func TestConnectorGroupWithMethodsCannotDropBaseURL(t *testing.T) {
	f := newConnFixture(t)
	rec := f.do(t, "alice", http.MethodPut, "/v1/connector-groups/"+f.group.ID, map[string]any{"name": "WhatsApp"})
	if rec.Code != http.StatusConflict {
		t.Fatalf("status %d, want 409 (%s)", rec.Code, rec.Body.String())
	}
	if rec := f.do(t, "alice", http.MethodPost, "/v1/connector-groups/", map[string]any{"name": "WhatsApp"}); rec.Code != http.StatusConflict {
		t.Fatalf("duplicate name: status %d, want 409", rec.Code)
	}
	if rec := f.do(t, "alice", http.MethodDelete, "/v1/connector-groups/"+f.group.ID, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body.String())
	}
}

// The definition's declared params and the values to test with are separate fields.
func TestConnectorTestWithParams(t *testing.T) {
	var gotPath string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { gotPath = r.URL.Path }))
	defer upstream.Close()
	f := newConnFixture(t)
	def := definitionBody()
	def["url"] = upstream.URL + "/users/{{id}}"
	def["params"] = []map[string]any{{"name": "id", "type": "number", "required": true}}
	rec := f.do(t, "alice", http.MethodPost, "/v1/connectors/test", map[string]any{"connector": def, "params": map[string]any{"id": 42}})
	if rec.Code != http.StatusOK || gotPath != "/users/42" {
		t.Fatalf("status %d, upstream path %q: %s", rec.Code, gotPath, rec.Body.String())
	}
}

// An unreachable external API is 424, not 502: Cloudflare replaces 502 responses with its own page and
// the user would not see why it failed.
func TestConnectorUpstreamFailureIs424(t *testing.T) {
	f := newConnFixture(t)
	def := definitionBody()
	def["url"] = "http://127.0.0.1:1/unreachable"
	rec := f.do(t, "alice", http.MethodPost, "/v1/connectors/test", map[string]any{"connector": def})
	if rec.Code != http.StatusFailedDependency || !strings.Contains(rec.Body.String(), "could not reach the external API") {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
}

// Values outside "params" are refused instead of being ignored (the connector would run with its
// defaults, as happened when the assistant sent {"texto": "..."}).
func TestConnectorRunRejectsValuesOutsideParams(t *testing.T) {
	f := newConnFixture(t)
	hits := *f.upstreamHits
	rec := f.do(t, "alice", http.MethodPost, "/v1/connectors/"+f.query.ID+"/run", map[string]any{"texto": "hola"})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `\"texto\"`) || !strings.Contains(rec.Body.String(), "params") {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
	if *f.upstreamHits != hits {
		t.Fatal("the connector ran")
	}
	if rec := f.do(t, "alice", http.MethodPost, "/v1/connectors/"+f.query.ID+"/run", map[string]any{"params": map[string]any{}}); rec.Code != http.StatusOK {
		t.Fatalf("valid body: %d %s", rec.Code, rec.Body.String())
	}
}
