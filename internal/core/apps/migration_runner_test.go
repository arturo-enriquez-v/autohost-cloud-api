// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/core/jobs"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
)

// --- fakes ---

type memMigrationRepo struct {
	items map[string]*AppMigration
	n     int
}

func (r *memMigrationRepo) Create(m *AppMigration) (*AppMigration, error) {
	for _, o := range r.items {
		if slices.Contains(activeMigrationStatuses, o.Status) && o.AppName == m.AppName &&
			(o.SourceNodeID == m.SourceNodeID || o.TargetNodeID == m.TargetNodeID) {
			return nil, ErrMigrationInProgress
		}
	}
	r.n++
	cp := *m
	cp.ID = fmt.Sprintf("mig-%d", r.n)
	cp.Warnings = []string{}
	r.items[cp.ID] = &cp
	out := cp
	return &out, nil
}

func (r *memMigrationRepo) GetByID(id string) (*AppMigration, error) {
	m, ok := r.items[id]
	if !ok {
		return nil, ErrMigrationNotFound
	}
	cp := *m
	cp.Warnings = slices.Clone(m.Warnings)
	return &cp, nil
}

func (r *memMigrationRepo) FindByJobID(jobID string) (*AppMigration, error) {
	for _, m := range r.items {
		if (m.ExportJobID != nil && *m.ExportJobID == jobID) || (m.ImportJobID != nil && *m.ImportJobID == jobID) {
			return r.GetByID(m.ID)
		}
	}
	return nil, ErrMigrationNotFound
}

func (r *memMigrationRepo) ListByNode(string, int) ([]*AppMigration, error) { return nil, nil }

func (r *memMigrationRepo) Transition(id string, from []MigrationStatus, u MigrationUpdate) (bool, error) {
	m, ok := r.items[id]
	if !ok || !slices.Contains(from, m.Status) {
		return false, nil
	}
	m.Status = u.Status
	set := func(dst **string, v *string) {
		if v != nil {
			s := *v
			*dst = &s
		}
	}
	set(&m.ExportJobID, u.ExportJobID)
	set(&m.ImportJobID, u.ImportJobID)
	set(&m.ArchiveRelPath, u.ArchiveRelPath)
	set(&m.ArchiveSHA256, u.ArchiveSHA256)
	set(&m.Error, u.Error)
	if u.ArchiveSize != nil {
		v := *u.ArchiveSize
		m.ArchiveSize = &v
	}
	m.Warnings = append(m.Warnings, u.Warnings...)
	return true, nil
}

func (r *memMigrationRepo) ListStale(time.Time) ([]*AppMigration, error) {
	var out []*AppMigration
	for _, m := range r.items {
		if slices.Contains(activeMigrationStatuses, m.Status) {
			cp, _ := r.GetByID(m.ID)
			out = append(out, cp)
		}
	}
	return out, nil
}

type sentJob struct {
	node, command string
	params        map[string]any
}

// migrationEnv holds the runner and its fakes.
type migrationEnv struct {
	runner    *MigrationRunner
	repo      *memMigrationRepo
	jobs      map[string]*jobs.Job
	sent      []sentJob
	offline   map[string]bool
	transfers []string
	deleted   []string
	transfer  error
	market    *memMarketplaceRepo
	// jobRecordedBeforeSend is false if a job was sent before the migration knew its ID.
	jobRecordedBeforeSend bool
}

func (e *migrationEnv) DispatchWithParams(nodeID, cmd string, _ jobs.CommandType, params string) (*jobs.Job, error) {
	j := &jobs.Job{ID: fmt.Sprintf("job-%d", len(e.jobs)+1), NodeID: nodeID, CommandName: cmd, Params: params}
	e.jobs[j.ID] = j
	return j, nil
}

func (e *migrationEnv) DispatchJobWithParams(nodeID, jobID, cmd string, _ jobs.CommandType, params string) error {
	var p map[string]any
	_ = json.Unmarshal([]byte(params), &p)
	e.sent = append(e.sent, sentJob{node: nodeID, command: cmd, params: p})
	if cmd == cmdAppExport || cmd == cmdAppImport {
		if _, err := e.repo.FindByJobID(jobID); err != nil {
			e.jobRecordedBeforeSend = false
		}
	}
	return nil
}

func (e *migrationEnv) IsNodeConnected(nodeID string) bool { return !e.offline[nodeID] }

