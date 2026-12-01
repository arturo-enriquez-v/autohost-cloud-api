// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package apps

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

// DefaultBackupCron is the schedule of a configuration created without one: every day at 03:00 UTC.
const DefaultBackupCron = "0 3 * * *"

// MinBackupInterval is the shortest time allowed between two scheduled backups of a container: each one
// pauses or dumps it and keeps a copy, so more often would mostly churn the retention.
const MinBackupInterval = time.Hour

// ErrInvalidBackupSchedule is returned for a cron expression that cannot be parsed or runs too often.
var ErrInvalidBackupSchedule = errors.New("invalid backup schedule")

// ParseBackupSchedule parses a standard 5-field cron expression ("minute hour day-of-month month
// day-of-week"), evaluated in UTC. Descriptors like @daily are accepted; @every is not.
func ParseBackupSchedule(expr string) (cron.Schedule, error) {
	expr = strings.TrimSpace(expr)
	if strings.HasPrefix(expr, "@every") {
		return nil, fmt.Errorf("%w: use a cron expression such as %q", ErrInvalidBackupSchedule, DefaultBackupCron)
	}
	if strings.HasPrefix(expr, "TZ=") || strings.HasPrefix(expr, "CRON_TZ=") {
		return nil, fmt.Errorf("%w: schedules are in UTC, remove the time zone", ErrInvalidBackupSchedule)
	}
	sched, err := cron.ParseStandard(expr)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidBackupSchedule, err)
	}
	// Reject schedules that fire more than once an hour (e.g. "*/5 * * * *"): look at the next runs.
	t := sched.Next(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	for i := 0; i < 48; i++ {
		n := sched.Next(t)
		if n.IsZero() {
			break
		}
		if n.Sub(t) < MinBackupInterval {
			return nil, fmt.Errorf("%w: backups cannot run more than once an hour", ErrInvalidBackupSchedule)
		}
		t = n
	}
	return sched, nil
}

// NextBackupRun returns the first time after from (in UTC) at which expr fires.
func NextBackupRun(expr string, from time.Time) (time.Time, error) {
	sched, err := ParseBackupSchedule(expr)
	if err != nil {
		return time.Time{}, err
	}
	next := sched.Next(from.UTC())
	if next.IsZero() {
		return time.Time{}, fmt.Errorf("%w: it never fires", ErrInvalidBackupSchedule)
	}
	return next, nil
}
