// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package postgres

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
)

// PlanRepository stores plans and counts each user's resource usage in PostgreSQL.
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

const planColumns = `p.id, p.name, p.description, p.is_default, p.max_nodes, p.max_scheduled_tasks,
	p.max_service_monitors, p.max_file_shares, p.max_backup_storage_bytes, p.max_ai_diagnostics_month,
	p.max_assistant_messages_day, p.features, p.created_at, p.updated_at`

// planRow scans a plan with its features array.
type planRow struct {
	identity.Plan
	FeatureList pq.StringArray `db:"features"`
}

func (r planRow) toPlan() *identity.Plan {
	p := r.Plan
	p.Features = []string(r.FeatureList)
	if p.Features == nil {
		p.Features = []string{}
	}
	return &p
}

func (r *PlanRepository) GetUserPlan(userID string) (*identity.UserPlan, error) {
	var row struct {
		Role     string  `db:"role"`
		IsActive bool    `db:"is_active"`
		PlanID   *string `db:"plan_id"`
	}
	err := r.db.Get(&row, `SELECT role, is_active, plan_id FROM users WHERE id = $1`, userID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("plan.GetUserPlan: %w", err)
	}
	up := &identity.UserPlan{Role: row.Role, IsActive: row.IsActive}
	if row.PlanID != nil {
		p, err := r.GetPlan(*row.PlanID)
		if err != nil && !errors.Is(err, identity.ErrPlanNotFound) {
			return nil, err
		}
		up.Plan = p
	}
	return up, nil
}

// resourceCountQueries count what a user has of each resource kept in the database. Metered resources
// count this month's or today's usage events.
var resourceCountQueries = map[identity.Resource]string{
	identity.ResourceNodes:           `SELECT COUNT(*) FROM nodes WHERE owner_id = $1`,
	identity.ResourceScheduledTasks:  `SELECT COUNT(*) FROM scheduled_tasks WHERE user_id = $1`,
	identity.ResourceServiceMonitors: `SELECT COUNT(*) FROM service_monitors WHERE user_id = $1`,
	identity.ResourceFileShares:      `SELECT COUNT(*) FROM file_shares WHERE owner_id = $1`,
	identity.ResourceAIDiagnostics: `SELECT COUNT(*) FROM usage_events
		WHERE user_id = $1 AND kind = 'ai_diagnostics' AND created_at >= date_trunc('month', now())`,
	identity.ResourceAssistantMessages: `SELECT COUNT(*) FROM usage_events
		WHERE user_id = $1 AND kind = 'assistant_messages' AND created_at >= date_trunc('day', now())`,
}

func (r *PlanRepository) CountResource(userID string, res identity.Resource) (int64, error) {
	q, ok := resourceCountQueries[res]
	if !ok {
		return 0, nil
	}
	var n int64
	if err := r.db.Get(&n, q, userID); err != nil {
		return 0, fmt.Errorf("plan.CountResource %s: %w", res, err)
	}
	return n, nil
}

func (r *PlanRepository) RecordUsage(userID string, res identity.Resource) error {
	if _, err := r.db.Exec(`INSERT INTO usage_events (user_id, kind) VALUES ($1, $2)`, userID, string(res)); err != nil {
		return fmt.Errorf("plan.RecordUsage: %w", err)
	}
	return nil
}

func (r *PlanRepository) ListPlans() ([]*identity.Plan, error) {
	var rows []planRow
	err := r.db.Select(&rows, `SELECT `+planColumns+`,
		(SELECT COUNT(*) FROM users u WHERE u.plan_id = p.id) AS users_count
		FROM plans p ORDER BY p.created_at, p.id`)
	if err != nil {
		return nil, fmt.Errorf("plan.ListPlans: %w", err)
	}
	plans := make([]*identity.Plan, 0, len(rows))
	for _, row := range rows {
		plans = append(plans, row.toPlan())
	}
	return plans, nil
}

