// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package scheduler

import (
	"context"
	"log"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/core/apps"
	"github.com/arturo/autohost-cloud-api/internal/core/dbreplication"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
)

// CleanupScheduler periodically deletes expired data:
// - log diagnostics: pending / rejected after 48 hours, approved after 30 days
// - service health events: after apps.HealthEventRetention
//
// It also fails, every few minutes, the app migrations and database replication groups that stopped
// responding, and asks for the status of every database replica.
type CleanupScheduler struct {
	diagnosticSvc *node.LogDiagnosticService
	monitorSvc    *apps.ServiceMonitorService
	migrations    StaleMigrationSweeper
	replication   ReplicationPoller
}

// ReplicationPoller follows database replication groups (dbreplication.Service).
type ReplicationPoller interface {
	PollStatus()
	FailStale() (int, error)
}

// replicationPollInterval is how often database replicas are checked.
const replicationPollInterval = 2 * time.Minute

// StaleMigrationSweeper fails app migrations without news for too long (apps.MigrationRunner).
type StaleMigrationSweeper interface {
	FailStale() (int, error)
}

// staleMigrationCheckInterval is how often stale app migrations are looked for.
const staleMigrationCheckInterval = 10 * time.Minute

func NewCleanupScheduler(diagnosticSvc *node.LogDiagnosticService, monitorSvc *apps.ServiceMonitorService, migrations *apps.MigrationRunner, replication *dbreplication.Service) *CleanupScheduler {
	return &CleanupScheduler{diagnosticSvc: diagnosticSvc, monitorSvc: monitorSvc, migrations: migrations, replication: replication}
}

func (s *CleanupScheduler) Start(ctx context.Context) {
	// Run cleanup once on startup
	s.runCleanup(ctx)

	ticker := time.NewTicker(6 * time.Hour)
	defer ticker.Stop()
	migrationTicker := time.NewTicker(staleMigrationCheckInterval)
	defer migrationTicker.Stop()
	replicationTicker := time.NewTicker(replicationPollInterval)
	defer replicationTicker.Stop()

	log.Println("[cleanup-scheduler] started, checking every 6 hours for expired data")

	for {
		select {
		case <-ctx.Done():
			log.Println("[cleanup-scheduler] shutting down")
			return
		case <-ticker.C:
			s.runCleanup(ctx)
		case <-migrationTicker.C:
			s.failStaleMigrations()
		case <-replicationTicker.C:
			s.followReplication()
		}
	}
}

func (s *CleanupScheduler) runCleanup(ctx context.Context) {
	if s.diagnosticSvc != nil {
		deleted, err := s.diagnosticSvc.CleanupExpired(ctx)
		if err != nil {
			log.Printf("[cleanup-scheduler] error cleaning up expired diagnostics: %v", err)
		} else if deleted > 0 {
			log.Printf("[cleanup-scheduler] purged %d expired log diagnostic record(s)", deleted)
		}
	}
	if s.monitorSvc != nil {
		deleted, err := s.monitorSvc.PurgeOldEvents(ctx)
		if err != nil {
			log.Printf("[cleanup-scheduler] error purging old health events: %v", err)
		} else if deleted > 0 {
			log.Printf("[cleanup-scheduler] purged %d old service health event(s)", deleted)
		}
	}
}

func (s *CleanupScheduler) failStaleMigrations() {
	if s.migrations == nil {
		return
	}
	if n, err := s.migrations.FailStale(); err != nil {
		log.Printf("[ERROR] cleanup-scheduler: fail stale app migrations: %v", err)
	} else if n > 0 {
		log.Printf("[cleanup-scheduler] marked %d app migration(s) without news for %s as failed", n, apps.MigrationStaleAfter)
	}
}

func (s *CleanupScheduler) followReplication() {
	if s.replication == nil {
		return
	}
	if n, err := s.replication.FailStale(); err != nil {
		log.Printf("[ERROR] cleanup-scheduler: fail stale database replication groups: %v", err)
	} else if n > 0 {
		log.Printf("[cleanup-scheduler] marked %d database replication group(s) without news as failed", n)
	}
	s.replication.PollStatus()
}
