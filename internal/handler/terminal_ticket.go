// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// terminalTicketTTL is how long a terminal ticket can be used: just long enough for the browser to open
// the WebSocket after asking for it.
const terminalTicketTTL = 30 * time.Second

var errTerminalTicket = errors.New("invalid or expired terminal ticket")

// terminalTicket is what a ticket stands for: one terminal session of a user on a node.
type terminalTicket struct {
	UserID string `json:"uid"`
	Email  string `json:"email,omitempty"`
	NodeID string `json:"node_id"`
	// Set when the ticket was requested with a personal API token: the session keeps that token's scope.
	APITokenID          string   `json:"api_token_id,omitempty"`
	APITokenScope       string   `json:"api_token_scope,omitempty"`
	APITokenPermissions []string `json:"api_token_permissions,omitempty"`
}

// terminalTicketStore issues single-use tickets that open the terminal WebSocket, so the browser never
// handles the session token (a WebSocket cannot send headers, and query strings end up in proxy logs).
// With Redis, a ticket issued by one API instance can be used on another; without it, they live in memory.
type terminalTicketStore struct {
	rdb *redis.Client

	mu  sync.Mutex
	mem map[string]memTicket
	now func() time.Time
}

type memTicket struct {
	t       terminalTicket
	expires time.Time
}

func newTerminalTicketStore(rdb *redis.Client) *terminalTicketStore {
	return &terminalTicketStore{rdb: rdb, mem: map[string]memTicket{}, now: time.Now}
}

func terminalTicketKey(id string) string { return "terminal:ticket:" + id }

// Issue returns a new ticket for t.
func (s *terminalTicketStore) Issue(ctx context.Context, t terminalTicket) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	id := hex.EncodeToString(b)
	if s.rdb != nil {
		raw, err := json.Marshal(t)
		if err != nil {
			return "", err
		}
		return id, s.rdb.Set(ctx, terminalTicketKey(id), raw, terminalTicketTTL).Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for k, v := range s.mem { // drop expired ones so the map stays small
		if now.After(v.expires) {
			delete(s.mem, k)
		}
	}
	s.mem[id] = memTicket{t: t, expires: now.Add(terminalTicketTTL)}
	return id, nil
}

// Redeem consumes a ticket: it works once, before it expires.
func (s *terminalTicketStore) Redeem(ctx context.Context, id string) (terminalTicket, error) {
	if len(id) != 64 {
		return terminalTicket{}, errTerminalTicket
	}
	if s.rdb != nil {
		raw, err := s.rdb.GetDel(ctx, terminalTicketKey(id)).Bytes()
		if err != nil {
			return terminalTicket{}, errTerminalTicket
		}
		var t terminalTicket
		if err := json.Unmarshal(raw, &t); err != nil {
			return terminalTicket{}, errTerminalTicket
		}
		return t, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.mem[id]
	delete(s.mem, id)
	if !ok || s.now().After(m.expires) {
		return terminalTicket{}, errTerminalTicket
	}
	return m.t, nil
}
