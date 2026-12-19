// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package identity

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// The email follows the event the history records (apps.DetectAutoHealEvent), not its own comparison of
// the states: no event, no email.
func TestAutoHealAlert(t *testing.T) {
	failed, acted := int64(1724626500), int64(1724626600)
	base := AutoHealAlertContext{
		Recipient:   "user@example.com",
		ServiceName: "autohost-ollama",
		NodeID:      "node-1",
		OldState:    AutoHealState{Status: "DEGRADED", FailureStartedAt: &failed},
		NewState:    AutoHealState{Status: "COOLING_DOWN", FailureStartedAt: &failed, LastActionTimestamp: &acted},
	}
	cases := []struct {
		event     string
		attempt   int
		wantTitle string
	}{
		{"restart", 2, "Restarting service"},
		{"recreate", 1, "Recreat"},
		{"gave_up", 0, ""},
		{"recovered", 0, ""},
		{"", 0, "-"},
		{"unknown", 0, "-"},
	}
	for _, c := range cases {
		ac := base
		ac.Event, ac.Attempt = c.event, c.attempt
		alert, ok := autoHealAlert(ac, time.Unix(acted, 0))
		if c.wantTitle == "-" {
			if ok {
				t.Errorf("event %q: sent %q, want no email", c.event, alert.Title)
			}
			continue
		}
		if !ok || alert.Recipient != "user@example.com" || !strings.Contains(alert.Title, c.wantTitle) {
			t.Errorf("event %q: ok=%v title=%q, want a title with %q", c.event, ok, alert.Title, c.wantTitle)
		}
		if c.attempt > 0 && !strings.Contains(alert.MarkdownLogs, fmt.Sprintf("Attempt %d", c.attempt)) {
			t.Errorf("event %q: body does not mention attempt %d", c.event, c.attempt)
		}
	}
}
