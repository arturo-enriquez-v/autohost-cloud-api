// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/arturo/autohost-cloud-api/internal/core/jobs"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
)

// Agent commands of an app migration (autohost-agent internal/dispatcher/app_export.go, app_import.go).
const (
	cmdAppExport = "app.export"
	cmdAppImport = "app.import"
	cmdAppStart  = "app.start"
)

// Fixed messages stored on a failed migration. The agent's error is in the export or import job.
const (
	errMigrationDispatch      = "could not dispatch the job to the node"
	errMigrationExport        = "the export failed on the source node"
	errMigrationExportResult  = "the source node returned an invalid export result"
	errMigrationTransfer      = "the archive could not be copied to the target node"
	errMigrationImport        = "the import failed on the target node"
	errMigrationTimedOut      = "the migration stopped responding"
	errMigrationImportTimeout = "the import stopped responding: check the app on the target node"
)

// Limits on what an agent reports back.
const (
	maxMigrationWarnings     = 20
	maxMigrationWarningRunes = 300
)

// migrationTransferTimeout bounds the copy of an archive between nodes. The agents' own file transfers
// stop after an hour.
const migrationTransferTimeout = 2 * time.Hour

// MigrationStaleAfter is how long an active migration may go without a change before it is failed: the
// API restarted during a copy, or a node never reported its job.
const MigrationStaleAfter = 6 * time.Hour

// migrationListLimit is how many migrations ListByNode returns.
const migrationListLimit = 50

var (
	migrationAppNameRe = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
	sha256HexRe        = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
)

// MigrationJobDispatcher sends jobs to connected nodes (grpc.NodeAgentServer).
type MigrationJobDispatcher interface {
	DispatchJobWithParams(nodeID, jobID, commandName string, commandType jobs.CommandType, params string) error
	IsNodeConnected(nodeID string) bool
}

// MigrationJobs creates jobs (jobs.JobService).
type MigrationJobs interface {
	DispatchWithParams(nodeID, commandName string, commandType jobs.CommandType, params string) (*jobs.Job, error)
}

// MigrationFiles copies and deletes files in nodes' shared folders (filetransfer.Service).
type MigrationFiles interface {
	MasterBaseURL() string
	TransferSharedFile(ctx context.Context, baseURL string, src *node.Node, srcRelPath string, dst *node.Node, dstRelPath string) (int64, error)
	DeleteNodeSharedFileIfExists(ctx context.Context, n *node.Node, relPath string) error
}

// MigrationRunner moves or clones compose apps between nodes: app.export on the source, a copy of the
// archive through the API, app.import on the target. Each step starts when the previous one reports, in
// whichever API process receives the job result; the steps are guarded by the stored status, so a result
// handled twice does not run a step twice.
type MigrationRunner struct {
	repo       AppMigrationRepository
	jobs       MigrationJobs
	dispatcher MigrationJobDispatcher
	nodes      BackupNodeLookup
	files      MigrationFiles
	apps       MarketplaceRepository
	// publish announces a changed migration (event stream). Nil drops it.
	publish func(*AppMigration)
	// async runs the slow steps (copy, cleanup) in the background. Tests run them inline.
	async func(func())
	now   func() time.Time
}

func NewMigrationRunner(repo AppMigrationRepository, jobSvc MigrationJobs, dispatcher MigrationJobDispatcher, nodes BackupNodeLookup, files MigrationFiles, apps MarketplaceRepository) *MigrationRunner {
	return &MigrationRunner{
		repo: repo, jobs: jobSvc, dispatcher: dispatcher, nodes: nodes, files: files, apps: apps,
		async: func(f func()) { go f() },
		now:   time.Now,
	}
}

// SetPublisher sets the function that announces changed migrations.
func (r *MigrationRunner) SetPublisher(fn func(*AppMigration)) {
	r.publish = fn
}

// Get returns a migration by ID.
func (r *MigrationRunner) Get(id string) (*AppMigration, error) {
	return r.repo.GetByID(id)
}

// ListByNode returns the newest migrations from or to a node.
func (r *MigrationRunner) ListByNode(nodeID string) ([]*AppMigration, error) {
	return r.repo.ListByNode(nodeID, migrationListLimit)
}