func (e *migrationEnv) MasterBaseURL() string { return "http://api" }

func (e *migrationEnv) TransferSharedFile(_ context.Context, _ string, src *node.Node, srcRel string, dst *node.Node, dstRel string) (int64, error) {
	e.transfers = append(e.transfers, src.ID+":"+srcRel+"->"+dst.ID+":"+dstRel)
	return 10, e.transfer
}

func (e *migrationEnv) DeleteNodeSharedFileIfExists(_ context.Context, n *node.Node, rel string) error {
	e.deleted = append(e.deleted, n.ID+":"+rel)
	return nil
}

func (e *migrationEnv) GetByID(id string) (*node.Node, error) { return &node.Node{ID: id}, nil }

type memMarketplaceRepo struct {
	apps []*MarketplaceApp
}

func (r *memMarketplaceRepo) Create(a *MarketplaceApp) (*MarketplaceApp, error) {
	for _, o := range r.apps {
		if o.NodeID == a.NodeID && o.AppName == a.AppName {
			o.Status = StatusInstalling // like the ON CONFLICT of the real repository
			cp := *o
			return &cp, nil
		}
	}
	cp := *a
	cp.ID = fmt.Sprintf("app-%d", len(r.apps)+1)
	r.apps = append(r.apps, &cp)
	out := cp
	return &out, nil
}

func (r *memMarketplaceRepo) FindByNodeID(nodeID string) ([]*MarketplaceApp, error) {
	var out []*MarketplaceApp
	for _, a := range r.apps {
		if a.NodeID == nodeID {
			cp := *a
			out = append(out, &cp)
		}
	}
	return out, nil
}

func (r *memMarketplaceRepo) FindByJobID(string) (*MarketplaceApp, error) {
	return nil, errors.New("not found")
}

func (r *memMarketplaceRepo) UpdateStatus(id string, s AppStatus) error {
	for _, a := range r.apps {
		if a.ID == id {
			a.Status = s
		}
	}
	return nil
}

func (r *memMarketplaceRepo) UpdateJobID(string, string) error { return nil }

func (r *memMarketplaceRepo) DeleteByNodeAndName(string, string) error { return nil }

func (r *memMarketplaceRepo) status(nodeID, name string) AppStatus {
	for _, a := range r.apps {
		if a.NodeID == nodeID && a.AppName == name {
			return a.Status
		}
	}
	return ""
}

func newMigrationEnv() *migrationEnv {
	e := &migrationEnv{
		repo:                  &memMigrationRepo{items: map[string]*AppMigration{}},
		jobs:                  map[string]*jobs.Job{},
		offline:               map[string]bool{},
		market:                &memMarketplaceRepo{apps: []*MarketplaceApp{{ID: "app-src", NodeID: "src", AppName: "joplin", Status: StatusRunning}}},
		jobRecordedBeforeSend: true,
	}
	e.runner = NewMigrationRunner(e.repo, e, e, e, e, e.market)
	e.runner.async = func(f func()) { f() }
	return e
}

func (e *migrationEnv) lastSent(t *testing.T, command string) sentJob {
	t.Helper()
	for i := len(e.sent) - 1; i >= 0; i-- {
		if e.sent[i].command == command {
			return e.sent[i]
		}
	}
	t.Fatalf("no %s job sent (sent: %v)", command, e.sent)
	return sentJob{}
}

func (e *migrationEnv) countSent(command string) int {
	n := 0
	for _, s := range e.sent {
		if s.command == command {
			n++
		}
	}
	return n
}

func (e *migrationEnv) job(t *testing.T, id *string) *jobs.Job {
	t.Helper()
	if id == nil {
		t.Fatal("migration has no job")
	}
	return e.jobs[*id]
}

