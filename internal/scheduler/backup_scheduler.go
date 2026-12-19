// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package scheduler

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/core/apps"
	"github.com/arturo/autohost-cloud-api/internal/core/identity"
)

// runningBackupWindow is how long a backup may stay running. After that it is assumed lost (the agent
// never reported): it is marked as failed and no longer blocks the next scheduled one.
const runningBackupWindow = 6 * time.Hour

// BackupStore is the part of apps.BackupService the scheduler uses.
type BackupStore interface {
	ListDueConfigs(now time.Time) ([]*apps.BackupConfig, error)
	ClaimConfigRun(id string, prev *time.Time, next time.Time, ranAt *time.Time) (bool, error)
	DisableConfig(id string) error
	HasRunningRecord(configID string, since time.Time) (bool, error)
	FailStaleRecords(now time.Time, maxAge time.Duration) (int, error)
}

// BackupStarter starts a scheduled backup (apps.BackupRunner).
type BackupStarter interface {
	RunScheduled(cfg *apps.BackupConfig, apiURL string, nodeConnected bool) (*apps.BackupRecord, error)
}

// NodeConnectivity reports whether a node's agent is connected (grpc.NodeAgentServer).
type NodeConnectivity interface {
	IsNodeConnected(nodeID string) bool
}

// BackupScheduler runs the backups of enabled configurations at the times of their cron expression (UTC).
// Missed runs (API down) are not caught up: a configuration due in the past runs once and moves on to its
// next time.
type BackupScheduler struct {
	store  BackupStore
	runner BackupStarter
	nodes  NodeConnectivity
	perms  PermissionChecker
	apiURL func() string
	now    func() time.Time
}

func NewBackupScheduler(store BackupStore, runner BackupStarter, nodes NodeConnectivity, perms PermissionChecker, apiURL func() string) *BackupScheduler {
	return &BackupScheduler{store: store, runner: runner, nodes: nodes, perms: perms, apiURL: apiURL, now: time.Now}
}

// Start checks for due backups every minute until ctx is cancelled.
func (s *BackupScheduler) Start(ctx context.Context) {
	log.Println("[backup-scheduler] started, checking every minute for due backups")
	s.RunDue(ctx)
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			log.Println("[backup-scheduler] shutting down")
			return
		case <-ticker.C:
			s.RunDue(ctx)
		}
	}
}

// RunDue fails the backups that have been running for too long and starts every backup that is due now.
func (s *BackupScheduler) RunDue(ctx context.Context) {
	now := s.now().UTC()
	if n, err := s.store.FailStaleRecords(now, runningBackupWindow); err != nil {
		log.Printf("[ERROR] backup-scheduler: fail stale backups: %v", err)
	} else if n > 0 {
		log.Printf("[backup-scheduler] marked %d backup(s) running for over %s as failed", n, runningBackupWindow)
	}
	due, err := s.store.ListDueConfigs(now)
	if err != nil {
		log.Printf("[ERROR] backup-scheduler: list due configs: %v", err)
		return
	}
	for _, cfg := range due {
		if ctx.Err() != nil {
			return
		}
		s.run(ctx, cfg, now)
	}
}

func (s *BackupScheduler) run(ctx context.Context, cfg *apps.BackupConfig, now time.Time) {
	next, err := apps.NextBackupRun(cfg.CronExpression, now)
	if err != nil {
		// Saved before schedules were validated: stop it instead of failing every minute.
		log.Printf("[backup-scheduler] disabling config %s (%s on node %s): %v", cfg.ID, cfg.ContainerName, cfg.NodeID, err)
		if err := s.store.DisableConfig(cfg.ID); err != nil {
			log.Printf("[ERROR] backup-scheduler: disable config %s: %v", cfg.ID, err)
		}
		return
	}

	// Enabled before the scheduler existed: start counting from now, without running it.
	if cfg.NextRunAt == nil {
		if _, err := s.store.ClaimConfigRun(cfg.ID, nil, next, nil); err != nil {
			log.Printf("[ERROR] backup-scheduler: schedule config %s: %v", cfg.ID, err)
		}
		return
	}

	// Move next_run_at first: if another instance already did, it runs this backup.
	won, err := s.store.ClaimConfigRun(cfg.ID, cfg.NextRunAt, next, &now)
	if err != nil {
		log.Printf("[ERROR] backup-scheduler: claim config %s: %v", cfg.ID, err)
		return
	}
	if !won {
		return
	}

	// The backup runs on behalf of the configuration's owner: revoking their access to the node stops it.
	if s.perms != nil {
		ok, err := s.perms.HasNodePermission(ctx, cfg.UserID, cfg.NodeID, identity.PermBackupsCreate)
		if err != nil {
			log.Printf("[ERROR] backup-scheduler: permission check for config %s: %v", cfg.ID, err)
			return
		}
		if !ok {
			log.Printf("[backup-scheduler] disabling config %s: user %s no longer has %s on node %s",
				cfg.ID, cfg.UserID, identity.PermBackupsCreate, cfg.NodeID)
			if err := s.store.DisableConfig(cfg.ID); err != nil {
				log.Printf("[ERROR] backup-scheduler: disable config %s: %v", cfg.ID, err)
			}
			return
		}
	}

	running, err := s.store.HasRunningRecord(cfg.ID, now.Add(-runningBackupWindow))
	if err != nil {
		log.Printf("[ERROR] backup-scheduler: check running backups of config %s: %v", cfg.ID, err)
		return
	}
	if running {
		log.Printf("[backup-scheduler] skipping %s on node %s: the previous backup is still running", cfg.ContainerName, cfg.NodeID)
		return
	}

	connected := s.nodes == nil || s.nodes.IsNodeConnected(cfg.NodeID)
	rec, err := s.runner.RunScheduled(cfg, s.apiURL(), connected)
	switch {
	case err != nil && !errors.Is(err, context.Canceled):
		log.Printf("[ERROR] backup-scheduler: start backup of %s on node %s: %v", cfg.ContainerName, cfg.NodeID, err)
	case !connected:
		log.Printf("[backup-scheduler] node %s offline, scheduled backup of %s recorded as failed (%s)", cfg.NodeID, cfg.ContainerName, rec.ID)
	default:
		log.Printf("[backup-scheduler] started scheduled backup of %s on node %s (record %s)", cfg.ContainerName, cfg.NodeID, rec.ID)
	}
}
