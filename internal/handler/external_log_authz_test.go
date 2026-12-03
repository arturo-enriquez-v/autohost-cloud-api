// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/arturo/autohost-cloud-api/internal/core/node"
	"github.com/arturo/autohost-cloud-api/internal/handler"
)

type extLogMemRepo struct {
	node.ExternalLogRepository
	mu     sync.Mutex
	tokens map[string]*node.ExternalLogToken // by hash
	logs   []*node.ExternalLog
}

func (m *extLogMemRepo) CreateToken(_ context.Context, userID, name, hash, prefix string, nodeID *string) (*node.ExternalLogToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := &node.ExternalLogToken{ID: "tok-" + name, UserID: userID, Name: name, TokenHash: hash, TokenPrefix: prefix, NodeID: nodeID}
	m.tokens[hash] = t
	return t, nil
}
func (m *extLogMemRepo) GetTokenByHash(_ context.Context, hash string) (*node.ExternalLogToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if t, ok := m.tokens[hash]; ok {
		return t, nil
	}
	return nil, errors.New("not found")
}
func (m *extLogMemRepo) UpdateTokenLastSeen(context.Context, string) error { return nil }
func (m *extLogMemRepo) InsertLog(_ context.Context, l *node.ExternalLog) (*node.ExternalLog, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.logs = append(m.logs, l)
	return l, nil
}

// Ingestion tokens and entries may only point at nodes their owner can see, and an entry cannot move a
// token bound to a node to another one (before, both accepted any node ID).
func TestExternalLogNodeAuthz(t *testing.T) {
	userA, userB := "user-a", "user-b"
	nodeRepo := &MockNodeRepo{nodes: map[string]*node.Node{
		"node-a": {ID: "node-a", OwnerID: &userA},
		"node-b": {ID: "node-b", OwnerID: &userB},
	}}
	repo := &extLogMemRepo{tokens: map[string]*node.ExternalLogToken{}}
	h := handler.NewExternalLogHandler(node.NewExternalLogService(repo), node.NewNodeService(nodeRepo))
	r := chi.NewRouter()
	r.Mount("/v1/external-log-tokens", h.UserTokenRoutes())
	r.Mount("/v1/external-logs/ingest", h.IngestRoutes())

	do := func(path, auth, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+auth)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	createToken := func(name, nodeField string) (int, string) {
		rec := do("/v1/external-log-tokens", generateToken(userA, "a@example.com"), `{"name":"`+name+`"`+nodeField+`}`)
		var out struct {
			RawToken string `json:"raw_token"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out.RawToken
	}

	if code, _ := createToken("foreign", `,"node_id":"node-b"`); code != http.StatusForbidden {
		t.Fatalf("token for another user's node: status %d, want 403", code)
	}
	if code, _ := createToken("missing", `,"node_id":"node-x"`); code != http.StatusForbidden {
		t.Fatalf("token for a missing node: status %d, want 403", code)
	}
	code, bound := createToken("bound", `,"node_id":"node-a"`)
	if code != http.StatusCreated {
		t.Fatalf("token for own node: status %d", code)
	}
	code, free := createToken("free", "")
	if code != http.StatusCreated {
		t.Fatalf("token without node: status %d", code)
	}

	cases := []struct {
		name, token, body string
		want              int
	}{
		{"bound token, other node", bound, `{"title":"x","node_id":"node-b"}`, http.StatusBadRequest},
		{"bound token, own node", bound, `{"title":"x","node_id":"node-a"}`, http.StatusCreated},
		{"bound token, no node", bound, `{"title":"x"}`, http.StatusCreated},
		{"free token, foreign node", free, `{"title":"x","node_id":"node-b"}`, http.StatusForbidden},
		{"free token, own node", free, `{"title":"x","node_id":"node-a"}`, http.StatusCreated},
	}
	for _, c := range cases {
		if rec := do("/v1/external-logs/ingest", c.token, c.body); rec.Code != c.want {
			t.Errorf("%s: status %d, want %d (%s)", c.name, rec.Code, c.want, rec.Body.String())
		}
	}
	for _, l := range repo.logs {
		if l.NodeID != nil && *l.NodeID == "node-b" {
			t.Fatalf("an entry was stored for another user's node")
		}
	}
}