// Start begins moving or cloning appName from sourceNodeID to targetNodeID on behalf of userID, who must
// already be authorized on both nodes. With replaceTargetData, data a previous install of the app left on the
// target is deleted to make way for the imported one. It returns the migration, exporting.
func (r *MigrationRunner) Start(userID, sourceNodeID, targetNodeID, appName string, mode MigrationMode, replaceTargetData bool) (*AppMigration, error) {
	if mode != MigrationModeClone && mode != MigrationModeMove {
		return nil, ErrInvalidMigrationMode
	}
	if !migrationAppNameRe.MatchString(appName) {
		return nil, ErrMigrationAppNotFound
	}
	if sourceNodeID == targetNodeID {
		return nil, ErrMigrationSameNode
	}

	sourceApps, err := r.apps.FindByNodeID(sourceNodeID)
	if err != nil {
		return nil, fmt.Errorf("list source apps: %w", err)
	}
	if !hasAppWithStatus(sourceApps, appName, StatusRunning) {
		return nil, ErrMigrationAppNotFound
	}
	targetApps, err := r.apps.FindByNodeID(targetNodeID)
	if err != nil {
		return nil, fmt.Errorf("list target apps: %w", err)
	}
	// A failed installation left nothing on the node (or app.import will refuse what it left).
	if hasAppWithStatus(targetApps, appName, StatusRunning) || hasAppWithStatus(targetApps, appName, StatusInstalling) {
		return nil, ErrMigrationAppOnTarget
	}
	if !r.dispatcher.IsNodeConnected(sourceNodeID) || !r.dispatcher.IsNodeConnected(targetNodeID) {
		return nil, ErrMigrationNodeOffline
	}

	m, err := r.repo.Create(&AppMigration{
		UserID:       userID,
		AppName:      appName,
		SourceNodeID: sourceNodeID,
		TargetNodeID: targetNodeID,
		Mode:         mode,
		Status:       MigrationExporting,

		ReplaceTargetData: replaceTargetData,
	})
	if err != nil {
		return nil, err
	}

	params := map[string]any{
		"app_name":      appName,
		"migration_id":  m.ID,
		"restart_after": mode == MigrationModeClone,
	}
	jobID, err := r.dispatchJob(m.SourceNodeID, cmdAppExport, params, func(jobID string) error {
		_, err := r.repo.Transition(m.ID, []MigrationStatus{MigrationExporting}, MigrationUpdate{Status: MigrationExporting, ExportJobID: &jobID})
		return err
	})
	if err != nil {
		log.Printf("[ERROR] migration %s: dispatch export: %v", m.ID, err)
		r.fail(m, MigrationExporting, errMigrationDispatch)
		return nil, fmt.Errorf("start migration: %w", err)
	}
	m.ExportJobID = &jobID
	r.announce(m)
	return m, nil
}

// HandleJobResult advances the migration whose export or import job reported. Other jobs are ignored.
func (r *MigrationRunner) HandleJobResult(job *jobs.Job, succeeded bool, output string) {
	if job == nil || (job.CommandName != cmdAppExport && job.CommandName != cmdAppImport) {
		return
	}
	m, err := r.repo.FindByJobID(job.ID)
	if err != nil {
		if !errors.Is(err, ErrMigrationNotFound) {
			log.Printf("[ERROR] migration: find by job %s: %v", job.ID, err)
		}
		return
	}
	switch {
	case m.ExportJobID != nil && *m.ExportJobID == job.ID && job.NodeID == m.SourceNodeID:
		r.exportFinished(m, succeeded, output)
	case m.ImportJobID != nil && *m.ImportJobID == job.ID && job.NodeID == m.TargetNodeID:
		r.importFinished(m, succeeded, output)
	}
}

type exportOutput struct {
	RelPath   string   `json:"rel_path"`
	SizeBytes int64    `json:"size_bytes"`
	SHA256    string   `json:"sha256"`
	Warnings  []string `json:"warnings"`
}

type importOutput struct {
	Warnings []string `json:"warnings"`
}

func (r *MigrationRunner) exportFinished(m *AppMigration, succeeded bool, output string) {
	if !succeeded {
		// app.export starts the app again itself when it fails, whatever the mode.
		r.fail(m, MigrationExporting, errMigrationExport)
		return
	}
	var out exportOutput
	if err := json.Unmarshal([]byte(output), &out); err != nil ||
		out.RelPath != MigrationArchiveRelPath(m.ID) || !sha256HexRe.MatchString(out.SHA256) || out.SizeBytes < 0 {
		log.Printf("[ERROR] migration %s: unexpected export result from node %s", m.ID, m.SourceNodeID)
		r.failAndClean(m, MigrationExporting, errMigrationExportResult)
		return
	}
	sha := strings.ToLower(out.SHA256)
	ok, err := r.repo.Transition(m.ID, []MigrationStatus{MigrationExporting}, MigrationUpdate{
		Status:         MigrationTransferring,
		ArchiveRelPath: &out.RelPath,
		ArchiveSHA256:  &sha,
		ArchiveSize:    &out.SizeBytes,
		Warnings:       sanitizeWarnings(out.Warnings),
	})
	if err != nil {
		log.Printf("[ERROR] migration %s: mark transferring: %v", m.ID, err)
		return
	}
	if !ok {
		return // already handled
	}
	m = r.reload(m)
	r.announce(m)
	r.async(func() { r.transfer(m) })
}

