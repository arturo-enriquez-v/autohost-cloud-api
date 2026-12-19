// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/redis/go-redis/v9"

	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
)

func TestTerminalTicketStoreInMemory(t *testing.T) {
	ctx := context.Background()
	s := newTerminalTicketStore(nil)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }

	id, err := s.Issue(ctx, terminalTicket{UserID: "u1", NodeID: "n1"})
	if err != nil || len(id) != 64 {
		t.Fatalf("issue: %q, %v", id, err)
	}
	other, _ := s.Issue(ctx, terminalTicket{UserID: "u1", NodeID: "n1"})
	if other == id {
		t.Fatal("tickets are not random")
	}
	if got, err := s.Redeem(ctx, id); err != nil || got.UserID != "u1" || got.NodeID != "n1" {
		t.Fatalf("redeem: %+v, %v", got, err)
	}
	if _, err := s.Redeem(ctx, id); err == nil {
		t.Fatal("a ticket worked twice")
	}

	now = now.Add(terminalTicketTTL + time.Second)
	if _, err := s.Redeem(ctx, other); err == nil {
		t.Fatal("an expired ticket worked")
	}
	if _, err := s.Redeem(ctx, "short"); err == nil {
		t.Fatal("a malformed ticket worked")
	}
}

// The WebSocket route accepts a ticket once and only for its node; without one it still needs a credential.
func TestTerminalTicketAuth(t *testing.T) {
	h := NewNodeTerminalHandler(nil, nil, nil)
	var gotClaims *middleware.Claims
	r := chi.NewRouter()
	r.With(h.ticketOrAuth).Get("/v1/nodes/{nodeId}/terminal", func(w http.ResponseWriter, r *http.Request) {
		gotClaims = middleware.GetClaims(r.Context())
		w.WriteHeader(http.StatusTeapot)
	})
	open := func(node, query string) int {
		gotClaims = nil
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/nodes/"+node+"/terminal"+query, nil))
		return rec.Code
	}

	ctx := context.Background()
	scoped := terminalTicket{UserID: "u1", Email: "u1@example.com", NodeID: "n1", APITokenID: "tok", APITokenScope: "custom", APITokenPermissions: []string{"terminal:exec"}}
	id, _ := h.tickets.Issue(ctx, scoped)

	if code := open("n2", "?ticket="+id); code != http.StatusUnauthorized {
		t.Fatalf("ticket of n1 on n2: status %d", code)
	}
	// Trying it on another node burns it too.
	if code := open("n1", "?ticket="+id); code != http.StatusUnauthorized {
		t.Fatalf("ticket reused after a failed attempt: status %d", code)
	}

	id, _ = h.tickets.Issue(ctx, scoped)
	if code := open("n1", "?ticket="+id); code != http.StatusTeapot {
		t.Fatalf("valid ticket: status %d", code)
	}
	want := &middleware.Claims{UserID: "u1", Email: "u1@example.com", APITokenID: "tok", APITokenScope: "custom", APITokenPermissions: []string{"terminal:exec"}}
	if !reflect.DeepEqual(gotClaims, want) {
		t.Errorf("claims = %+v, want %+v", gotClaims, want)
	}
	if code := open("n1", "?ticket="+id); code != http.StatusUnauthorized {
		t.Fatalf("ticket used twice: status %d", code)
	}
	if code := open("n1", ""); code != http.StatusUnauthorized {
		t.Fatalf("no credential: status %d", code)
	}
}

func TestTerminalTicketStoreRedis(t *testing.T) {
	addr := os.Getenv("REDIS_ADDR")
	if os.Getenv("AUTOHOST_REDIS_INTEGRATION") != "1" || addr == "" {
		t.Skip("set AUTOHOST_REDIS_INTEGRATION=1 and REDIS_ADDR to run")
	}
	ctx := context.Background()
	rdb := redis.NewClient(&redis.Options{Addr: addr})
	defer rdb.Close()
	// Two API instances sharing Redis: issued on one, redeemed on the other, once.
	a, b := newTerminalTicketStore(rdb), newTerminalTicketStore(rdb)
	id, err := a.Issue(ctx, terminalTicket{UserID: "u1", NodeID: "n1"})
	if err != nil {
		t.Fatal(err)
	}
	if ttl := rdb.TTL(ctx, terminalTicketKey(id)).Val(); ttl <= 0 || ttl > terminalTicketTTL {
		t.Errorf("ttl = %v", ttl)
	}
	if got, err := b.Redeem(ctx, id); err != nil || got.UserID != "u1" {
		t.Fatalf("redeem on the other instance: %+v, %v", got, err)
	}
	if _, err := a.Redeem(ctx, id); err == nil {
		t.Fatal("a ticket worked twice")
	}
}