func (e *migrationEnv) get(t *testing.T, id string) *AppMigration {
	t.Helper()
	m, err := e.repo.GetByID(id)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func exportOK(m *AppMigration, warnings ...string) string {
	b, _ := json.Marshal(map[string]any{
		"rel_path": MigrationArchiveRelPath(m.ID), "size_bytes": 1234,
		"sha256": strings.Repeat("Ab", 32), "warnings": warnings,
	})
	return string(b)
}

// startAndExport starts a migration and reports a successful export.
func (e *migrationEnv) startAndExport(t *testing.T, mode MigrationMode) *AppMigration {
	t.Helper()
	m, err := e.runner.Start("alice", "src", "dst", "joplin", mode, false)
	if err != nil {
		t.Fatal(err)
	}
	e.runner.HandleJobResult(e.job(t, m.ExportJobID), true, exportOK(m, "service \"db\": anonymous volume at /data is not migrated"))
	return e.get(t, m.ID)
}

// --- tests ---

func TestMigrationStart_Validation(t *testing.T) {
	cases := []struct {
		name   string
		source string
		target string
		app    string
		mode   MigrationMode
		setup  func(e *migrationEnv)
		want   error
	}{
		{"invalid mode", "src", "dst", "joplin", "teleport", nil, ErrInvalidMigrationMode},
		{"same node", "src", "src", "joplin", MigrationModeClone, nil, ErrMigrationSameNode},
		{"app not on source", "src", "dst", "nextcloud", MigrationModeClone, nil, ErrMigrationAppNotFound},
		{"app still installing on source", "src", "dst", "joplin", MigrationModeClone, func(e *migrationEnv) {
			e.market.apps[0].Status = StatusInstalling
		}, ErrMigrationAppNotFound},
		{"app already on target", "src", "dst", "joplin", MigrationModeClone, func(e *migrationEnv) {
			e.market.apps = append(e.market.apps, &MarketplaceApp{ID: "x", NodeID: "dst", AppName: "joplin", Status: StatusRunning})
		}, ErrMigrationAppOnTarget},
		{"target offline", "src", "dst", "joplin", MigrationModeClone, func(e *migrationEnv) { e.offline["dst"] = true }, ErrMigrationNodeOffline},
		{"already migrating", "src", "dst", "joplin", MigrationModeClone, func(e *migrationEnv) {
			_, _ = e.runner.Start("alice", "src", "other", "joplin", MigrationModeClone, false)
		}, ErrMigrationInProgress},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newMigrationEnv()
			if tc.setup != nil {
				tc.setup(e)
			}
			sentBefore := e.countSent(cmdAppExport)
			if _, err := e.runner.Start("alice", tc.source, tc.target, tc.app, tc.mode, false); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if e.countSent(cmdAppExport) != sentBefore {
				t.Fatal("a refused migration sent an export job")
			}
		})
	}

	// A failed installation on the target does not block the migration.
	e := newMigrationEnv()
	e.market.apps = append(e.market.apps, &MarketplaceApp{ID: "x", NodeID: "dst", AppName: "joplin", Status: StatusFailed})
	if _, err := e.runner.Start("alice", "src", "dst", "joplin", MigrationModeClone, false); err != nil {
		t.Fatalf("a failed installation on the target should not block: %v", err)
	}
}

func TestMigrationStart_DispatchesExport(t *testing.T) {
	for _, mode := range []MigrationMode{MigrationModeClone, MigrationModeMove} {
		e := newMigrationEnv()
		m, err := e.runner.Start("alice", "src", "dst", "joplin", mode, false)
		if err != nil {
			t.Fatal(err)
		}
		job := e.lastSent(t, cmdAppExport)
		if job.node != "src" || job.params["app_name"] != "joplin" || job.params["migration_id"] != m.ID ||
			job.params["restart_after"] != (mode == MigrationModeClone) {
			t.Fatalf("%s: unexpected export job %+v", mode, job)
		}
		if m.Status != MigrationExporting || !e.jobRecordedBeforeSend {
			t.Fatalf("%s: status %s, job recorded before send %v", mode, m.Status, e.jobRecordedBeforeSend)
		}
	}
}

