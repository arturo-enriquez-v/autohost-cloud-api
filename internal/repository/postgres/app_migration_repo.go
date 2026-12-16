// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"

	"github.com/arturo/autohost-cloud-api/internal/core/apps"
)

// AppMigrationRepository implements apps.AppMigrationRepository.
type AppMigrationRepository struct {
	db *sqlx.DB
}

func NewAppMigrationRepository(db *sqlx.DB) *AppMigrationRepository {
	return &AppMigrationRepository{db: db}
}

const appMigrationColumns = `id, user_id, app_name, source_node_id, target_node_id, mode, status, replace_target_data,
	export_job_id, import_job_id, archive_rel_path, archive_sha256, archive_size_bytes, warnings, error,
	created_at, updated_at, finished_at`

// appMigrationRow is apps.AppMigration with the warnings array in a scannable type.
type appMigrationRow struct {
	apps.AppMigration
	Warnings pq.StringArray `db:"warnings"`
}

func (r appMigrationRow) toDomain() *apps.AppMigration {
	m := r.AppMigration
	m.Warnings = []string(r.Warnings)
	if m.Warnings == nil {
		m.Warnings = []string{}
	}
	return &m
}

func activeMigrationStatusArray() pq.StringArray {
	return pq.StringArray{string(apps.MigrationExporting), string(apps.MigrationTransferring), string(apps.MigrationImporting)}
}

func (r *AppMigrationRepository) Create(m *apps.AppMigration) (*apps.AppMigration, error) {
	var row appMigrationRow
	err := r.db.GetContext(context.Background(), &row, `
		INSERT INTO app_migrations (user_id, app_name, source_node_id, target_node_id, mode, status, replace_target_data)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING `+appMigrationColumns,
		m.UserID, m.AppName, m.SourceNodeID, m.TargetNodeID, m.Mode, m.Status, m.ReplaceTargetData)
	var pqErr *pq.Error
	if errors.As(err, &pqErr) && pqErr.Code == "23505" {
		return nil, apps.ErrMigrationInProgress
	}
	if err != nil {
		return nil, err
	}
	return row.toDomain(), nil
}

func (r *AppMigrationRepository) get(query string, args ...any) (*apps.AppMigration, error) {
	var row appMigrationRow
	err := r.db.GetContext(context.Background(), &row, query, args...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, apps.ErrMigrationNotFound
	}
	if err != nil {
		return nil, err
	}
	return row.toDomain(), nil
}

func (r *AppMigrationRepository) GetByID(id string) (*apps.AppMigration, error) {
	if !isUUID(id) {
		return nil, apps.ErrMigrationNotFound
	}
	return r.get(`SELECT `+appMigrationColumns+` FROM app_migrations WHERE id = $1`, id)
}

func (r *AppMigrationRepository) FindByJobID(jobID string) (*apps.AppMigration, error) {
	if !isUUID(jobID) {
		return nil, apps.ErrMigrationNotFound
	}
	return r.get(`SELECT `+appMigrationColumns+` FROM app_migrations
		WHERE export_job_id = $1 OR import_job_id = $1 LIMIT 1`, jobID)
}

func (r *AppMigrationRepository) list(query string, args ...any) ([]*apps.AppMigration, error) {
	var rows []appMigrationRow
	if err := r.db.SelectContext(context.Background(), &rows, query, args...); err != nil {
		return nil, err
	}
	out := make([]*apps.AppMigration, len(rows))
	for i, row := range rows {
		out[i] = row.toDomain()
	}
	return out, nil
}

func (r *AppMigrationRepository) ListByNode(nodeID string, limit int) ([]*apps.AppMigration, error) {
	if !isUUID(nodeID) {
		return []*apps.AppMigration{}, nil
	}
	return r.list(`SELECT `+appMigrationColumns+` FROM app_migrations
		WHERE source_node_id = $1 OR target_node_id = $1
		ORDER BY created_at DESC LIMIT $2`, nodeID, limit)
}

func (r *AppMigrationRepository) Transition(id string, from []apps.MigrationStatus, u apps.MigrationUpdate) (bool, error) {
	fromArr := make(pq.StringArray, len(from))
	for i, s := range from {
		fromArr[i] = string(s)
	}
	warnings := pq.StringArray(u.Warnings)
	if warnings == nil {
		warnings = pq.StringArray{}
	}
	res, err := r.db.ExecContext(context.Background(), `
		UPDATE app_migrations SET
			status             = $2,
			export_job_id      = COALESCE($3, export_job_id),
			import_job_id      = COALESCE($4, import_job_id),
			archive_rel_path   = COALESCE($5, archive_rel_path),
			archive_sha256     = COALESCE($6, archive_sha256),
			archive_size_bytes = COALESCE($7, archive_size_bytes),
			warnings           = warnings || $8::text[],
			error              = COALESCE($9, error),
			updated_at         = NOW(),
			finished_at        = CASE WHEN $2 IN ('completed', 'failed') THEN NOW() ELSE finished_at END
		WHERE id = $1 AND status = ANY($10)`,
		id, u.Status, u.ExportJobID, u.ImportJobID, u.ArchiveRelPath, u.ArchiveSHA256, u.ArchiveSize,
		warnings, u.Error, fromArr)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (r *AppMigrationRepository) ListStale(before time.Time) ([]*apps.AppMigration, error) {
	return r.list(`SELECT `+appMigrationColumns+` FROM app_migrations
		WHERE status = ANY($1) AND updated_at < $2`, activeMigrationStatusArray(), before)
}
