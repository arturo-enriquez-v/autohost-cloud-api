// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package node

import (
	"errors"
	"testing"
	"time"
)

type fakeAlertEventRepo struct{ err error }

func (r fakeAlertEventRepo) Create(e *AlertEvent) (*AlertEvent, error) {
	if r.err != nil {
		return nil, r.err
	}
	cp := *e
	cp.ID = "ev-1"
	return &cp, nil
}
func (fakeAlertEventRepo) ListByUserID(string, int, int) ([]*AlertEvent, error) { return nil, nil }
func (fakeAlertEventRepo) ListFiltered(string, AlertFilter, int, int) ([]*AlertEvent, int, error) {
	return nil, 0, nil
}
func (fakeAlertEventRepo) CountDistinctNodesWithRecentAlerts(string, time.Time) (int, error) {
	return 0, nil
}
func (fakeAlertEventRepo) ListNodeAlertSummaryByUserID(string, time.Time) ([]*NodeAlertSummary, error) {
	return nil, nil
}

// Stored alert events are announced (the panel's event stream); failed inserts are not.
func TestAlertEventServiceAnnouncesCreatedEvents(t *testing.T) {
	var got []*AlertEvent
	svc := NewAlertEventService(fakeAlertEventRepo{})
	svc.SetOnCreated(func(e *AlertEvent) { got = append(got, e) })
	if _, err := svc.Create(&AlertEvent{NodeID: "n1", AlertType: AlertEventTypeOffline}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "ev-1" || got[0].NodeID != "n1" {
		t.Fatalf("announced %+v", got)
	}

	failing := NewAlertEventService(fakeAlertEventRepo{err: errors.New("db down")})
	failing.SetOnCreated(func(e *AlertEvent) { got = append(got, e) })
	_, _ = failing.Create(&AlertEvent{NodeID: "n1"})
	if len(got) != 1 {
		t.Fatalf("a failed insert was announced: %+v", got)
	}
}
