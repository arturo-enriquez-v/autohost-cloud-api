// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package connectors

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type memGroupRepo struct {
	mu    sync.Mutex
	items map[string]*Group
}

func newMemGroupRepo() *memGroupRepo { return &memGroupRepo{items: map[string]*Group{}} }

func (m *memGroupRepo) ListGroups(_ context.Context, ownerID string) ([]*Group, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*Group
	for _, g := range m.items {
		if g.OwnerID == ownerID {
			cp := *g
			out = append(out, &cp)
		}
	}
	return out, nil
}

func (m *memGroupRepo) ListAllGroups(context.Context) ([]*Group, error) { return nil, nil }

func (m *memGroupRepo) GetGroup(_ context.Context, id string) (*Group, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	g, ok := m.items[id]
	if !ok {
		return nil, ErrGroupNotFound
	}
	cp := *g
	return &cp, nil
}

func (m *memGroupRepo) CreateGroup(_ context.Context, g *Group) (*Group, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := *g
	cp.HasSecret = cp.SecretCiphertext != ""
	cp.UpdatedAt = time.Now()
	m.items[g.ID] = &cp
	out := cp
	return &out, nil
}

func (m *memGroupRepo) UpdateGroup(ctx context.Context, g *Group) (*Group, error) {
	time.Sleep(time.Millisecond) // a new UpdatedAt
	return m.CreateGroup(ctx, g)
}

func (m *memGroupRepo) DeleteGroup(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.items, id)
	return nil
}

func newGroupTestService(t *testing.T) (*Service, *memRepo) {
	svc, repo := newVarTestService(t)
	svc.WithGroups(newMemGroupRepo())
	return svc, repo
}

func mustGroup(t *testing.T, svc *Service, in GroupInput, owner string) *Group {
	t.Helper()
	g, err := svc.CreateGroup(context.Background(), in, owner)
	if err != nil {
		t.Fatalf("create group %s: %v", in.Name, err)
	}
	return g
}

