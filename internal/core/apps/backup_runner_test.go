// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package apps

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/core/jobs"
)

// runnerRepo is an in-memory BackupRepository for the runner. Unused methods panic via the embedded nil
// interface.
type runnerRepo struct {
	BackupRepository
	configs  map[string]*BackupConfig // by node/container
	records  []*BackupRecord
	statuses map[string]string // record ID -> status
	errMsgs  map[string]string
	jobIDs   map[string]string
}

func newRunnerRepo() *runnerRepo {
	return &runnerRepo{
		configs: map[string]*BackupConfig{}, statuses: map[string]string{},
		errMsgs: map[string]string{}, jobIDs: map[string]string{},
	}
}

func (r *runnerRepo) GetConfigByContainer(nodeID, container string) (*BackupConfig, error) {
	if c, ok := r.configs[nodeID+"/"+container]; ok {
		return c, nil
	}
	return nil, ErrBackupNotFound
}
func (r *runnerRepo) GetConfigByID(id string) (*BackupConfig, error) {
	for _, c := range r.configs {
		if c.ID == id {
			return c, nil
		}
	}
	return nil, ErrBackupNotFound
}
func (r *runnerRepo) UpsertConfig(c *BackupConfig) (*BackupConfig, error) {
	c.ID = "cfg-" + c.ContainerName
	r.configs[c.NodeID+"/"+c.ContainerName] = c
	return c, nil
}
func (r *runnerRepo) CreateRecord(rec *BackupRecord) (*BackupRecord, error) {
	rec.ID = "rec-" + rec.TriggerType
	r.records = append(r.records, rec)
	return rec, nil
}
func (r *runnerRepo) UpdateRecordStatus(id, status, _, _, _ string, _ int64, errMsg *string) error {
	r.statuses[id] = status
	if errMsg != nil {
		r.errMsgs[id] = *errMsg
	}
	return nil
}
func (r *runnerRepo) UpdateRecordJobID(id, jobID string) error {
	r.jobIDs[id] = jobID
	return nil
}
func (r *runnerRepo) GetRecordByJobID(jobID string) (*BackupRecord, error) {
	for _, rec := range r.records {
		if rec.JobID != nil && *rec.JobID == jobID {
			cp := *rec
			return &cp, nil
		}
	}
	return nil, ErrBackupNotFound
}
func (r *runnerRepo) UpdateRecordByJobID(jobID, status, _, _, _ string, _ int64, errMsg *string) error {
	for _, rec := range r.records {
		if rec.JobID != nil && *rec.JobID == jobID {
			rec.Status, rec.ErrorMessage = status, errMsg
		}
	}
	return nil
}
func (r *runnerRepo) FailStaleRecords(before time.Time, msg string) ([]*BackupRecord, error) {
	var out []*BackupRecord
	for _, rec := range r.records {
		if rec.Status == "running" && rec.StartedAt.Before(before) {
			rec.Status, rec.ErrorMessage = "failed", &msg
			cp := *rec
			out = append(out, &cp)
		}
	}
	return out, nil
}

// chanNotifier collects failure notifications (they are sent from a goroutine).
type chanNotifier chan *BackupRecord

func (c chanNotifier) BackupFailed(rec *BackupRecord) { c <- rec }

// notified waits briefly for the notifications sent so far.
func (c chanNotifier) notified(t *testing.T, want int) []*BackupRecord {
	t.Helper()
	var got []*BackupRecord
	deadline := time.After(time.Second)
	for len(got) < want {
		select {
		case rec := <-c:
			got = append(got, rec)
		case <-deadline:
			t.Fatalf("got %d notifications, want %d", len(got), want)
		}
	}
	select {
	case rec := <-c:
		t.Fatalf("unexpected extra notification: %+v", rec)
	case <-time.After(50 * time.Millisecond):
	}
	return got
}

// runnerJobs creates jobs, or fails with a database-like error.
type runnerJobs struct {
	fail    bool
	command string
	params  map[string]any
}