func (r *PlanRepository) GetPlan(id string) (*identity.Plan, error) {
	var p planRow
	err := r.db.Get(&p, `SELECT `+planColumns+`,
		(SELECT COUNT(*) FROM users u WHERE u.plan_id = p.id) AS users_count
		FROM plans p WHERE p.id = $1`, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, identity.ErrPlanNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("plan.GetPlan: %w", err)
	}
	return p.toPlan(), nil
}

func (r *PlanRepository) CreatePlan(in identity.PlanInput) (*identity.Plan, error) {
	err := r.inTx(func(tx *sqlx.Tx) error {
		if in.IsDefault {
			if _, err := tx.Exec(`UPDATE plans SET is_default = false, updated_at = now() WHERE is_default`); err != nil {
				return err
			}
		}
		l := in.Limits
		_, err := tx.Exec(`INSERT INTO plans (id, name, description, is_default, max_nodes, max_scheduled_tasks,
			max_service_monitors, max_file_shares, max_backup_storage_bytes, max_ai_diagnostics_month,
			max_assistant_messages_day, features) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
			in.ID, in.Name, in.Description, in.IsDefault, l.MaxNodes, l.MaxScheduledTasks, l.MaxServiceMonitors,
			l.MaxFileShares, l.MaxBackupStorageBytes, l.MaxAIDiagnosticsMonth, l.MaxAssistantMessagesDay,
			pq.StringArray(nonNilStrings(in.Features)))
		var pqErr *pq.Error
		if errors.As(err, &pqErr) && pqErr.Code == "23505" {
			return identity.ErrPlanExists
		}
		return err
	})
	if err != nil {
		if errors.Is(err, identity.ErrPlanExists) {
			return nil, err
		}
		return nil, fmt.Errorf("plan.CreatePlan: %w", err)
	}
	return r.GetPlan(in.ID)
}

func (r *PlanRepository) UpdatePlan(id string, in identity.PlanInput) (*identity.Plan, error) {
	err := r.inTx(func(tx *sqlx.Tx) error {
		if in.IsDefault {
			if _, err := tx.Exec(`UPDATE plans SET is_default = false, updated_at = now() WHERE is_default AND id <> $1`, id); err != nil {
				return err
			}
		}
		l := in.Limits
		res, err := tx.Exec(`UPDATE plans SET name = $2, description = $3, is_default = $4, max_nodes = $5,
			max_scheduled_tasks = $6, max_service_monitors = $7, max_file_shares = $8, max_backup_storage_bytes = $9,
			max_ai_diagnostics_month = $10, max_assistant_messages_day = $11, features = $12, updated_at = now()
			WHERE id = $1`,
			id, in.Name, in.Description, in.IsDefault, l.MaxNodes, l.MaxScheduledTasks, l.MaxServiceMonitors,
			l.MaxFileShares, l.MaxBackupStorageBytes, l.MaxAIDiagnosticsMonth, l.MaxAssistantMessagesDay,
			pq.StringArray(nonNilStrings(in.Features)))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return identity.ErrPlanNotFound
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, identity.ErrPlanNotFound) {
			return nil, err
		}
		return nil, fmt.Errorf("plan.UpdatePlan: %w", err)
	}
	return r.GetPlan(id)
}

func (r *PlanRepository) DeletePlan(id string) error {
	res, err := r.db.Exec(`DELETE FROM plans WHERE id = $1`, id)
	var pqErr *pq.Error
	if errors.As(err, &pqErr) && pqErr.Code == "23503" {
		return identity.ErrPlanInUse
	}
	if err != nil {
		return fmt.Errorf("plan.DeletePlan: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return identity.ErrPlanNotFound
	}
	return nil
}

func (r *PlanRepository) SetUserPlan(userID string, planID *string) error {
	res, err := r.db.Exec(`UPDATE users SET plan_id = $2, updated_at = now() WHERE id = $1`, userID, planID)
	var pqErr *pq.Error
	if errors.As(err, &pqErr) && pqErr.Code == "23503" {
		return identity.ErrPlanNotFound
	}
	if err != nil {
		return fmt.Errorf("plan.SetUserPlan: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return identity.ErrUserNotFound
	}
	return nil
}

func (r *PlanRepository) inTx(fn func(tx *sqlx.Tx) error) error {
	tx, err := r.db.Beginx()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}