func TestGroupMethodUsesBaseURLHeadersAndCredentials(t *testing.T) {
	var got *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"echo":"` + r.Header.Get("Authorization") + `"}`))
	}))
	defer srv.Close()
	svc, _ := newGroupTestService(t)
	ctx := context.Background()

	g := mustGroup(t, svc, GroupInput{
		GroupDefinition: GroupDefinition{
			Name: "WhatsApp", BaseURL: srv.URL + "/api/",
			Headers: []KeyValue{{Name: "X-Client", Value: "autohost"}, {Name: "X-Mode", Value: "group"}},
			Auth:    Auth{Type: AuthBearer},
		},
		Secret: strp("grouptoken"),
	}, "u1")
	if g.BaseURL != srv.URL+"/api" || !g.HasSecret {
		t.Fatalf("group = %+v", g)
	}

	d := baseDef("/chats?limit={{n}}")
	d.GroupID = g.ID
	d.Params = []Param{{Name: "n", Type: ParamNumber}}
	d.Headers = []KeyValue{{Name: "x-mode", Value: "method"}}
	c, err := svc.Create(ctx, Input{Definition: d}, "u1")
	if err != nil {
		t.Fatal(err)
	}
	res, err := svc.Run(ctx, c, map[string]any{"n": "5"}, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if got.URL.Path != "/api/chats" || got.URL.Query().Get("limit") != "5" {
		t.Errorf("sent to %s", got.URL)
	}
	if got.Header.Get("Authorization") != "Bearer grouptoken" || got.Header.Get("X-Client") != "autohost" {
		t.Errorf("headers = %v", got.Header)
	}
	if got.Header.Get("X-Mode") != "method" {
		t.Errorf("the method's header must win over the group's: %q", got.Header.Get("X-Mode"))
	}
	if strings.Contains(res.Body.(map[string]any)["echo"].(string), "grouptoken") {
		t.Errorf("the group secret was not redacted: %v", res.Body)
	}

	// Test uses the group's credentials too.
	got = nil
	if _, err := svc.Test(ctx, Input{Definition: d}, "u1", nil, map[string]any{"n": "1"}); err != nil || got.Header.Get("Authorization") != "Bearer grouptoken" {
		t.Fatalf("test: %v, %v", err, got)
	}
}

func TestGroupMethodURLRules(t *testing.T) {
	svc, _ := newGroupTestService(t)
	ctx := context.Background()
	g := mustGroup(t, svc, GroupInput{GroupDefinition: GroupDefinition{Name: "API", BaseURL: "https://api.example.com/v1"}}, "u1")

	// A full URL under the base becomes relative.
	d := baseDef("https://api.example.com/v1/users")
	d.GroupID = g.ID
	c, err := svc.Create(ctx, Input{Definition: d}, "u1")
	if err != nil || c.URL != "/users" {
		t.Fatalf("create: %+v, %v", c, err)
	}
	for name, mut := range map[string]func(*Definition){
		"other host":       func(d *Definition) { d.URL = "https://evil.example.com/users" },
		"not a path":       func(d *Definition) { d.URL = "users" },
		"base variable":    func(d *Definition) { d.URL = "{{vars.API}}/users" },
		"own credentials":  func(d *Definition) { d.URL = "/users"; d.Auth = Auth{Type: AuthBearer} },
		"another's group":  func(d *Definition) { d.URL = "/users"; d.GroupID = "missing" },
		"placeholder host": func(d *Definition) { d.URL = "@{{x}}/users" },
	} {
		bad := baseDef("")
		bad.GroupID = g.ID
		mut(&bad)
		if _, err := svc.Create(ctx, Input{Definition: bad}, "u1"); !errors.Is(err, ErrInvalid) && !errors.Is(err, ErrGroupNotFound) {
			t.Errorf("%s: err = %v", name, err)
		}
	}

	// Another user cannot put a method in this group (and so use its base URL and credentials).
	other := baseDef("/users")
	other.GroupID = g.ID
	if _, err := svc.Create(ctx, Input{Definition: other}, "u2"); !errors.Is(err, ErrGroupNotFound) {
		t.Fatalf("other owner: err = %v", err)
	}
	if _, err := svc.Test(ctx, Input{Definition: other}, "u2", nil, nil); !errors.Is(err, ErrGroupNotFound) {
		t.Fatalf("other owner test: err = %v", err)
	}
}

func TestGroupRules(t *testing.T) {
	svc, _ := newGroupTestService(t)
	ctx := context.Background()

	if _, err := svc.CreateGroup(ctx, GroupInput{GroupDefinition: GroupDefinition{Name: "X", Auth: Auth{Type: AuthBearer}}, Secret: strp("t")}, "u1"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("credentials without base url: %v", err)
	}
	for _, base := range []string{"https://{{x}}.example.com", "https://api.example.com/?a=1", "ftp://x", "https://api.example.com/{{p}}"} {
		if _, err := svc.CreateGroup(ctx, GroupInput{GroupDefinition: GroupDefinition{Name: "X", BaseURL: base}}, "u1"); !errors.Is(err, ErrInvalid) {
			t.Errorf("base %q: err = %v", base, err)
		}
	}
	if _, err := svc.CreateGroup(ctx, GroupInput{GroupDefinition: GroupDefinition{Name: "X", Headers: []KeyValue{{Name: "A", Value: "{{param}}"}}}}, "u1"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("param in group header: %v", err)
	}

	g := mustGroup(t, svc, GroupInput{
		GroupDefinition: GroupDefinition{Name: "API", BaseURL: "https://api.example.com", Auth: Auth{Type: AuthBearer}},
		Secret:          strp("tok"),
	}, "u1")
	// Moving the base to another host needs the credentials again.
	upd := GroupInput{GroupDefinition: GroupDefinition{Name: "API", BaseURL: "https://other.example.com", Auth: Auth{Type: AuthBearer}}}
	if _, err := svc.UpdateGroup(ctx, g, upd); !errors.Is(err, ErrSecretOriginChanged) {
		t.Fatalf("origin change: %v", err)
	}
	// Same host, another path: credentials kept.
	upd.BaseURL = "https://api.example.com/v2"
	g2, err := svc.UpdateGroup(ctx, g, upd)
	if err != nil || !g2.HasSecret {
		t.Fatalf("path change: %+v, %v", g2, err)
	}

	// With methods, the group cannot drop its base URL (their relative URLs would break).
	d := baseDef("/users")
	d.GroupID = g.ID
	if _, err := svc.Create(ctx, Input{Definition: d}, "u1"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateGroup(ctx, g2, GroupInput{GroupDefinition: GroupDefinition{Name: "API"}}); !errors.Is(err, ErrGroupInUse) {
		t.Fatalf("drop base: %v", err)
	}
}

func TestGroupSecretVariableAndCache(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"key": r.Header.Get("X-Key")})
	}))
	defer srv.Close()
	svc, _ := newGroupTestService(t)
	ctx := context.Background()
	v := mustVar(t, svc, VariableInput{Name: "KEY", Secret: true, Value: strp("s3cr3t"), AllowedOrigins: []string{srv.URL}})

	g := mustGroup(t, svc, GroupInput{GroupDefinition: GroupDefinition{
		Name: "API", BaseURL: srv.URL, Headers: []KeyValue{{Name: "X-Key", Value: "{{vars.KEY}}"}},
	}}, "u1")
	if err := svc.DeleteVariable(ctx, v); !errors.Is(err, ErrVariableInUse) {
		t.Fatalf("variable used by a group was deleted: %v", err)
	}

	d := baseDef("/x")
	d.GroupID = g.ID
	d.CacheTTLSeconds = 60
	c, err := svc.Create(ctx, Input{Definition: d}, "u1")
	if err != nil {
		t.Fatal(err)
	}
	res, err := svc.Run(ctx, c, nil, "u1")
	if err != nil || hits != 1 {
		t.Fatalf("run: %v, hits %d", err, hits)
	}
	if key := res.Body.(map[string]any)["key"]; key != redacted {
		t.Fatalf("the group's secret variable was not sent or not hidden: %v", key)
	}
	if res, _ = svc.Run(ctx, c, nil, "u1"); !res.Cached || hits != 1 {
		t.Fatalf("second run not cached")
	}
	// Changing the group invalidates its methods' cached results.
	if _, err := svc.UpdateGroup(ctx, g, GroupInput{GroupDefinition: GroupDefinition{
		Name: "API", BaseURL: srv.URL, Headers: []KeyValue{{Name: "X-Key", Value: "{{vars.KEY}}"}, {Name: "X-New", Value: "1"}},
	}}); err != nil {
		t.Fatal(err)
	}
	if res, _ = svc.Run(ctx, c, nil, "u1"); res.Cached || hits != 2 {
		t.Fatalf("group change used the cached result (hits %d)", hits)
	}

	// A secret variable in the group headers cannot go to a base it is not allowed for.
	if _, err := svc.CreateGroup(ctx, GroupInput{GroupDefinition: GroupDefinition{
		Name: "Other", BaseURL: "https://other.example.com", Headers: []KeyValue{{Name: "X-Key", Value: "{{vars.KEY}}"}},
	}}, "u1"); !errors.Is(err, ErrVariableOrigin) {
		t.Fatalf("secret variable to another origin: %v", err)
	}
}