func TestMigration_HappyPath(t *testing.T) {
	e := newMigrationEnv()
	var announced []MigrationStatus
	e.runner.SetPublisher(func(m *AppMigration) { announced = append(announced, m.Status) })

	m := e.startAndExport(t, MigrationModeMove)
	if m.Status != MigrationImporting {
		t.Fatalf("after export: status %s", m.Status)
	}
	rel := MigrationArchiveRelPath(m.ID)
	if len(e.transfers) != 1 || e.transfers[0] != "src:"+rel+"->dst:"+rel {
		t.Fatalf("transfers %v", e.transfers)
	}
	imp := e.lastSent(t, cmdAppImport)
	if imp.node != "dst" || imp.params["sha256"] != strings.Repeat("ab", 32) || imp.params["migration_id"] != m.ID {
		t.Fatalf("unexpected import job %+v", imp)
	}
	if _, ok := imp.params["replace_leftover_data"]; ok {
		t.Fatal("the target's data must only be replaced when asked")
	}
	if !e.jobRecordedBeforeSend {
		t.Fatal("import job sent before the migration knew its ID")
	}

	e.runner.HandleJobResult(e.job(t, m.ImportJobID), true, `{"status":"completed","warnings":["the source node is arm64 and this node is amd64"]}`)
	m = e.get(t, m.ID)
	if m.Status != MigrationCompleted || len(m.Warnings) != 2 || m.Error != nil {
		t.Fatalf("after import: %+v", m)
	}
	if st := e.market.status("dst", "joplin"); st != StatusRunning {
		t.Fatalf("target app status %q, want running", st)
	}
	if e.countSent(cmdAppStart) != 0 {
		t.Fatal("a successful move must leave the source stopped")
	}
	if !slices.Contains(e.deleted, "src:"+rel) {
		t.Fatalf("the source archive should be removed: %v", e.deleted)
	}
	want := []MigrationStatus{MigrationExporting, MigrationTransferring, MigrationImporting, MigrationCompleted}
	if !slices.Equal(announced, want) {
		t.Fatalf("announced %v, want %v", announced, want)
	}
}

func TestMigration_RegistersOverFailedInstallation(t *testing.T) {
	e := newMigrationEnv()
	e.market.apps = append(e.market.apps, &MarketplaceApp{ID: "old", NodeID: "dst", AppName: "joplin", Status: StatusFailed})
	m := e.startAndExport(t, MigrationModeClone)
	e.runner.HandleJobResult(e.job(t, m.ImportJobID), true, `{}`)
	if st := e.market.status("dst", "joplin"); st != StatusRunning {
		t.Fatalf("target app status %q, want running", st)
	}
}

func TestMigration_Failures(t *testing.T) {
	cases := []struct {
		name string
		mode MigrationMode
		// run drives the migration to its failure.
		run func(t *testing.T, e *migrationEnv) *AppMigration
		// wantStart: the app is started again on the source.
		wantStart bool
		wantError string
	}{
		{"export fails (move)", MigrationModeMove, func(t *testing.T, e *migrationEnv) *AppMigration {
			m, _ := e.runner.Start("alice", "src", "dst", "joplin", MigrationModeMove, false)
			e.runner.HandleJobResult(e.job(t, m.ExportJobID), false, "")
			return m
		}, false, errMigrationExport}, // app.export starts it again itself
		{"export result for another archive (move)", MigrationModeMove, func(t *testing.T, e *migrationEnv) *AppMigration {
			m, _ := e.runner.Start("alice", "src", "dst", "joplin", MigrationModeMove, false)
			out := strings.Replace(exportOK(m), m.ID, "../../etc/passwd", 1)
			e.runner.HandleJobResult(e.job(t, m.ExportJobID), true, out)
			return m
		}, true, errMigrationExportResult},
		{"transfer fails (move)", MigrationModeMove, func(t *testing.T, e *migrationEnv) *AppMigration {
			e.transfer = errors.New("connection reset")
			return e.startAndExport(t, MigrationModeMove)
		}, true, errMigrationTransfer},
		{"transfer fails (clone)", MigrationModeClone, func(t *testing.T, e *migrationEnv) *AppMigration {
			e.transfer = errors.New("connection reset")
			return e.startAndExport(t, MigrationModeClone)
		}, false, errMigrationTransfer},
		{"import fails (move)", MigrationModeMove, func(t *testing.T, e *migrationEnv) *AppMigration {
			m := e.startAndExport(t, MigrationModeMove)
			e.runner.HandleJobResult(e.job(t, m.ImportJobID), false, "")
			return m
		}, true, errMigrationImport},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newMigrationEnv()
			m := e.get(t, tc.run(t, e).ID)
			if m.Status != MigrationFailed || m.Error == nil || *m.Error != tc.wantError {
				t.Fatalf("status %s error %v, want failed with %q", m.Status, m.Error, tc.wantError)
			}
			if started := e.countSent(cmdAppStart) == 1; started != tc.wantStart {
				t.Fatalf("app started again on the source: %v, want %v", started, tc.wantStart)
			}
			if tc.wantStart && e.lastSent(t, cmdAppStart).node != "src" {
				t.Fatal("app.start sent to the wrong node")
			}
			if e.market.status("dst", "joplin") != "" {
				t.Fatal("a failed migration registered the app on the target")
			}
		})
	}
}

