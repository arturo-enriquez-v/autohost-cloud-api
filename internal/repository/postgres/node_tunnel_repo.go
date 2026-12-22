// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/jmoiron/sqlx"

	"github.com/arturo/autohost-cloud-api/internal/core/network"
)

// NodeTunnelRepository implements network.NodeTunnelRepository.
type NodeTunnelRepository struct {
	db *sqlx.DB
}

func NewNodeTunnelRepository(db *sqlx.DB) *NodeTunnelRepository {
	return &NodeTunnelRepository{db: db}
}

func (r *NodeTunnelRepository) GetState(nodeID string) (*network.NodeTunnelState, error) {
	var (
		st     network.NodeTunnelState
		status []byte
	)
	err := r.db.QueryRowContext(context.Background(), `
		SELECT node_id, status, last_error, reported_at, requested_at
		FROM node_cloudflare_tunnels WHERE node_id = $1`, nodeID,
	).Scan(&st.NodeID, &status, &st.LastError, &st.ReportedAt, &st.RequestedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	st.Status = json.RawMessage(status)
	return &st, nil
}

func (r *NodeTunnelRepository) SaveReport(nodeID string, status json.RawMessage, lastError string, at time.Time) error {
	_, err := r.db.ExecContext(context.Background(), `
		INSERT INTO node_cloudflare_tunnels (node_id, status, last_error, reported_at, updated_at)
		VALUES ($1, $2, $3, $4, now())
		ON CONFLICT (node_id) DO UPDATE
			SET status = EXCLUDED.status, last_error = EXCLUDED.last_error,
			    reported_at = EXCLUDED.reported_at, updated_at = now()`,
		nodeID, []byte(status), lastError, at)
	return err
}

func (r *NodeTunnelRepository) MarkRequested(nodeID string, at, since time.Time) (bool, error) {
	res, err := r.db.ExecContext(context.Background(), `
		INSERT INTO node_cloudflare_tunnels (node_id, requested_at) VALUES ($1, $2)
		ON CONFLICT (node_id) DO UPDATE SET requested_at = EXCLUDED.requested_at
		WHERE node_cloudflare_tunnels.requested_at IS NULL OR node_cloudflare_tunnels.requested_at < $3`,
		nodeID, at, since)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

type nodeTunnelRouteRow struct {
	NodeID        string         `db:"node_id"`
	Hostname      string         `db:"hostname"`
	Port          int            `db:"port"`
	ContainerName string         `db:"container_name"`
	CreatedBy     sql.NullString `db:"created_by"`
	CreatedAt     time.Time      `db:"created_at"`
	UpdatedAt     time.Time      `db:"updated_at"`
}

func (r *NodeTunnelRepository) ListRoutes(nodeID string) ([]*network.NodeTunnelRoute, error) {
	var rows []nodeTunnelRouteRow
	if err := r.db.SelectContext(context.Background(), &rows, `
		SELECT node_id, hostname, port, container_name, created_by, created_at, updated_at
		FROM node_cloudflare_routes WHERE node_id = $1 ORDER BY hostname`, nodeID); err != nil {
		return nil, err
	}
	out := make([]*network.NodeTunnelRoute, 0, len(rows))
	for _, row := range rows {
		out = append(out, &network.NodeTunnelRoute{
			NodeID: row.NodeID, Hostname: row.Hostname, Port: row.Port, ContainerName: row.ContainerName,
			CreatedBy: row.CreatedBy.String, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
		})
	}
	return out, nil
}

func (r *NodeTunnelRepository) UpsertRoute(rt *network.NodeTunnelRoute) error {
	var createdBy any
	if rt.CreatedBy != "" {
		createdBy = rt.CreatedBy
	}
	_, err := r.db.ExecContext(context.Background(), `
		INSERT INTO node_cloudflare_routes (node_id, hostname, port, container_name, created_by)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (node_id, hostname) DO UPDATE
			SET port = EXCLUDED.port, container_name = EXCLUDED.container_name, updated_at = now()`,
		rt.NodeID, rt.Hostname, rt.Port, rt.ContainerName, createdBy)
	return err
}

func (r *NodeTunnelRepository) DeleteRoute(nodeID, hostname string) error {
	res, err := r.db.ExecContext(context.Background(),
		`DELETE FROM node_cloudflare_routes WHERE node_id = $1 AND hostname = $2`, nodeID, hostname)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return network.ErrNodeTunnelRouteNotFound
	}
	return nil
}

func (r *NodeTunnelRepository) DeleteRoutes(nodeID string) error {
	_, err := r.db.ExecContext(context.Background(), `DELETE FROM node_cloudflare_routes WHERE node_id = $1`, nodeID)
	return err
}
