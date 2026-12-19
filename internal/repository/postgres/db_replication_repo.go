// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"

	"github.com/arturo/autohost-cloud-api/internal/core/dbreplication"
)

// DBReplicationRepository implements dbreplication.Repository.
type DBReplicationRepository struct {
	db *sqlx.DB
}

func NewDBReplicationRepository(db *sqlx.DB) *DBReplicationRepository {
	return &DBReplicationRepository{db: db}
}

const dbReplicationColumns = `id, user_id, engine, mode, status, step, primary_node_id, primary_container,
	replica_node_id, replica_container, publish_replica, wal_keep_limit_mb, switched, password_sealed,
	inspect_result::text AS inspect_result, check_result::text AS check_result, image, pg_version, pgdata,
	data_mount, admin_user, server_args, primary_host, primary_port, relay, replica_port,
	primary_status::text AS primary_status, replica_status::text AS replica_status, lag_seconds, retained_bytes,
	failed_checks, last_checked_at, removal_done, warnings, error, failed_job_id, created_at, updated_at`

// dbReplicationRow is dbreplication.Group with its arrays in scannable types.
type dbReplicationRow struct {
	dbreplication.Group
	ServerArgs pq.StringArray `db:"server_args"`
	Warnings   pq.StringArray `db:"warnings"`
}

func (r dbReplicationRow) toDomain() *dbreplication.Group {
	g := r.Group
	g.ServerArgs = []string(r.ServerArgs)
	g.Warnings = []string(r.Warnings)
	if g.Warnings == nil {
		g.Warnings = []string{}
	}
	return &g
}

func (r *DBReplicationRepository) Create(g *dbreplication.Group) (*dbreplication.Group, error) {
	var row dbReplicationRow
	err := r.db.GetContext(context.Background(), &row, `
		INSERT INTO db_replication_groups (user_id, engine, mode, status, step, primary_node_id, primary_container,
			replica_node_id, replica_container, publish_replica, wal_keep_limit_mb)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		RETURNING `+dbReplicationColumns,
		g.UserID, g.Engine, g.Mode, g.Status, g.Step, g.PrimaryNodeID, g.PrimaryContainer,
		g.ReplicaNodeID, g.ReplicaContainer, g.PublishReplica, g.WalKeepLimitMB)
	var pqErr *pq.Error
	if errors.As(err, &pqErr) && pqErr.Code == "23505" {
		return nil, dbreplication.ErrPrimaryInUse
	}
	if err != nil {
		return nil, err
	}
	return row.toDomain(), nil
}

func (r *DBReplicationRepository) GetByID(id string) (*dbreplication.Group, error) {
	if !isUUID(id) {
		return nil, dbreplication.ErrGroupNotFound
	}
	var row dbReplicationRow
	err := r.db.GetContext(context.Background(), &row,
		`SELECT `+dbReplicationColumns+` FROM db_replication_groups WHERE id = $1`, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, dbreplication.ErrGroupNotFound
	}
	if err != nil {
		return nil, err
	}
	return row.toDomain(), nil
}

func (r *DBReplicationRepository) list(query string, args ...any) ([]*dbreplication.Group, error) {
	var rows []dbReplicationRow
	if err := r.db.SelectContext(context.Background(), &rows, query, args...); err != nil {
		return nil, err
	}
	out := make([]*dbreplication.Group, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.toDomain())
	}
	return out, nil
}

func (r *DBReplicationRepository) ListByUser(userID string) ([]*dbreplication.Group, error) {
	if !isUUID(userID) {
		return []*dbreplication.Group{}, nil
	}
	return r.list(`SELECT `+dbReplicationColumns+` FROM db_replication_groups
		WHERE user_id = $1 ORDER BY created_at DESC LIMIT 200`, userID)
}

func (r *DBReplicationRepository) ListRunning() ([]*dbreplication.Group, error) {
	return r.list(`SELECT ` + dbReplicationColumns + ` FROM db_replication_groups
		WHERE status IN ('streaming', 'lagging', 'broken') ORDER BY created_at`)
}

