// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
	"github.com/arturo/autohost-cloud-api/internal/handler"
	"github.com/go-chi/chi/v5"
)

type alertRepo struct {
	alert   *node.NodeAlert
	capture bool            // remember the last saved alert in saved
	saved   *node.NodeAlert // last saved alert when capture is set
}

func (r *alertRepo) Upsert(a *node.NodeAlert) (*node.NodeAlert, error) {
	if r.capture {
		cp := *a
		r.saved = &cp
	}
	return a, nil
}
func (r *alertRepo) FindByNodeID(string) (*node.NodeAlert, error) {
	if r.alert == nil {
		return nil, node.ErrNodeAlertNotFound
	}
	cp := *r.alert
	return &cp, nil
}
func (r *alertRepo) FindAllByOwnerID(string) ([]*node.NodeAlert, error) {
	return []*node.NodeAlert{r.alert}, nil
}

// fakeBotRepo holds saved Telegram bots by ID.
type fakeBotRepo struct {
	bots map[string]*identity.TelegramBot
}

func (r *fakeBotRepo) Create(b *identity.TelegramBot) (*identity.TelegramBot, error) { return b, nil }
func (r *fakeBotRepo) Update(b *identity.TelegramBot) (*identity.TelegramBot, error) { return b, nil }
func (r *fakeBotRepo) Delete(string, string) error                                   { return nil }
func (r *fakeBotRepo) FindByID(id string) (*identity.TelegramBot, error) {
	if b, ok := r.bots[id]; ok {
		cp := *b
		return &cp, nil
	}
	return nil, identity.ErrTelegramBotNotFound
}
func (r *fakeBotRepo) ListByUserID(string) ([]*identity.TelegramBot, error) { return nil, nil }

const (
	ownBotID     = "11111111-1111-4111-8111-111111111111"
	foreignBotID = "22222222-2222-4222-8222-222222222222"
)

type alertFixture struct {
	router http.Handler
	alerts *alertRepo
	sent   []string // "token|chat" of every test message
}

// newAlertFixture: user-1 owns node-123 and bot ownBotID; "viewer" has the viewer preset on the node;
// foreignBotID belongs to someone else.
func newAlertFixture(t *testing.T, stored *node.NodeAlert) *alertFixture {
	t.Helper()
	owner := "user-1"
	nodeRepo := &MockNodeRepo{nodes: map[string]*node.Node{"node-123": {ID: "node-123", OwnerID: &owner}}}
	f := &alertFixture{alerts: &alertRepo{alert: stored}}

	rbacRepo := newMockRBACRepoHandler()
	rbacRepo.users[owner] = &identity.User{ID: owner, Role: identity.RoleMember, IsActive: true}
	rbacRepo.users["viewer"] = &identity.User{ID: "viewer", Role: identity.RoleMember, IsActive: true}
	rbacRepo.nodeOwners["node-123"] = &owner
	rbacRepo.nodePerms["viewer:node-123"] = &identity.NodePermissionGrant{
		UserID: "viewer", NodeID: "node-123", RolePreset: identity.NodePresetViewer,
		Permissions: identity.PresetViewerPermissions,
	}
	bots := identity.NewTelegramBotService(&fakeBotRepo{bots: map[string]*identity.TelegramBot{
		ownBotID:     {ID: ownBotID, UserID: owner, BotToken: "111:own-token-aaaaaaaaaaaaaaaaaaaa", ChatID: "-1"},
		foreignBotID: {ID: foreignBotID, UserID: "someone-else", BotToken: "222:foreign-token-bbbbbbbbbbbbbbb", ChatID: "-2"},
	}})

	h := handler.NewNodeAlertHandler(node.NewNodeAlertService(f.alerts), node.NewNodeService(nodeRepo), bots)
	h.SetRBACService(identity.NewRBACService(rbacRepo))
	h.SetTelegramSender(func(token, chat, _ string) error {
		f.sent = append(f.sent, token+"|"+chat)
		return nil
	})
	r := chi.NewRouter()
	r.Mount("/v1/node-alerts", h.Routes())
	f.router = r
	return f
}

func (f *alertFixture) do(t *testing.T, method, user, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+generateToken(user, user+"@example.com"))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	return rec
}

// The Telegram bot token controls the bot: nobody gets it back, managers only see its end.
func TestNodeAlertHandler_NeverReturnsBotToken(t *testing.T) {
	f := newAlertFixture(t, &node.NodeAlert{NodeID: "node-123", TelegramBotToken: "123:secret-token-abcd", TelegramChatID: "-100"})

	for _, tc := range []struct{ user, wantHint string }{
		{"user-1", "…abcd"},
		{"viewer", ""},
	} {
		t.Run(tc.user, func(t *testing.T) {
			rec := f.do(t, http.MethodGet, tc.user, "/v1/node-alerts/node-123", "")
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body: %s)", rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "secret") || strings.Contains(rec.Body.String(), `"telegram_bot_token"`) {
				t.Fatalf("response leaks the token: %s", rec.Body.String())
			}
			var got map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if hint, _ := got["telegram_bot_token_hint"].(string); hint != tc.wantHint {
				t.Errorf("telegram_bot_token_hint = %q, want %q", hint, tc.wantHint)
			}
			if got["telegram_chat_id"] != "-100" {
				t.Errorf("telegram_chat_id = %v, want -100", got["telegram_chat_id"])
			}
		})
	}
}