// transfer copies the archive to the target node and starts app.import there.
func (r *MigrationRunner) transfer(m *AppMigration) {
	src, dst, err := r.migrationNodes(m)
	if err != nil {
		log.Printf("[ERROR] migration %s: %v", m.ID, err)
		r.failAndClean(m, MigrationTransferring, errMigrationTransfer)
		return
	}
	relPath := MigrationArchiveRelPath(m.ID)
	ctx, cancel := context.WithTimeout(context.Background(), migrationTransferTimeout)
	defer cancel()
	log.Printf("[migration] %s: copying %s from node %s to node %s", m.ID, m.AppName, m.SourceNodeID, m.TargetNodeID)
	if _, err := r.files.TransferSharedFile(ctx, r.files.MasterBaseURL(), src, relPath, dst, relPath); err != nil {
		log.Printf("[ERROR] migration %s: transfer: %v", m.ID, err)
		r.failAndClean(m, MigrationTransferring, errMigrationTransfer)
		return
	}

	sha := ""
	if m.ArchiveSHA256 != nil {
		sha = *m.ArchiveSHA256
	}
	params := map[string]any{"app_name": m.AppName, "migration_id": m.ID, "sha256": sha}
	if m.ReplaceTargetData {
		params["replace_leftover_data"] = true
	}
	_, err = r.dispatchJob(m.TargetNodeID, cmdAppImport, params, func(jobID string) error {
		ok, err := r.repo.Transition(m.ID, []MigrationStatus{MigrationTransferring}, MigrationUpdate{Status: MigrationImporting, ImportJobID: &jobID})
		if err == nil && !ok {
			err = errors.New("migration is no longer transferring")
		}
		return err
	})
	if err != nil {
		log.Printf("[ERROR] migration %s: dispatch import: %v", m.ID, err)
		r.failAndClean(m, MigrationTransferring, errMigrationDispatch)
		return
	}
	r.announce(r.reload(m))
}

func (r *MigrationRunner) importFinished(m *AppMigration, succeeded bool, output string) {
	if !succeeded {
		r.failAndClean(m, MigrationImporting, errMigrationImport)
		return
	}
	var out importOutput
	_ = json.Unmarshal([]byte(output), &out)
	ok, err := r.repo.Transition(m.ID, []MigrationStatus{MigrationImporting}, MigrationUpdate{
		Status:   MigrationCompleted,
		Warnings: sanitizeWarnings(out.Warnings),
	})
	if err != nil {
		log.Printf("[ERROR] migration %s: mark completed: %v", m.ID, err)
		return
	}
	if !ok {
		return
	}
	r.registerTargetApp(m)
	r.announce(r.reload(m))
	// app.import removed its own copy; the source keeps one.
	r.async(func() { r.deleteArchive(m, m.SourceNodeID) })
}

// registerTargetApp lists the imported app among the target node's apps, like an installed one.
func (r *MigrationRunner) registerTargetApp(m *AppMigration) {
	app, err := r.apps.Create(&MarketplaceApp{NodeID: m.TargetNodeID, AppName: m.AppName, Status: StatusRunning})
	if err != nil {
		log.Printf("[ERROR] migration %s: register app on target node: %v", m.ID, err)
		return
	}
	// Create resets an existing row (a failed installation) to installing.
	if app.Status != StatusRunning {
		if err := r.apps.UpdateStatus(app.ID, StatusRunning); err != nil {
			log.Printf("[ERROR] migration %s: update target app status: %v", m.ID, err)
		}
	}
}

// FailStale fails the migrations without news for MigrationStaleAfter and returns how many there were.
func (r *MigrationRunner) FailStale() (int, error) {
	stale, err := r.repo.ListStale(r.now().Add(-MigrationStaleAfter))
	if err != nil {
		return 0, err
	}
	n := 0
	for _, m := range stale {
		msg := errMigrationTimedOut
		if m.Status == MigrationImporting {
			// The app may run on the target already: do not start it again on the source.
			msg = errMigrationImportTimeout
		}
		ok, err := r.repo.Transition(m.ID, []MigrationStatus{m.Status}, MigrationUpdate{Status: MigrationFailed, Error: &msg})
		if err != nil || !ok {
			continue
		}
		n++
		r.announce(r.reload(m))
		if m.Status == MigrationTransferring {
			r.restartSource(m)
		}
		r.async(func() {
			r.deleteArchive(m, m.SourceNodeID)
			r.deleteArchive(m, m.TargetNodeID)
		})
	}
	return n, nil
}