func TestMigration_IgnoresDuplicateAndForeignResults(t *testing.T) {
	e := newMigrationEnv()
	m, _ := e.runner.Start("alice", "src", "dst", "joplin", MigrationModeClone, false)
	export := e.job(t, m.ExportJobID)

	// A result for the export job reported by another node is not the export's.
	forged := *export
	forged.NodeID = "dst"
	e.runner.HandleJobResult(&forged, true, exportOK(m))
	if e.get(t, m.ID).Status != MigrationExporting {
		t.Fatal("a result from another node advanced the migration")
	}

	e.runner.HandleJobResult(export, true, exportOK(m))
	e.runner.HandleJobResult(export, true, exportOK(m))
	if n := e.countSent(cmdAppImport); n != 1 || len(e.transfers) != 1 {
		t.Fatalf("a repeated export result ran the next steps again: %d imports, %d transfers", n, len(e.transfers))
	}

	// Other commands are not migration steps.
	e.runner.HandleJobResult(&jobs.Job{ID: *m.ExportJobID, NodeID: "src", CommandName: "app.start"}, false, "")
	if e.get(t, m.ID).Status != MigrationImporting {
		t.Fatal("an unrelated job changed the migration")
	}
}

func TestMigration_FailStale(t *testing.T) {
	e := newMigrationEnv()
	transferring, _ := e.runner.Start("alice", "src", "dst", "joplin", MigrationModeMove, false)
	_, _ = e.repo.Transition(transferring.ID, []MigrationStatus{MigrationExporting}, MigrationUpdate{Status: MigrationTransferring})

	e.market.apps = append(e.market.apps, &MarketplaceApp{ID: "a2", NodeID: "src", AppName: "wiki", Status: StatusRunning})
	importing, _ := e.runner.Start("alice", "src", "dst", "wiki", MigrationModeMove, false)
	_, _ = e.repo.Transition(importing.ID, []MigrationStatus{MigrationExporting}, MigrationUpdate{Status: MigrationImporting})

	n, err := e.runner.FailStale()
	if err != nil || n != 2 {
		t.Fatalf("FailStale = %d, %v", n, err)
	}
	if m := e.get(t, transferring.ID); m.Status != MigrationFailed || *m.Error != errMigrationTimedOut {
		t.Fatalf("transferring: %+v", m)
	}
	if m := e.get(t, importing.ID); m.Status != MigrationFailed || *m.Error != errMigrationImportTimeout {
		t.Fatalf("importing: %+v", m)
	}
	// Only the app that never reached the target is started again on the source.
	if e.countSent(cmdAppStart) != 1 || e.lastSent(t, cmdAppStart).params["app_name"] != "joplin" {
		t.Fatalf("app.start jobs: %v", e.sent)
	}
}

func TestSanitizeWarnings(t *testing.T) {
	in := []string{"  ok  ", "", "line\nbreak\x1b[31m", strings.Repeat("é", maxMigrationWarningRunes+10)}
	for i := 0; i < maxMigrationWarnings; i++ {
		in = append(in, "extra")
	}
	got := sanitizeWarnings(in)
	if len(got) != maxMigrationWarnings || got[0] != "ok" || strings.ContainsAny(got[1], "\n\x1b") {
		t.Fatalf("unexpected %q", got[:3])
	}
	if r := []rune(got[2]); len(r) != maxMigrationWarningRunes+1 {
		t.Fatalf("long warning not truncated: %d runes", len(r))
	}
}

func TestMigration_ReplaceTargetDataReachesImport(t *testing.T) {
	e := newMigrationEnv()
	m, err := e.runner.Start("alice", "src", "dst", "joplin", MigrationModeClone, true)
	if err != nil {
		t.Fatal(err)
	}
	if !m.ReplaceTargetData {
		t.Fatal("the migration does not record the choice")
	}
	e.runner.HandleJobResult(e.job(t, m.ExportJobID), true, exportOK(m))
	if imp := e.lastSent(t, cmdAppImport); imp.params["replace_leftover_data"] != true {
		t.Fatalf("import job params %+v", imp.params)
	}
}
