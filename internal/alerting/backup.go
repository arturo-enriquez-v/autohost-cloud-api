// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

// Package alerting tells users about problems through the channels they already use for node alerts: an
// alert event (Alerts page and notification bell), the node's Telegram bot, and email.
package alerting

import (
	"context"
	"fmt"
	"html"
	"log"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/core/apps"
	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
	"github.com/arturo/autohost-cloud-api/internal/platform"
)

// Dependencies, as interfaces so they can be faked in tests.
type (
	NodeLookup interface {
		GetByID(id string) (*node.Node, error)
	}
	NodeAlertConfigs interface {
		FindByNodeID(nodeID string) (*node.NodeAlert, error)
	}
	AlertEvents interface {
		Create(event *node.AlertEvent) (*node.AlertEvent, error)
	}
	UserLookup interface {
		GetByID(id string) (*identity.User, error)
	}
	EmailSender interface {
		SendSystemAlert(ctx context.Context, alert identity.SystemAlert) error
	}
	TelegramSender func(botToken, chatID, message string) error
)

// BackupAlerter reports failed scheduled backups (apps.BackupFailureNotifier). Each channel is best effort:
// one failing does not stop the others.
type BackupAlerter struct {
	nodes    NodeLookup
	configs  NodeAlertConfigs
	events   AlertEvents
	users    UserLookup
	email    EmailSender
	telegram TelegramSender
}

func NewBackupAlerter(nodes NodeLookup, configs NodeAlertConfigs, events AlertEvents, users UserLookup, email EmailSender) *BackupAlerter {
	return &BackupAlerter{nodes: nodes, configs: configs, events: events, users: users, email: email, telegram: platform.SendTelegramMessage}
}

// BackupFailed records an alert event for the backup's owner and sends it to the node's Telegram chat (if
// configured) and by email, unless the node's alert config turned backup alerts off.
func (a *BackupAlerter) BackupFailed(rec *apps.BackupRecord) {
	nodeName := rec.NodeID
	if a.nodes != nil {
		if n, err := a.nodes.GetByID(rec.NodeID); err == nil && n != nil && n.Hostname != "" {
			nodeName = n.Hostname
		}
	}
	reason := "unknown error"
	if rec.ErrorMessage != nil && *rec.ErrorMessage != "" {
		reason = *rec.ErrorMessage
	}

	if a.events != nil {
		userID := rec.UserID
		ev := &node.AlertEvent{
			UserID:    &userID,
			NodeID:    rec.NodeID,
			AlertType: node.AlertEventTypeBackup,
			Message:   fmt.Sprintf("Scheduled backup of %s failed: %s", rec.ContainerName, reason),
		}
		if _, err := a.events.Create(ev); err != nil {
			log.Printf("[ERROR] alerting: persist backup alert for %s on node %s: %v", rec.ContainerName, rec.NodeID, err)
		}
	}

	var cfg *node.NodeAlert
	if a.configs != nil {
		if c, err := a.configs.FindByNodeID(rec.NodeID); err == nil {
			cfg = c
		}
	}
	if cfg != nil && !cfg.AlertOnBackupFailure {
		return
	}

	if cfg != nil && a.telegram != nil {
		if cfg.TelegramBotToken != "" && cfg.TelegramChatID != "" {
			msg := fmt.Sprintf("🔴 <b>AutoHost backup failed</b>\nNode: <b>%s</b>\nContainer: <code>%s</code>\n%s",
				html.EscapeString(nodeName), html.EscapeString(rec.ContainerName), html.EscapeString(reason))
			if err := a.telegram(cfg.TelegramBotToken, cfg.TelegramChatID, msg); err != nil {
				log.Printf("[alerting] telegram backup alert for node %s: %v", rec.NodeID, err)
			}
		}
	}

	if a.email != nil {
		recipient := ""
		if rec.UserEmail != nil {
			recipient = *rec.UserEmail
		} else if a.users != nil {
			if u, err := a.users.GetByID(rec.UserID); err == nil && u != nil {
				recipient = u.Email
			}
		}
		if recipient == "" {
			return
		}
		err := a.email.SendSystemAlert(context.Background(), identity.SystemAlert{
			Recipient:    recipient,
			Severity:     string(identity.SeverityCritical),
			Service:      "Backups",
			Title:        fmt.Sprintf("Scheduled backup of %s on %s failed", rec.ContainerName, nodeName),
			Timestamp:    time.Now().UTC().Format("2006-01-02 15:04:05 UTC"),
			MarkdownLogs: "```\n" + reason + "\n```",
			Metadata: map[string]string{
				"Node":      nodeName,
				"Node ID":   rec.NodeID,
				"Container": rec.ContainerName,
				"Method":    rec.BackupMethod,
				"Started":   rec.StartedAt.UTC().Format("2006-01-02 15:04:05 UTC"),
			},
		})
		if err != nil {
			log.Printf("[ERROR] alerting: email backup alert for %s on node %s: %v", rec.ContainerName, rec.NodeID, err)
		}
	}
}