// fail marks the migration failed if it is still at step from, and reports whether it was.
func (r *MigrationRunner) fail(m *AppMigration, from MigrationStatus, msg string) bool {
	ok, err := r.repo.Transition(m.ID, []MigrationStatus{from}, MigrationUpdate{Status: MigrationFailed, Error: &msg})
	if err != nil {
		log.Printf("[ERROR] migration %s: mark failed: %v", m.ID, err)
		return false
	}
	if ok {
		r.announce(r.reload(m))
	}
	return ok
}

// failAndClean fails a migration after its export: the app is started again on the source node (a move
// left it stopped) and the archives are removed.
func (r *MigrationRunner) failAndClean(m *AppMigration, from MigrationStatus, msg string) {
	if !r.fail(m, from, msg) {
		return
	}
	r.restartSource(m)
	r.async(func() {
		r.deleteArchive(m, m.SourceNodeID)
		r.deleteArchive(m, m.TargetNodeID)
	})
}

// restartSource starts the app again on the source node after a failed move. A clone is already running.
func (r *MigrationRunner) restartSource(m *AppMigration) {
	if m.Mode != MigrationModeMove {
		return
	}
	if _, err := r.dispatchJob(m.SourceNodeID, cmdAppStart, map[string]any{"app_name": m.AppName}, nil); err != nil {
		log.Printf("[ERROR] migration %s: start %s again on node %s: %v", m.ID, m.AppName, m.SourceNodeID, err)
	}
}

func (r *MigrationRunner) deleteArchive(m *AppMigration, nodeID string) {
	n, err := r.nodes.GetByID(nodeID)
	if err != nil || n == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := r.files.DeleteNodeSharedFileIfExists(ctx, n, MigrationArchiveRelPath(m.ID)); err != nil {
		log.Printf("[WARN] migration %s: delete archive on node %s: %v", m.ID, nodeID, err)
	}
}

// dispatchJob creates a job and sends it to the node. beforeSend records the job ID first, so the result
// can never arrive before the migration knows its job. A node that is not connected keeps the job pending.
func (r *MigrationRunner) dispatchJob(nodeID, command string, params map[string]any, beforeSend func(jobID string) error) (string, error) {
	paramsJSON, _ := json.Marshal(params)
	j, err := r.jobs.DispatchWithParams(nodeID, command, jobs.CommandTypeDefault, string(paramsJSON))
	if err != nil {
		return "", fmt.Errorf("create %s job: %w", command, err)
	}
	if beforeSend != nil {
		if err := beforeSend(j.ID); err != nil {
			return "", fmt.Errorf("record %s job: %w", command, err)
		}
	}
	if err := r.dispatcher.DispatchJobWithParams(nodeID, j.ID, command, jobs.CommandTypeDefault, string(paramsJSON)); err != nil {
		log.Printf("[migration] node %s not connected, %s job %s stays pending: %v", nodeID, command, j.ID, err)
	}
	return j.ID, nil
}

func (r *MigrationRunner) migrationNodes(m *AppMigration) (*node.Node, *node.Node, error) {
	src, err := r.nodes.GetByID(m.SourceNodeID)
	if err != nil || src == nil {
		return nil, nil, fmt.Errorf("source node %s not found: %v", m.SourceNodeID, err)
	}
	dst, err := r.nodes.GetByID(m.TargetNodeID)
	if err != nil || dst == nil {
		return nil, nil, fmt.Errorf("target node %s not found: %v", m.TargetNodeID, err)
	}
	return src, dst, nil
}

// reload returns the stored migration, or m if it cannot be read.
func (r *MigrationRunner) reload(m *AppMigration) *AppMigration {
	if fresh, err := r.repo.GetByID(m.ID); err == nil && fresh != nil {
		return fresh
	}
	return m
}

func (r *MigrationRunner) announce(m *AppMigration) {
	if r.publish != nil && m != nil {
		r.publish(m)
	}
}

// MigrationArchiveRelPath is where app.export leaves the archive in the source node's shared folder, and
// where the API copies it on the target node.
func MigrationArchiveRelPath(migrationID string) string {
	return "/migrate/" + migrationID + ".tar"
}

func hasAppWithStatus(list []*MarketplaceApp, name string, status AppStatus) bool {
	for _, a := range list {
		if a.AppName == name && a.Status == status {
			return true
		}
	}
	return false
}

// sanitizeWarnings bounds the warnings a node reports: they are shown to users as plain text.
func sanitizeWarnings(in []string) []string {
	var out []string
	for _, w := range in {
		if len(out) == maxMigrationWarnings {
			break
		}
		w = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, strings.TrimSpace(w))
		if runes := []rune(w); len(runes) > maxMigrationWarningRunes {
			w = string(runes[:maxMigrationWarningRunes]) + "…"
		}
		if w != "" {
			out = append(out, w)
		}
	}
	return out
}
