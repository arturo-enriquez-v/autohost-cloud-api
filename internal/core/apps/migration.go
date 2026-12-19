// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package apps

import (
	"errors"
	"time"
)

// MigrationMode says what happens to the app on the source node.
type MigrationMode string

const (
	// MigrationModeClone copies the app: it is started again on the source once its data is packed.
	MigrationModeClone MigrationMode = "clone"
	// MigrationModeMove leaves the app stopped on the source; the user removes it once the target works.
	MigrationModeMove MigrationMode = "move"
)

// MigrationStatus is the step an app migration is at.
type MigrationStatus string

const (
	MigrationExporting    MigrationStatus = "exporting"    // app.export runs on the source node
	MigrationTransferring MigrationStatus = "transferring" // the API copies the archive to the target node
	MigrationImporting    MigrationStatus = "importing"    // app.import runs on the target node
	MigrationCompleted    MigrationStatus = "completed"
	MigrationFailed       MigrationStatus = "failed"
)

// activeMigrationStatuses are the steps of a migration that has not finished.
var activeMigrationStatuses = []MigrationStatus{MigrationExporting, MigrationTransferring, MigrationImporting}

var (
	ErrMigrationNotFound = errors.New("app migration not found")
	// ErrMigrationAppNotFound: the source node has no installed app with that name.
	ErrMigrationAppNotFound = errors.New("app not found on the source node")
	// ErrMigrationAppOnTarget: the target node already has an app with that name.
	ErrMigrationAppOnTarget = errors.New("the target node already has an app with that name")
	// ErrMigrationInProgress: the app already has a migration that has not finished, from its source node
	// or into its target node.
	ErrMigrationInProgress = errors.New("the app already has a migration in progress")
	// ErrMigrationNodeOffline: the source or the target node is not connected.
	ErrMigrationNodeOffline = errors.New("the source and target nodes must be online")
	// ErrMigrationSameNode: the source and the target are the same node.
	ErrMigrationSameNode = errors.New("the source and target nodes must be different")
	// ErrInvalidMigrationMode: the mode is not clone or move.
	ErrInvalidMigrationMode = errors.New("mode must be clone or move")
)

// AppMigration is the copy of a compose app from one node to another.
type AppMigration struct {
	ID           string          `db:"id"             json:"id"`
	UserID       string          `db:"user_id"        json:"user_id"`
	AppName      string          `db:"app_name"       json:"app_name"`
	SourceNodeID string          `db:"source_node_id" json:"source_node_id"`
	TargetNodeID string          `db:"target_node_id" json:"target_node_id"`
	Mode         MigrationMode   `db:"mode"           json:"mode"`
	Status       MigrationStatus `db:"status"         json:"status"`
	// ReplaceTargetData lets app.import delete the volumes a previous install of the app left on the target.
	ReplaceTargetData bool    `db:"replace_target_data" json:"replace_target_data"`
	ExportJobID       *string `db:"export_job_id"  json:"export_job_id,omitempty"`
	ImportJobID       *string `db:"import_job_id"  json:"import_job_id,omitempty"`
	// ArchiveRelPath and ArchiveSHA256 locate and check the archive in both nodes' shared folders.
	ArchiveRelPath *string  `db:"archive_rel_path"   json:"-"`
	ArchiveSHA256  *string  `db:"archive_sha256"     json:"-"`
	ArchiveSize    *int64   `db:"archive_size_bytes" json:"archive_size_bytes,omitempty"`
	Warnings       []string `db:"-"                  json:"warnings"`
	// Error is a fixed message per failed step. The agent's own error is in the export or import job.
	Error      *string    `db:"error"       json:"error,omitempty"`
	CreatedAt  time.Time  `db:"created_at"  json:"created_at"`
	UpdatedAt  time.Time  `db:"updated_at"  json:"updated_at"`
	FinishedAt *time.Time `db:"finished_at" json:"finished_at,omitempty"`
}

// MigrationUpdate is a change of an app migration's step. Nil fields keep their value; Warnings are added
// to the stored ones.
type MigrationUpdate struct {
	Status         MigrationStatus
	ExportJobID    *string
	ImportJobID    *string
	ArchiveRelPath *string
	ArchiveSHA256  *string
	ArchiveSize    *int64
	Warnings       []string
	Error          *string
}

// AppMigrationRepository stores app migrations.
type AppMigrationRepository interface {
	// Create stores a new migration; ErrMigrationInProgress if the app already has an active one on its
	// source or target node.
	Create(m *AppMigration) (*AppMigration, error)
	// GetByID returns ErrMigrationNotFound when there is none.
	GetByID(id string) (*AppMigration, error)
	// FindByJobID returns the migration whose export or import job is jobID, or ErrMigrationNotFound.
	FindByJobID(jobID string) (*AppMigration, error)
	// ListByNode returns the newest migrations from or to the node.
	ListByNode(nodeID string, limit int) ([]*AppMigration, error)
	// Transition applies u if the migration is in one of the from statuses, and reports whether it was.
	Transition(id string, from []MigrationStatus, u MigrationUpdate) (bool, error)
	// ListStale returns the active migrations not updated since before.
	ListStale(before time.Time) ([]*AppMigration, error)
}