// Saving without a token keeps the stored one, since clients never see it.
func TestNodeAlertHandler_UpsertKeepsStoredToken(t *testing.T) {
	f := newAlertFixture(t, &node.NodeAlert{NodeID: "node-123", TelegramBotToken: "123:secret-token-abcd", TelegramChatID: "-100"})
	rec := f.do(t, http.MethodPut, "user-1", "/v1/node-alerts/node-123", `{"telegram_chat_id":"-200","alert_on_offline":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("response leaks the token: %s", rec.Body.String())
	}

	// Saved alerts come back from the fake as they were stored.
	f2 := newAlertFixture(t, &node.NodeAlert{NodeID: "node-123", TelegramBotToken: "123:secret-token-abcd", TelegramChatID: "-100"})
	f2.alerts.capture = true
	f2.do(t, http.MethodPut, "user-1", "/v1/node-alerts/node-123", `{"telegram_chat_id":"-200"}`)
	if got := f2.alerts.saved; got == nil || got.TelegramBotToken != "123:secret-token-abcd" || got.TelegramChatID != "-200" {
		t.Fatalf("saved %+v, want the stored token with the new chat", got)
	}
	// Clearing the chat turns Telegram off: the token is not kept.
	f2.do(t, http.MethodPut, "user-1", "/v1/node-alerts/node-123", `{"telegram_chat_id":""}`)
	if got := f2.alerts.saved; got.TelegramBotToken != "" {
		t.Fatalf("token kept after clearing the chat: %+v", got)
	}
}

// A saved bot must be the caller's, or the one the node already uses.
func TestNodeAlertHandler_UpsertChecksBotOwner(t *testing.T) {
	foreign := foreignBotID
	cases := []struct {
		name   string
		stored *node.NodeAlert
		botID  string
		want   int
	}{
		{"own bot", &node.NodeAlert{NodeID: "node-123"}, ownBotID, http.StatusOK},
		{"someone else's bot", &node.NodeAlert{NodeID: "node-123"}, foreignBotID, http.StatusBadRequest},
		{"bot the node already uses", &node.NodeAlert{NodeID: "node-123", TelegramBotID: &foreign}, foreignBotID, http.StatusOK},
		{"malformed id", &node.NodeAlert{NodeID: "node-123"}, "not-a-uuid", http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newAlertFixture(t, tc.stored)
			rec := f.do(t, http.MethodPut, "user-1", "/v1/node-alerts/node-123", `{"telegram_bot_id":"`+tc.botID+`"}`)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}

// The test button uses the saved token on the server; viewers cannot use it.
func TestNodeAlertHandler_TestUsesSavedConfig(t *testing.T) {
	f := newAlertFixture(t, &node.NodeAlert{NodeID: "node-123", TelegramBotToken: "123:secret-token-abcd", TelegramChatID: "-100"})

	if rec := f.do(t, http.MethodPost, "viewer", "/v1/node-alerts/node-123/test", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer: status = %d, want 403", rec.Code)
	}
	if rec := f.do(t, http.MethodPost, "user-1", "/v1/node-alerts/node-123/test", ""); rec.Code != http.StatusOK {
		t.Fatalf("owner: status = %d (%s)", rec.Code, rec.Body.String())
	}
	if rec := f.do(t, http.MethodPost, "user-1", "/v1/node-alerts/node-123/test", `{"telegram_chat_id":"-300"}`); rec.Code != http.StatusOK {
		t.Fatalf("other chat: status = %d (%s)", rec.Code, rec.Body.String())
	}
	want := []string{"123:secret-token-abcd|-100", "123:secret-token-abcd|-300"}
	if strings.Join(f.sent, ",") != strings.Join(want, ",") {
		t.Fatalf("sent %v, want %v", f.sent, want)
	}

	empty := newAlertFixture(t, nil)
	if rec := empty.do(t, http.MethodPost, "user-1", "/v1/node-alerts/node-123/test", ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("no saved config: status = %d, want 400", rec.Code)
	}
}

// alert_on_backup_failure: omitted keeps the saved value, or turns it on for a new config.
func TestNodeAlertHandler_UpsertBackupFailureSwitch(t *testing.T) {
	cases := []struct {
		name   string
		stored *node.NodeAlert
		body   string
		want   bool
	}{
		{"new config, omitted", nil, `{"alert_on_offline":true}`, true},
		{"saved off, omitted", &node.NodeAlert{NodeID: "node-123"}, `{"alert_on_offline":true}`, false},
		{"saved on, omitted", &node.NodeAlert{NodeID: "node-123", AlertOnBackupFailure: true}, `{}`, true},
		{"turned off", &node.NodeAlert{NodeID: "node-123", AlertOnBackupFailure: true}, `{"alert_on_backup_failure":false}`, false},
		{"turned on", &node.NodeAlert{NodeID: "node-123"}, `{"alert_on_backup_failure":true}`, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newAlertFixture(t, c.stored)
			f.alerts.capture = true
			rec := f.do(t, http.MethodPut, "user-1", "/v1/node-alerts/node-123", c.body)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d (%s)", rec.Code, rec.Body.String())
			}
			if f.alerts.saved == nil || f.alerts.saved.AlertOnBackupFailure != c.want {
				t.Fatalf("saved %+v, want alert_on_backup_failure %v", f.alerts.saved, c.want)
			}
		})
	}

	// A node without a config reports the default.
	f := newAlertFixture(t, nil)
	rec := f.do(t, http.MethodGet, "user-1", "/v1/node-alerts/node-123", "")
	if !strings.Contains(rec.Body.String(), `"alert_on_backup_failure":true`) {
		t.Fatalf("GET without a config = %s", rec.Body.String())
	}
}
