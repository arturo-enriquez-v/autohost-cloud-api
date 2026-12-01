// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package apps

import (
	"errors"
	"testing"
	"time"
)

func TestParseBackupSchedule(t *testing.T) {
	// What the panel generates: daily, weekly and monthly at a UTC time.
	for _, ok := range []string{"0 3 * * *", "30 14 * * 1", "15 2 1 * *", "@daily", "0 */6 * * *"} {
		if _, err := ParseBackupSchedule(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "nope", "* * * * *", "*/5 * * * *", "0,30 * * * *", "@every 1h", "CRON_TZ=Europe/Madrid 0 3 * * *", "0 3 * *", "61 3 * * *"} {
		if _, err := ParseBackupSchedule(bad); !errors.Is(err, ErrInvalidBackupSchedule) {
			t.Errorf("%q: err = %v, want ErrInvalidBackupSchedule", bad, err)
		}
	}
}

func TestNextBackupRunIsUTC(t *testing.T) {
	from := time.Date(2026, 12, 1, 2, 59, 0, 0, time.FixedZone("UTC-7", -7*3600)) // 09:59 UTC
	next, err := NextBackupRun("0 3 * * *", from)
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 12, 2, 3, 0, 0, 0, time.UTC); !next.Equal(want) {
		t.Errorf("next = %v, want %v", next, want)
	}
}

func TestUpsertConfigSchedulesOnlyEnabled(t *testing.T) {
	svc := NewBackupService(newRunnerRepo())
	cfg, err := svc.UpsertConfig(&BackupConfig{NodeID: "n", ContainerName: "db", CronExpression: "0 3 * * *", Enabled: true})
	if err != nil || cfg.NextRunAt == nil || cfg.NextRunAt.Hour() != 3 || !cfg.NextRunAt.After(time.Now()) {
		t.Fatalf("enabled: %+v, %v", cfg, err)
	}
	cfg, err = svc.UpsertConfig(&BackupConfig{NodeID: "n", ContainerName: "db", Enabled: false})
	if err != nil || cfg.NextRunAt != nil || cfg.CronExpression != DefaultBackupCron {
		t.Fatalf("disabled: %+v, %v", cfg, err)
	}
	if _, err := svc.UpsertConfig(&BackupConfig{NodeID: "n", ContainerName: "db", CronExpression: "* * * * *", Enabled: true}); !errors.Is(err, ErrInvalidBackupSchedule) {
		t.Fatalf("every minute: err = %v", err)
	}
}
