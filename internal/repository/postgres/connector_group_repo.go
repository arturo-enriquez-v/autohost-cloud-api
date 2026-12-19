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
	"github.com/lib/pq"

	"github.com/arturo/autohost-cloud-api/internal/core/connectors"
)

// ConnectorGroupRepository implements connectors.GroupRepository.
type ConnectorGroupRepository struct {
	db *sqlx.DB
}

func NewConnectorGroupRepository(db *sqlx.DB) *ConnectorGroupRepository {
	return &ConnectorGroupRepository{db: db}
}

const connectorGroupColumns = `id, owner_id, name, description, base_url, headers, auth, secret_ciphertext,
	created_at, updated_at`

type connectorGroupRow struct {
	ID               string    `db:"id"`
	OwnerID          string    `db:"owner_id"`
	Name             string    `db:"name"`
	Description      string    `db:"description"`
	BaseURL          string    `db:"base_url"`
	Headers          []byte    `db:"headers"`
	Auth             []byte    `db:"auth"`
	SecretCiphertext string    `db:"secret_ciphertext"`
	CreatedAt        time.Time `db:"created_at"`
	UpdatedAt        time.Time `db:"updated_at"`
}

func (r connectorGroupRow) toDomain() (*connectors.Group, error) {
	g := &connectors.Group{
		ID: r.ID, OwnerID: r.OwnerID,
		GroupDefinition: connectors.GroupDefinition{
			Name: r.Name, Description: r.Description, BaseURL: r.BaseURL,
		},
		SecretCiphertext: r.SecretCiphertext,
		HasSecret:        r.SecretCiphertext != "",
		CreatedAt:        r.CreatedAt,
		UpdatedAt:        r.UpdatedAt,
	}
	if len(r.Headers) > 0 {
		if err := json.Unmarshal(r.Headers, &g.Headers); err != nil {
			return nil, err
		}
	}
	if len(r.Auth) > 0 {
		if err := json.Unmarshal(r.Auth, &g.Auth); err != nil {
			return nil, err
		}
	}
	g.Normalize()
	return g, nil
}

func mapGroupErr(err error) error {
	var pqErr *pq.Error
	if errors.As(err, &pqErr) && pqErr.Code == "23505" {
		return connectors.ErrGroupExists
	}
	if errors.Is(err, sql.ErrNoRows) {
		return connectors.ErrGroupNotFound
	}
	return err
}

func (r *ConnectorGroupRepository) list(ctx context.Context, query string, args ...any) ([]*connectors.Group, error) {
	var rows []connectorGroupRow
	if err := r.db.SelectContext(ctx, &rows, query, args...); err != nil {
		return nil, err
	}
	out := make([]*connectors.Group, 0, len(rows))
	for _, row := range rows {
		g, err := row.toDomain()
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, nil
}

func (r *ConnectorGroupRepository) ListGroups(ctx context.Context, ownerID string) ([]*connectors.Group, error) {
	return r.list(ctx, `SELECT `+connectorGroupColumns+` FROM connector_groups WHERE owner_id = $1 ORDER BY name`, ownerID)
}

func (r *ConnectorGroupRepository) ListAllGroups(ctx context.Context) ([]*connectors.Group, error) {
	return r.list(ctx, `SELECT `+connectorGroupColumns+` FROM connector_groups ORDER BY name`)
}

func (r *ConnectorGroupRepository) GetGroup(ctx context.Context, id string) (*connectors.Group, error) {
	var row connectorGroupRow
	if err := r.db.GetContext(ctx, &row, `SELECT `+connectorGroupColumns+` FROM connector_groups WHERE id = $1`, id); err != nil {
		return nil, mapGroupErr(err)
	}
	return row.toDomain()
}

func (r *ConnectorGroupRepository) CreateGroup(ctx context.Context, g *connectors.Group) (*connectors.Group, error) {
	headers, auth, err := marshalGroup(g)
	if err != nil {
		return nil, err
	}
	var row connectorGroupRow
	err = r.db.GetContext(ctx, &row, `
		INSERT INTO connector_groups (id, owner_id, name, description, base_url, headers, auth, secret_ciphertext)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING `+connectorGroupColumns,
		g.ID, g.OwnerID, g.Name, g.Description, g.BaseURL, headers, auth, g.SecretCiphertext)
	if err != nil {
		return nil, mapGroupErr(err)
	}
	return row.toDomain()
}

func (r *ConnectorGroupRepository) UpdateGroup(ctx context.Context, g *connectors.Group) (*connectors.Group, error) {
	headers, auth, err := marshalGroup(g)
	if err != nil {
		return nil, err
	}
	var row connectorGroupRow
	err = r.db.GetContext(ctx, &row, `
		UPDATE connector_groups SET name = $2, description = $3, base_url = $4, headers = $5, auth = $6,
			secret_ciphertext = $7, updated_at = NOW()
		WHERE id = $1
		RETURNING `+connectorGroupColumns,
		g.ID, g.Name, g.Description, g.BaseURL, headers, auth, g.SecretCiphertext)
	if err != nil {
		return nil, mapGroupErr(err)
	}
	return row.toDomain()
}

func (r *ConnectorGroupRepository) DeleteGroup(ctx context.Context, id string) error {
	res, err := r.db.ExecContext(ctx, `DELETE FROM connector_groups WHERE id = $1`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return connectors.ErrGroupNotFound
	}
	return nil
}

func marshalGroup(g *connectors.Group) (headers, auth []byte, err error) {
	if headers, err = json.Marshal(g.Headers); err != nil {
		return nil, nil, err
	}
	auth, err = json.Marshal(g.Auth)
	return headers, auth, err
}