func (j *runnerJobs) Create(job *jobs.Job) (*jobs.Job, error) {
	if j.fail {
		return nil, errors.New(`pq: relation "jobs" does not exist`)
	}
	j.command = job.CommandName
	_ = json.Unmarshal([]byte(job.Params), &j.params)
	job.ID = "job-1"
	return job, nil
}
func (j *runnerJobs) FindByID(string) (*jobs.Job, error)       { return nil, jobs.ErrJobNotFound }
func (j *runnerJobs) FindByNodeID(string) ([]*jobs.Job, error) { return nil, nil }
func (j *runnerJobs) FindPendingByNodeID(string) ([]*jobs.Job, error) {
	return nil, nil
}
func (j *runnerJobs) MarkDispatched(string, time.Time) error                    { return nil }
func (j *runnerJobs) UpdateStatus(string, jobs.JobStatus, string, string) error { return nil }

type offlineDispatcher struct{ calls int }

func (d *offlineDispatcher) DispatchJobWithParams(string, string, string, jobs.CommandType, string) error {
	d.calls++
	return errors.New("node not connected")
}

func TestBackupJob(t *testing.T) {
	replica := "node-r"
	vols, _ := json.Marshal([]string{"db_data"})
	rec := &BackupRecord{ID: "rec-1", NodeID: "node-1", ContainerName: "db", StorageDestination: "local_and_replica"}

	tests := []struct {
		method      string
		cfg         *BackupConfig
		wantCommand string
		wantExtra   map[string]any
	}{
		{"volume", &BackupConfig{RetentionCount: 5, Volumes: vols, PauseContainer: true, ReplicaNodeID: &replica},
			"docker.volume.backup", map[string]any{"volumes": []string{"db_data"}, "pause_container": true, "replica_node_id": "node-r"}},
		{"pg_dump", &BackupConfig{RetentionCount: 5}, "docker.pg.backup", map[string]any{"pg_user": "postgres"}},
		{"image", &BackupConfig{RetentionCount: 5}, "docker.image.backup", map[string]any{}},
	}
	for _, tt := range tests {
		t.Run(tt.method, func(t *testing.T) {
			r := *rec
			r.BackupMethod = tt.method
			command, params := backupJob(tt.cfg, &r, "http://api:8080")
			if command != tt.wantCommand {
				t.Errorf("command = %q, want %q", command, tt.wantCommand)
			}
			want := map[string]any{
				"node_id": "node-1", "container_name": "db", "backup_record_id": "rec-1",
				"storage_destination": "local_and_replica", "retention_count": 5, "api_url": "http://api:8080",
			}
			for k, v := range tt.wantExtra {
				want[k] = v
			}
			if !reflect.DeepEqual(params, want) {
				t.Errorf("params = %v\nwant     %v", params, want)
			}
		})
	}
}

func TestRestoreJob_DownloadURLOnlyWithRemoteCopy(t *testing.T) {
	cfg := &BackupConfig{PgUser: "admin"}
	local := "/var/lib/autohost/backups/db/a.tar.gz"
	parent := "/srv/backups/node-1/db/a.tar.gz"

	command, params := restoreJob(cfg, &BackupRecord{ID: "rec-1", NodeID: "node-1", ContainerName: "db", BackupMethod: "pg_dump", LocalPath: &local}, "http://api")
	if command != "docker.pg.restore" || params["pg_user"] != "admin" || params["local_path"] != local {
		t.Errorf("pg restore = %q %v", command, params)
	}
	if _, ok := params["parent_download_url"]; ok {
		t.Errorf("parent_download_url set without a parent or replica copy")
	}

	_, params = restoreJob(cfg, &BackupRecord{ID: "rec-1", NodeID: "node-1", ContainerName: "db", ParentPath: &parent}, "http://api")
	if got := params["parent_download_url"]; got != "http://api/v1/backups/node-download/node-1/rec-1" {
		t.Errorf("parent_download_url = %v", got)
	}
}

