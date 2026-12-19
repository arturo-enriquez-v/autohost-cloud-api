// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package alerting

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/core/apps"
	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
)

type fakeNodes struct{}

func (fakeNodes) GetByID(id string) (*node.Node, error) {
	return &node.Node{ID: id, Hostname: "nas"}, nil
}

type fakeConfigs map[string]*node.NodeAlert

func (c fakeConfigs) FindByNodeID(id string) (*node.NodeAlert, error) {
	if a, ok := c[id]; ok {
		return a, nil
	}
	return nil, node.ErrNodeAlertNotFound
}

type fakeEvents struct{ got []*node.AlertEvent }

func (e *fakeEvents) Create(ev *node.AlertEvent) (*node.AlertEvent, error) {
	e.got = append(e.got, ev)
	return ev, nil
}

type fakeUsers map[string]string

func (u fakeUsers) GetByID(id string) (*identity.User, error) {
	if email, ok := u[id]; ok {
		return &identity.User{ID: id, Email: email}, nil
	}
	return nil, errors.New("not found")
}

type fakeEmail struct{ got []identity.SystemAlert }

func (e *fakeEmail) SendSystemAlert(_ context.Context, a identity.SystemAlert) error {
	e.got = append(e.got, a)
	return nil
}

type sentTelegram struct{ token, chat, msg string }

func newTestAlerter(configs fakeConfigs) (*BackupAlerter, *fakeEvents, *fakeEmail, *[]sentTelegram) {
	events, email := &fakeEvents{}, &fakeEmail{}
	var sent []sentTelegram
	a := NewBackupAlerter(fakeNodes{}, configs, events, fakeUsers{"owner": "owner@example.com"}, email)
	a.telegram = func(token, chat, msg string) error {
		sent = append(sent, sentTelegram{token, chat, msg})
		return nil
	}
	return a, events, email, &sent
}

func failedRecord(reason string) *apps.BackupRecord {
	return &apps.BackupRecord{
		ID: "rec-1", NodeID: "node-1", UserID: "owner", ContainerName: "db<1>", BackupMethod: "pg_dump",
		TriggerType: apps.TriggerScheduled, Status: "failed", ErrorMessage: &reason, StartedAt: time.Now(),
	}
}

func TestBackupFailedUsesEveryChannel(t *testing.T) {
	a, events, email, sent := newTestAlerter(fakeConfigs{"node-1": {TelegramBotToken: "tok", TelegramChatID: "42", AlertOnBackupFailure: true}})
	a.BackupFailed(failedRecord("pg_dump failed: container is not running"))

	if len(events.got) != 1 {
		t.Fatalf("events = %d", len(events.got))
	}
	ev := events.got[0]
	if ev.AlertType != node.AlertEventTypeBackup || ev.NodeID != "node-1" || ev.UserID == nil || *ev.UserID != "owner" {
		t.Errorf("event = %+v", ev)
	}
	if ev.Message != "Scheduled backup of db<1> failed: pg_dump failed: container is not running" {
		t.Errorf("event message = %q", ev.Message)
	}

	if len(*sent) != 1 || (*sent)[0].token != "tok" || (*sent)[0].chat != "42" {
		t.Fatalf("telegram = %+v", *sent)
	}
	// The message is HTML: names coming from containers are escaped.
	if msg := (*sent)[0].msg; !strings.Contains(msg, "db&lt;1&gt;") || !strings.Contains(msg, "<b>nas</b>") {
		t.Errorf("telegram message = %q", msg)
	}

	if len(email.got) != 1 || email.got[0].Recipient != "owner@example.com" || email.got[0].Severity != "CRITICAL" ||
		!strings.Contains(email.got[0].Title, "db<1> on nas") || email.got[0].Metadata["Container"] != "db<1>" {
		t.Fatalf("email = %+v", email.got)
	}
}

func TestBackupFailedWithoutTelegramOrKnownEmail(t *testing.T) {
	a, events, email, sent := newTestAlerter(fakeConfigs{"node-1": {AlertOnBackupFailure: true}}) // alert config without a bot
	rec := failedRecord("boom")
	rec.UserID = "ghost"
	a.BackupFailed(rec)
	if len(events.got) != 1 || len(*sent) != 0 || len(email.got) != 0 {
		t.Fatalf("events %d, telegram %d, email %d", len(events.got), len(*sent), len(email.got))
	}

	// The email from the record (joined from users) is used when present.
	addr := "joined@example.com"
	rec.UserEmail = &addr
	a.BackupFailed(rec)
	if len(email.got) != 1 || email.got[0].Recipient != addr {
		t.Fatalf("email = %+v", email.got)
	}
}

// Turning backup alerts off in the node's alert config stops Telegram and email; the alert event is still
// recorded. A node without an alert config gets the email.
func TestBackupFailedRespectsTheNodeSwitch(t *testing.T) {
	a, events, email, sent := newTestAlerter(fakeConfigs{"node-1": {TelegramBotToken: "tok", TelegramChatID: "42"}})
	a.BackupFailed(failedRecord("boom"))
	if len(events.got) != 1 || len(*sent) != 0 || len(email.got) != 0 {
		t.Fatalf("switched off: events %d, telegram %d, email %d", len(events.got), len(*sent), len(email.got))
	}

	a, events, email, sent = newTestAlerter(fakeConfigs{})
	a.BackupFailed(failedRecord("boom"))
	if len(events.got) != 1 || len(*sent) != 0 || len(email.got) != 1 {
		t.Fatalf("no alert config: events %d, telegram %d, email %d", len(events.got), len(*sent), len(email.got))
	}
}
