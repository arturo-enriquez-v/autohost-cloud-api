// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package postgres

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/core/apps"
	"github.com/jmoiron/sqlx"
)

// MarketplaceRepository implements apps.MarketplaceRepository using PostgreSQL.
type MarketplaceRepository struct {
	db *sqlx.DB
}

func NewMarketplaceRepository(db *sqlx.DB) *MarketplaceRepository {
	return &MarketplaceRepository{db: db}
}

type marketplaceAppModel struct {
	ID        string         `db:"id"`
	NodeID    string         `db:"node_id"`
	AppName   string         `db:"app_name"`
	JobID     sql.NullString `db:"job_id"`
	Status    string         `db:"status"`
	CreatedAt time.Time      `db:"created_at"`
	UpdatedAt time.Time      `db:"updated_at"`
	JobError  sql.NullString `db:"job_error"`
}

// marketplaceErrorChars is how much of a failed install's job error FindByNodeID returns. Older agents
// store the whole `docker compose up` output, image pull progress included; the cause is at the end.
const marketplaceErrorChars = 2000

func (r *MarketplaceRepository) Create(app *apps.MarketplaceApp) (*apps.MarketplaceApp, error) {
	var m marketplaceAppModel
	err := r.db.QueryRowContext(context.Background(), `
		INSERT INTO marketplace_apps (node_id, app_name, status)
		VALUES ($1, $2, $3)
		ON CONFLICT (node_id, app_name)
		DO UPDATE SET status = 'installing', job_id = NULL, updated_at = NOW()
		RETURNING id, node_id, app_name, job_id, status, created_at, updated_at`,
		app.NodeID, app.AppName, app.Status,
	).Scan(&m.ID, &m.NodeID, &m.AppName, &m.JobID, &m.Status, &m.CreatedAt, &m.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return modelToMarketplaceApp(m), nil
}

func (r *MarketplaceRepository) FindByNodeID(nodeID string) ([]*apps.MarketplaceApp, error) {
	var models []marketplaceAppModel
	err := r.db.SelectContext(context.Background(), &models,
		`SELECT m.id, m.node_id, m.app_name, m.job_id, m.status, m.created_at, m.updated_at,
		        CASE WHEN m.status = 'failed' THEN RIGHT(j.error, $2) END AS job_error
		 FROM marketplace_apps m
		 LEFT JOIN jobs j ON j.id = m.job_id
		 WHERE m.node_id = $1 ORDER BY m.created_at DESC`, nodeID, marketplaceErrorChars)
	if err != nil {
		return nil, err
	}
	result := make([]*apps.MarketplaceApp, len(models))
	for i, m := range models {
		result[i] = modelToMarketplaceApp(m)
	}
	return result, nil
}

func (r *MarketplaceRepository) FindByJobID(jobID string) (*apps.MarketplaceApp, error) {
	var m marketplaceAppModel
	err := r.db.GetContext(context.Background(), &m,
		`SELECT id, node_id, app_name, job_id, status, created_at, updated_at
		 FROM marketplace_apps WHERE job_id = $1`, jobID)
	if err != nil {
		return nil, err
	}
	return modelToMarketplaceApp(m), nil
}

func (r *MarketplaceRepository) UpdateStatus(id string, status apps.AppStatus) error {
	_, err := r.db.ExecContext(context.Background(),
		`UPDATE marketplace_apps SET status = $1, updated_at = NOW() WHERE id = $2`, status, id)
	return err
}

func (r *MarketplaceRepository) UpdateJobID(id, jobID string) error {
	_, err := r.db.ExecContext(context.Background(),
		`UPDATE marketplace_apps SET job_id = $1, updated_at = NOW() WHERE id = $2`, jobID, id)
	return err
}

func (r *MarketplaceRepository) DeleteByNodeAndName(nodeID, appName string) error {
	_, err := r.db.ExecContext(context.Background(),
		`DELETE FROM marketplace_apps WHERE node_id = $1 AND app_name = $2`, nodeID, appName)
	return err
}

func modelToMarketplaceApp(m marketplaceAppModel) *apps.MarketplaceApp {
	app := &apps.MarketplaceApp{
		ID:        m.ID,
		NodeID:    m.NodeID,
		AppName:   m.AppName,
		Status:    apps.AppStatus(m.Status),
		CreatedAt: m.CreatedAt,
		UpdatedAt: m.UpdatedAt,
	}
	if m.JobID.Valid {
		app.JobID = &m.JobID.String
	}
	if m.JobError.Valid {
		app.Error = strings.TrimSpace(m.JobError.String)
	}
	return app
}