func TestRunManual_CreatesDefaultConfigAndKeepsJobPendingWhenOffline(t *testing.T) {
	repo := newRunnerRepo()
	jr := &runnerJobs{}
	disp := &offlineDispatcher{}
	runner := NewBackupRunner(NewBackupService(repo), jobs.NewJobService(jr), disp)

	rec, err := runner.RunManual("user-1", "node-1", "db", "http://api")
	if err != nil {
		t.Fatalf("RunManual: %v", err)
	}
	cfg := repo.configs["node-1/db"]
	if cfg == nil || cfg.StorageDestination != "local_and_parent" {
		t.Fatalf("default config not created: %+v", cfg)
	}
	// A one-off backup must not start daily scheduled ones.
	if cfg.Enabled || cfg.NextRunAt != nil {
		t.Errorf("default config is scheduled: enabled=%v next_run_at=%v", cfg.Enabled, cfg.NextRunAt)
	}
	if rec.Status != "running" || rec.TriggerType != "manual" || rec.JobID == nil || *rec.JobID != "job-1" {
		t.Errorf("record = %+v", rec)
	}
	if repo.jobIDs[rec.ID] != "job-1" || jr.command != "docker.volume.backup" {
		t.Errorf("job not linked: jobIDs=%v command=%q", repo.jobIDs, jr.command)
	}
	if disp.calls != 1 {
		t.Errorf("dispatcher calls = %d, want 1", disp.calls)
	}
	if _, failed := repo.statuses[rec.ID]; failed {
		t.Errorf("an offline node must leave the job pending, not fail the record")
	}
}

// Records are shown to users: a failed dispatch must not store the internal error.
func TestRunManual_JobCreationFailureMarksRecordFailed(t *testing.T) {
	repo := newRunnerRepo()
	runner := NewBackupRunner(NewBackupService(repo), jobs.NewJobService(&runnerJobs{fail: true}), nil)

	if _, err := runner.RunManual("user-1", "node-1", "db", "http://api"); err == nil {
		t.Fatal("expected an error")
	}
	if repo.statuses["rec-manual"] != "failed" {
		t.Errorf("record status = %q, want failed", repo.statuses["rec-manual"])
	}
	if msg := repo.errMsgs["rec-manual"]; strings.Contains(msg, "pq:") || msg == "" {
		t.Errorf("record error message = %q", msg)
	}
}

func TestRestore_MissingConfig(t *testing.T) {
	runner := NewBackupRunner(NewBackupService(newRunnerRepo()), jobs.NewJobService(&runnerJobs{}), nil)
	_, _, err := runner.Restore("user-1", &BackupRecord{ID: "rec-1", BackupConfigID: "gone"}, "http://api")
	if !errors.Is(err, ErrBackupConfigMissing) {
		t.Fatalf("err = %v, want ErrBackupConfigMissing", err)
	}
}

func TestRunScheduled(t *testing.T) {
	cfg := &BackupConfig{ID: "cfg-db", UserID: "owner", NodeID: "node-1", ContainerName: "db", StorageDestination: "local", RetentionCount: 3}

	t.Run("connected node gets a job", func(t *testing.T) {
		repo := newRunnerRepo()
		jr := &runnerJobs{}
		runner := NewBackupRunner(NewBackupService(repo), jobs.NewJobService(jr), &offlineDispatcher{})
		rec, err := runner.RunScheduled(cfg, "http://api", true)
		if err != nil {
			t.Fatal(err)
		}
		if rec.TriggerType != TriggerScheduled || rec.UserID != "owner" || rec.JobID == nil || jr.command != "docker.volume.backup" {
			t.Errorf("record = %+v, command %q", rec, jr.command)
		}
		if jr.params["retention_count"] != float64(3) {
			t.Errorf("retention not sent: %v", jr.params)
		}
	})

	t.Run("offline node is recorded as failed without a job", func(t *testing.T) {
		repo := newRunnerRepo()
		jr := &runnerJobs{}
		disp := &offlineDispatcher{}
		runner := NewBackupRunner(NewBackupService(repo), jobs.NewJobService(jr), disp)
		rec, err := runner.RunScheduled(cfg, "http://api", false)
		if err != nil {
			t.Fatal(err)
		}
		if repo.statuses[rec.ID] != "failed" || repo.errMsgs[rec.ID] != errNodeOffline || rec.Status != "failed" {
			t.Errorf("status %q msg %q rec %+v", repo.statuses[rec.ID], repo.errMsgs[rec.ID], rec)
		}
		if jr.command != "" || disp.calls != 0 {
			t.Errorf("a job was created for an offline node")
		}
	})
}

