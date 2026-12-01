// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package scheduler

import (
	"context"
	"testing"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/core/apps"
)

type fakeBackupStore struct {
	due      []*apps.BackupConfig
	next     map[string]*time.Time // stored next_run_at by config ID
	lastRun  map[string]time.Time
	disabled map[string]bool
	running  map[string]bool
	staleAge time.Duration
}

func newFakeBackupStore(cfgs ...*apps.BackupConfig) *fakeBackupStore {
	s := &fakeBackupStore{due: cfgs, next: map[string]*time.Time{}, lastRun: map[string]time.Time{}, disabled: map[string]bool{}, running: map[string]bool{}}
	for _, c := range cfgs {
		s.next[c.ID] = c.NextRunAt
	}
	return s
}

func (s *fakeBackupStore) ListDueConfigs(time.Time) ([]*apps.BackupConfig, error) { return s.due, nil }
func (s *fakeBackupStore) ClaimConfigRun(id string, prev *time.Time, next time.Time, ranAt *time.Time) (bool, error) {
	cur := s.next[id]
	if (cur == nil) != (prev == nil) || (cur != nil && !cur.Equal(*prev)) || s.disabled[id] {
		return false, nil
	}
	s.next[id] = &next
	if ranAt != nil {
		s.lastRun[id] = *ranAt
	}
	return true, nil
}
func (s *fakeBackupStore) DisableConfig(id string) error { s.disabled[id] = true; return nil }
func (s *fakeBackupStore) HasRunningRecord(id string, _ time.Time) (bool, error) {
	return s.running[id], nil
}
func (s *fakeBackupStore) FailStaleRecords(_ time.Time, maxAge time.Duration) (int, error) {
	s.staleAge = maxAge
	return 0, nil
}

type fakeStarter struct {
	runs      []string
	connected []bool
}

func (f *fakeStarter) RunScheduled(cfg *apps.BackupConfig, _ string, connected bool) (*apps.BackupRecord, error) {
	f.runs = append(f.runs, cfg.ID)
	f.connected = append(f.connected, connected)
	return &apps.BackupRecord{ID: "rec-" + cfg.ID}, nil
}

type fakeNodes map[string]bool

func (n fakeNodes) IsNodeConnected(id string) bool { return n[id] }

type fakePerms map[string]bool // userID -> allowed

func (p fakePerms) HasNodePermission(_ context.Context, userID, _, _ string) (bool, error) {
	return p[userID], nil
}

var schedNow = time.Date(2026, 12, 2, 3, 0, 30, 0, time.UTC)

func newTestBackupScheduler(store *fakeBackupStore, starter *fakeStarter, nodes fakeNodes, perms fakePerms) *BackupScheduler {
	s := NewBackupScheduler(store, starter, nodes, perms, func() string { return "http://api" })
	s.now = func() time.Time { return schedNow }
	return s
}

func due(id string, at time.Time) *apps.BackupConfig {
	return &apps.BackupConfig{ID: id, UserID: "owner", NodeID: "node-" + id, ContainerName: id, CronExpression: "0 3 * * *", Enabled: true, NextRunAt: &at}
}

func TestBackupSchedulerRunsDueBackupsOnce(t *testing.T) {
	prev := time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)
	store := newFakeBackupStore(due("db", prev))
	starter := &fakeStarter{}
	s := newTestBackupScheduler(store, starter, fakeNodes{"node-db": true}, fakePerms{"owner": true})

	s.RunDue(context.Background())
	if store.staleAge != runningBackupWindow {
		t.Errorf("stale backups not failed on the tick (max age %v)", store.staleAge)
	}
	if len(starter.runs) != 1 || !starter.connected[0] {
		t.Fatalf("runs = %v connected = %v", starter.runs, starter.connected)
	}
	if want := time.Date(2026, 12, 3, 3, 0, 0, 0, time.UTC); !store.next["db"].Equal(want) || !store.lastRun["db"].Equal(schedNow) {
		t.Errorf("next = %v, last = %v", store.next["db"], store.lastRun["db"])
	}
	// Another instance (or the next tick) seeing the old next_run_at does not run it again.
	s.RunDue(context.Background())
	if len(starter.runs) != 1 {
		t.Fatalf("ran twice: %v", starter.runs)
	}
}

func TestBackupSchedulerFirstSeenConfigWaitsForItsTime(t *testing.T) {
	cfg := due("db", time.Time{})
	cfg.NextRunAt = nil
	store := newFakeBackupStore(cfg)
	starter := &fakeStarter{}
	newTestBackupScheduler(store, starter, fakeNodes{"node-db": true}, fakePerms{"owner": true}).RunDue(context.Background())
	if len(starter.runs) != 0 {
		t.Fatalf("a config enabled before the scheduler ran immediately")
	}
	if store.next["db"] == nil || !store.next["db"].Equal(time.Date(2026, 12, 3, 3, 0, 0, 0, time.UTC)) {
		t.Errorf("next = %v", store.next["db"])
	}
}

func TestBackupSchedulerSkipsAndDisables(t *testing.T) {
	prev := time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC)
	revoked := due("revoked", prev)
	revoked.UserID = "former-member"
	badCron := due("badcron", prev)
	badCron.CronExpression = "* * * * *"
	busy := due("busy", prev)
	offline := due("offline", prev)

	store := newFakeBackupStore(revoked, badCron, busy, offline)
	store.running["busy"] = true
	starter := &fakeStarter{}
	nodes := fakeNodes{"node-revoked": true, "node-badcron": true, "node-busy": true}
	newTestBackupScheduler(store, starter, nodes, fakePerms{"owner": true}).RunDue(context.Background())

	if !store.disabled["revoked"] || !store.disabled["badcron"] {
		t.Errorf("disabled = %v, want revoked and badcron", store.disabled)
	}
	// Only the offline one is started (and recorded as failed by the runner); busy waits for the next time.
	if len(starter.runs) != 1 || starter.runs[0] != "offline" || starter.connected[0] {
		t.Fatalf("runs = %v connected = %v", starter.runs, starter.connected)
	}
	if store.next["busy"] == nil || !store.next["busy"].After(prev) {
		t.Errorf("a skipped backup must still move to its next time: %v", store.next["busy"])
	}
}
