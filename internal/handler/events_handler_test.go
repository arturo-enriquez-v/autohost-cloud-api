// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler_test

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
	"github.com/arturo/autohost-cloud-api/internal/events"
	"github.com/arturo/autohost-cloud-api/internal/handler"
)

type eventsFixture struct {
	srv   *httptest.Server
	bus   *events.Bus
	nodes *MockNodeRepo
}

func newEventsFixture(t *testing.T) *eventsFixture {
	t.Helper()
	other := "u-other"
	member := "u-member"
	nodes := &MockNodeRepo{nodes: map[string]*node.Node{
		"n-granted": {ID: "n-granted", OwnerID: &other},
		"n-own":     {ID: "n-own", OwnerID: &member},
		"n-foreign": {ID: "n-foreign", OwnerID: &other},
		"n-basic":   {ID: "n-basic", OwnerID: &other},
	}}
	rbacRepo := newMockRBACRepoHandler()
	rbacRepo.users["u-member"] = &identity.User{ID: "u-member", Role: identity.RoleMember, IsActive: true}
	rbacRepo.users["u-admin"] = &identity.User{ID: "u-admin", Role: identity.RoleAdmin, IsActive: true}
	rbacRepo.nodePerms["u-member:n-granted"] = &identity.NodePermissionGrant{UserID: "u-member", NodeID: "n-granted", RolePreset: identity.NodePresetViewer}
	rbacRepo.nodePerms["u-member:n-basic"] = &identity.NodePermissionGrant{UserID: "u-member", NodeID: "n-basic", RolePreset: identity.NodePresetCustom, Permissions: []string{identity.PermNodeRead}}

	bus := events.NewBus(nil)
	h := handler.NewEventsHandler(bus, identity.NewRBACService(rbacRepo), node.NewNodeService(nodes))
	r := chi.NewRouter()
	r.Mount("/v1/events", h.Routes())
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return &eventsFixture{srv: srv, bus: bus, nodes: nodes}
}

// openStream connects as userID and returns a channel with the event names received after "ready".
func (f *eventsFixture) openStream(t *testing.T, userID string) <-chan string {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, f.srv.URL+"/v1/events", nil)
	req.Header.Set("Authorization", "Bearer "+generateToken(userID, userID+"@test"))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("status %d, content type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	out := make(chan string, 16)
	ready := make(chan struct{})
	go func() {
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		var name string
		for sc.Scan() {
			line := sc.Text()
			switch {
			case strings.HasPrefix(line, "event: "):
				name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				if name == "ready" {
					close(ready)
				} else {
					out <- name + " " + strings.TrimPrefix(line, "data: ")
				}
			}
		}
	}()
	select {
	case <-ready:
	case <-time.After(2 * time.Second):
		t.Fatal("stream never became ready")
	}
	return out
}

func expectEvent(t *testing.T, ch <-chan string, nodeID string) {
	t.Helper()
	select {
	case got := <-ch:
		if !strings.Contains(got, `"node_id":"`+nodeID+`"`) {
			t.Fatalf("got %q, want an event for %s", got, nodeID)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("no event for %s", nodeID)
	}
}

func expectNoEvent(t *testing.T, ch <-chan string) {
	t.Helper()
	select {
	case got := <-ch:
		t.Fatalf("unexpected event %q", got)
	case <-time.After(150 * time.Millisecond):
	}
}

// A user only hears about nodes they can read; an admin hears about every node.
func TestEventsStreamOnlyVisibleNodes(t *testing.T) {
	f := newEventsFixture(t)
	member := f.openStream(t, "u-member")
	admin := f.openStream(t, "u-admin")

	f.bus.Publish(events.Event{Type: events.TypeNodeStatus, NodeID: "n-foreign", Data: map[string]any{"status": "online"}})
	expectEvent(t, admin, "n-foreign")
	expectNoEvent(t, member)

	for _, id := range []string{"n-granted", "n-own"} {
		f.bus.Publish(events.Event{Type: events.TypeJobUpdated, NodeID: id, Data: map[string]any{"job_id": "j", "status": "completed"}})
		expectEvent(t, member, id)
		expectEvent(t, admin, id)
	}
}

// Monitor results and alerts need monitors:read and alerts:read on the node, not just node:read.
func TestEventsStreamChecksPermissionPerEventType(t *testing.T) {
	f := newEventsFixture(t)
	member := f.openStream(t, "u-member")

	for _, typ := range []string{events.TypeMonitorUpdated, events.TypeAlertCreated} {
		f.bus.Publish(events.Event{Type: typ, NodeID: "n-basic"})
		expectNoEvent(t, member)
		f.bus.Publish(events.Event{Type: typ, NodeID: "n-granted"}) // viewer preset
		expectEvent(t, member, "n-granted")
	}
	f.bus.Publish(events.Event{Type: events.TypeNodeStatus, NodeID: "n-basic", Data: map[string]any{"status": "online"}})
	expectEvent(t, member, "n-basic")

	f.bus.Publish(events.Event{Type: "unknown.type", NodeID: "n-own"})
	expectNoEvent(t, member)
}

// A node enrolled after the stream opened is picked up when its first event arrives.
func TestEventsStreamPicksUpNewNodes(t *testing.T) {
	f := newEventsFixture(t)
	member := f.openStream(t, "u-member")
	owner := "u-member"
	f.nodes.nodes["n-new"] = &node.Node{ID: "n-new", OwnerID: &owner}

	f.bus.Publish(events.Event{Type: events.TypeNodeStatus, NodeID: "n-new", Data: map[string]any{"status": "online"}})
	expectEvent(t, member, "n-new")
}

func TestEventsStreamRequiresAuth(t *testing.T) {
	f := newEventsFixture(t)
	resp, err := http.Get(f.srv.URL + "/v1/events")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", resp.StatusCode)
	}
}