func TestScheduledBackupFailuresAreNotifiedOnce(t *testing.T) {
	cfg := &BackupConfig{ID: "cfg-db", UserID: "owner", NodeID: "node-1", ContainerName: "db"}
	ptr := func(s string) *string { return &s }

	t.Run("offline node", func(t *testing.T) {
		svc := NewBackupService(newRunnerRepo())
		n := make(chanNotifier, 4)
		svc.SetFailureNotifier(n)
		runner := NewBackupRunner(svc, jobs.NewJobService(&runnerJobs{}), nil)
		if _, err := runner.RunScheduled(cfg, "http://api", false); err != nil {
			t.Fatal(err)
		}
		if got := n.notified(t, 1); *got[0].ErrorMessage != errNodeOffline || got[0].TriggerType != TriggerScheduled {
			t.Errorf("notified %+v", got[0])
		}
	})

	t.Run("job could not be dispatched", func(t *testing.T) {
		svc := NewBackupService(newRunnerRepo())
		n := make(chanNotifier, 4)
		svc.SetFailureNotifier(n)
		runner := NewBackupRunner(svc, jobs.NewJobService(&runnerJobs{fail: true}), nil)
		if _, err := runner.RunScheduled(cfg, "http://api", true); err == nil {
			t.Fatal("expected an error")
		}
		if got := n.notified(t, 1); *got[0].ErrorMessage != errDispatchFailed {
			t.Errorf("notified %+v", got[0])
		}
	})

	t.Run("agent reports a failure, then reports again", func(t *testing.T) {
		repo := newRunnerRepo()
		svc := NewBackupService(repo)
		n := make(chanNotifier, 4)
		svc.SetFailureNotifier(n)
		runner := NewBackupRunner(svc, jobs.NewJobService(&runnerJobs{}), nil)
		rec, err := runner.RunScheduled(cfg, "http://api", true)
		if err != nil {
			t.Fatal(err)
		}
		repo.records[0].JobID = rec.JobID
		_ = svc.UpdateRecordByJobID(*rec.JobID, "failed", "", "", "", 0, ptr("pg_dump failed"))
		_ = svc.UpdateRecordByJobID(*rec.JobID, "failed", "", "", "", 0, ptr("pg_dump failed"))
		if got := n.notified(t, 1); *got[0].ErrorMessage != "pg_dump failed" || got[0].Status != "failed" {
			t.Errorf("notified %+v", got[0])
		}
	})

	t.Run("manual backups and successes are not notified", func(t *testing.T) {
		repo := newRunnerRepo()
		svc := NewBackupService(repo)
		n := make(chanNotifier, 4)
		svc.SetFailureNotifier(n)
		runner := NewBackupRunner(svc, jobs.NewJobService(&runnerJobs{}), nil)
		manual, _ := runner.RunManual("owner", "node-1", "db", "http://api")
		repo.records[0].JobID = manual.JobID
		_ = svc.UpdateRecordByJobID(*manual.JobID, "failed", "", "", "", 0, ptr("boom"))
		sched, _ := runner.RunScheduled(cfg, "http://api", true)
		repo.records[1].JobID = sched.JobID
		repo.records[1].ID = "rec-scheduled-ok"
		_ = svc.UpdateRecordByJobID(*sched.JobID, "completed", "", "/x", "", 10, nil)
		n.notified(t, 0)
	})

	t.Run("stale running records", func(t *testing.T) {
		repo := newRunnerRepo()
		old := time.Now().Add(-7 * time.Hour)
		repo.records = []*BackupRecord{
			{ID: "a", TriggerType: TriggerScheduled, Status: "running", StartedAt: old},
			{ID: "b", TriggerType: TriggerManual, Status: "running", StartedAt: old},
			{ID: "c", TriggerType: TriggerScheduled, Status: "running", StartedAt: time.Now()},
		}
		svc := NewBackupService(repo)
		n := make(chanNotifier, 4)
		svc.SetFailureNotifier(n)
		count, err := svc.FailStaleRecords(time.Now(), 6*time.Hour)
		if err != nil || count != 2 {
			t.Fatalf("failed %d, %v", count, err)
		}
		if got := n.notified(t, 1); got[0].ID != "a" || *got[0].ErrorMessage != errStaleBackup {
			t.Errorf("notified %+v", got[0])
		}
		if repo.records[2].Status != "running" {
			t.Error("a recent running backup was failed")
		}
	})
}