func (r *DBReplicationRepository) ListStale(before time.Time) ([]*dbreplication.Group, error) {
	return r.list(`SELECT `+dbReplicationColumns+` FROM db_replication_groups
		WHERE status IN ('provisioning', 'switching', 'removing') AND updated_at < $1`, before)
}

func (r *DBReplicationRepository) Transition(id string, from []dbreplication.Status, steps []string, u dbreplication.Update) (bool, error) {
	if !isUUID(id) {
		return false, nil
	}
	fromArr := make(pq.StringArray, len(from))
	for i, s := range from {
		fromArr[i] = string(s)
	}
	set := []string{"updated_at = NOW()"}
	args := []any{id, fromArr}
	add := func(column string, value any) {
		args = append(args, value)
		set = append(set, fmt.Sprintf("%s = $%d", column, len(args)))
	}
	if u.Mode != nil {
		add("mode", string(*u.Mode))
	}
	if u.Status != nil {
		add("status", string(*u.Status))
	}
	if u.Step != nil {
		add("step", *u.Step)
	}
	if u.Password != nil {
		add("password_sealed", *u.Password)
	}
	if u.Image != nil {
		add("image", *u.Image)
	}
	if u.PGVersion != nil {
		add("pg_version", *u.PGVersion)
	}
	if u.PGData != nil {
		add("pgdata", *u.PGData)
	}
	if u.DataMount != nil {
		add("data_mount", *u.DataMount)
	}
	if u.AdminUser != nil {
		add("admin_user", *u.AdminUser)
	}
	if u.ServerArgs != nil {
		add("server_args", pq.StringArray(u.ServerArgs))
	}
	if u.PrimaryHost != nil {
		add("primary_host", *u.PrimaryHost)
	}
	if u.PrimaryPort != nil {
		add("primary_port", *u.PrimaryPort)
	}
	if u.Relay != nil {
		add("relay", *u.Relay)
	}
	if u.ReplicaPort != nil {
		add("replica_port", *u.ReplicaPort)
	}
	if u.LagSeconds != nil {
		add("lag_seconds", *u.LagSeconds)
	}
	if u.RetainedBytes != nil {
		add("retained_bytes", *u.RetainedBytes)
	}
	if u.FailedChecks != nil {
		add("failed_checks", *u.FailedChecks)
	}
	if u.CheckedAt != nil {
		add("last_checked_at", *u.CheckedAt)
	}
	if u.RemovalDone != nil {
		add("removal_done", *u.RemovalDone)
	}
	if len(u.Warnings) > 0 {
		args = append(args, pq.StringArray(u.Warnings))
		n := len(args)
		// Each warning once, however many times a step adds it.
		set = append(set, fmt.Sprintf(`warnings = warnings || ARRAY(SELECT w FROM unnest($%d::text[]) AS w
			WHERE NOT w = ANY(warnings))`, n))
	}
	switch {
	case u.Error != nil:
		add("error", *u.Error)
	case u.ClearError:
		set = append(set, "error = NULL", "failed_job_id = NULL")
	}
	if u.SwapRoles {
		// SET reads the row as it was, so each side takes the other's old value.
		set = append(set, "primary_node_id = replica_node_id", "replica_node_id = primary_node_id",
			"primary_container = replica_container", "replica_container = primary_container", "switched = NOT switched")
	}
	if u.FailedJobID != nil && isUUID(*u.FailedJobID) {
		add("failed_job_id", *u.FailedJobID)
	}
	where := "id = $1 AND status = ANY($2)"
	if len(steps) > 0 {
		args = append(args, pq.StringArray(steps))
		where += fmt.Sprintf(" AND step = ANY($%d)", len(args))
	}
	res, err := r.db.ExecContext(context.Background(),
		`UPDATE db_replication_groups SET `+strings.Join(set, ", ")+` WHERE `+where, args...)
	var pqErr *pq.Error
	if errors.As(err, &pqErr) && pqErr.Code == "23505" {
		return false, dbreplication.ErrPrimaryInUse
	}
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// resultColumns maps a job kind to the column its result goes to and the pair it returns.
var resultColumns = map[string][3]string{
	"inspect":        {"inspect_result", "inspect_result", "check_result"},
	"check":          {"check_result", "inspect_result", "check_result"},
	"status_primary": {"primary_status", "primary_status", "replica_status"},
	"status_replica": {"replica_status", "primary_status", "replica_status"},
}

func (r *DBReplicationRepository) saveResult(id, kind, result string) (*string, *string, error) {
	cols, ok := resultColumns[kind]
	if !ok || !isUUID(id) {
		return nil, nil, fmt.Errorf("save %s result: %w", kind, dbreplication.ErrGroupNotFound)
	}
	var a, b sql.NullString
	err := r.db.QueryRowContext(context.Background(), fmt.Sprintf(
		`UPDATE db_replication_groups SET %s = $2::jsonb, updated_at = NOW() WHERE id = $1
		 RETURNING %s::text, %s::text`, cols[0], cols[1], cols[2]), id, result).Scan(&a, &b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, dbreplication.ErrGroupNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	return nullString(a), nullString(b), nil
}

func (r *DBReplicationRepository) SaveCheck(id, kind, result string) (*string, *string, error) {
	return r.saveResult(id, kind, result)
}

func (r *DBReplicationRepository) SaveStatus(id, kind, result string) (*string, *string, error) {
	return r.saveResult(id, kind, result)
}

func (r *DBReplicationRepository) CountRemoval(id string) (int, error) {
	if !isUUID(id) {
		return 0, dbreplication.ErrGroupNotFound
	}
	var n int
	err := r.db.GetContext(context.Background(), &n, `
		UPDATE db_replication_groups SET removal_done = removal_done + 1, updated_at = NOW()
		WHERE id = $1 RETURNING removal_done`, id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, dbreplication.ErrGroupNotFound
	}
	return n, err
}

func (r *DBReplicationRepository) Delete(id string) error {
	if !isUUID(id) {
		return nil
	}
	_, err := r.db.ExecContext(context.Background(), `DELETE FROM db_replication_groups WHERE id = $1`, id)
	return err
}

func (r *DBReplicationRepository) AddJob(jobID, groupID, endpointID, kind string) error {
	var endpoint any
	if endpointID != "" {
		endpoint = endpointID
	}
	_, err := r.db.ExecContext(context.Background(),
		`INSERT INTO db_replication_jobs (job_id, group_id, endpoint_id, kind) VALUES ($1, $2, $3, $4)`,
		jobID, groupID, endpoint, kind)
	return err
}

func (r *DBReplicationRepository) FindJob(jobID string) (dbreplication.JobRef, error) {
	if !isUUID(jobID) {
		return dbreplication.JobRef{}, dbreplication.ErrGroupNotFound
	}
	var row struct {
		GroupID    string         `db:"group_id"`
		Kind       string         `db:"kind"`
		EndpointID sql.NullString `db:"endpoint_id"`
	}
	err := r.db.GetContext(context.Background(), &row,
		`SELECT group_id, kind, endpoint_id FROM db_replication_jobs WHERE job_id = $1`, jobID)
	if errors.Is(err, sql.ErrNoRows) {
		return dbreplication.JobRef{}, dbreplication.ErrGroupNotFound
	}
	if err != nil {
		return dbreplication.JobRef{}, err
	}
	return dbreplication.JobRef{GroupID: row.GroupID, Kind: row.Kind, EndpointID: row.EndpointID.String}, nil
}

const dbEndpointColumns = `id, group_id, node_id, alias, networks, publish_port, status, target, paused,
	last_job_id, error, failed_job_id, created_at, updated_at`

type dbEndpointRow struct {
	dbreplication.Endpoint
	Networks pq.StringArray `db:"networks"`
}

func (r dbEndpointRow) toDomain() *dbreplication.Endpoint {
	e := r.Endpoint
	e.Networks = []string(r.Networks)
	if e.Networks == nil {
		e.Networks = []string{}
	}
	return &e
}

func (r *DBReplicationRepository) CreateEndpoint(e *dbreplication.Endpoint) (*dbreplication.Endpoint, error) {
	var row dbEndpointRow
	err := r.db.GetContext(context.Background(), &row, `
		INSERT INTO db_replication_endpoints (group_id, node_id, alias, networks, publish_port)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING `+dbEndpointColumns,
		e.GroupID, e.NodeID, e.Alias, networksArray(e.Networks), e.PublishPort)
	var pqErr *pq.Error
	if errors.As(err, &pqErr) && pqErr.Code == "23505" {
		return nil, dbreplication.ErrEndpointExists
	}
	if err != nil {
		return nil, err
	}
	return row.toDomain(), nil
}

func (r *DBReplicationRepository) GetEndpoint(id string) (*dbreplication.Endpoint, error) {
	if !isUUID(id) {
		return nil, dbreplication.ErrEndpointNotFound
	}
	var row dbEndpointRow
	err := r.db.GetContext(context.Background(), &row,
		`SELECT `+dbEndpointColumns+` FROM db_replication_endpoints WHERE id = $1`, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, dbreplication.ErrEndpointNotFound
	}
	if err != nil {
		return nil, err
	}
	return row.toDomain(), nil
}

func (r *DBReplicationRepository) ListEndpoints(groupID string) ([]*dbreplication.Endpoint, error) {
	out := []*dbreplication.Endpoint{}
	if !isUUID(groupID) {
		return out, nil
	}
	var rows []dbEndpointRow
	if err := r.db.SelectContext(context.Background(), &rows,
		`SELECT `+dbEndpointColumns+` FROM db_replication_endpoints WHERE group_id = $1 ORDER BY created_at`, groupID); err != nil {
		return nil, err
	}
	for _, row := range rows {
		out = append(out, row.toDomain())
	}
	return out, nil
}

func (r *DBReplicationRepository) UpdateEndpointSpec(id string, networks []string, publishPort *string) error {
	if !isUUID(id) {
		return dbreplication.ErrEndpointNotFound
	}
	_, err := r.db.ExecContext(context.Background(), `
		UPDATE db_replication_endpoints SET networks = $2, publish_port = $3, updated_at = NOW() WHERE id = $1`,
		id, networksArray(networks), publishPort)
	return err
}

func (r *DBReplicationRepository) EndpointApplying(id, jobID string) error {
	_, err := r.db.ExecContext(context.Background(), `
		UPDATE db_replication_endpoints SET status = 'applying', last_job_id = $2, updated_at = NOW() WHERE id = $1`,
		id, jobID)
	return err
}

func (r *DBReplicationRepository) EndpointApplied(id, jobID string, target *string, paused bool) (bool, error) {
	res, err := r.db.ExecContext(context.Background(), `
		UPDATE db_replication_endpoints SET status = 'ready', target = $3, paused = $4, error = NULL,
			failed_job_id = NULL, updated_at = NOW()
		WHERE id = $1 AND last_job_id = $2`, id, jobID, target, paused)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (r *DBReplicationRepository) EndpointFailed(id, jobID, msg string) (bool, error) {
	res, err := r.db.ExecContext(context.Background(), `
		UPDATE db_replication_endpoints SET status = 'failed', error = $3, failed_job_id = $2, updated_at = NOW()
		WHERE id = $1 AND last_job_id = $2`, id, jobID, msg)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// networksArray stores no networks as an empty array: the column is NOT NULL.
func networksArray(n []string) pq.StringArray {
	if n == nil {
		return pq.StringArray{}
	}
	return pq.StringArray(n)
}

func (r *DBReplicationRepository) DeleteEndpoint(id string) error {
	if !isUUID(id) {
		return nil
	}
	_, err := r.db.ExecContext(context.Background(), `DELETE FROM db_replication_endpoints WHERE id = $1`, id)
	return err
}

func nullString(s sql.NullString) *string {
	if !s.Valid {
		return nil
	}
	return &s.String
}
