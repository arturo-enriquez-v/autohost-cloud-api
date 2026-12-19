// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package postgres

import (
	"fmt"

	"github.com/jmoiron/sqlx"
)

// PlanRepository implements plan.Repository using PostgreSQL for resource usage queries.
type PlanRepository struct {
	db *sqlx.DB
}

func NewPlanRepository(db *sqlx.DB) *PlanRepository {
	return &PlanRepository{db: db}
}

func (r *PlanRepository) GetUserUsageCounts(userID string) (nodesCount, projectsCount, commandsCount int, backupStorageBytes int64, aiDiagnosticsThisMonth int, err error) {
	var row struct {
		Nodes       int   `db:"nodes"`
		Projects    int   `db:"projects"`
		Commands    int   `db:"commands"`
		BackupBytes int64 `db:"backup_bytes"`
		AIDiag      int   `db:"ai_diag"`
	}
	err = r.db.Get(&row, `
		SELECT
			(SELECT COUNT(*) FROM nodes WHERE owner_id = $1) AS nodes,
			(SELECT COUNT(*) FROM projects WHERE user_id = $1) AS projects,
			(SELECT COUNT(*) FROM node_commands WHERE user_id = $1) AS commands,
			(SELECT COALESCE(SUM(file_size_bytes), 0) FROM backup_records WHERE user_id = $1 AND status = 'completed') AS backup_bytes,
			(SELECT COUNT(*) FROM log_diagnostics WHERE user_id = $1 AND created_at >= date_trunc('month', now())) AS ai_diag`,
		userID)
	if err != nil {
		return 0, 0, 0, 0, 0, fmt.Errorf("count usage: %w", err)
	}
	return row.Nodes, row.Projects, row.Commands, row.BackupBytes, row.AIDiag, nil
}
