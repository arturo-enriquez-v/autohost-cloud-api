// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
)

// OAuthRepository stores OAuth clients and codes; grants are api_tokens rows with oauth_client_id set.
type OAuthRepository struct {
	db *sqlx.DB
}

func NewOAuthRepository(db *sqlx.DB) *OAuthRepository {
	return &OAuthRepository{db: db}
}

type oauthClientRow struct {
	ID           string         `db:"id"`
	ClientName   string         `db:"client_name"`
	RedirectURIs pq.StringArray `db:"redirect_uris"`
	CreatedAt    time.Time      `db:"created_at"`
}

func (row *oauthClientRow) toDomain() *identity.OAuthClient {
	return &identity.OAuthClient{ID: row.ID, ClientName: row.ClientName, RedirectURIs: []string(row.RedirectURIs), CreatedAt: row.CreatedAt}
}

func (r *OAuthRepository) CreateClient(ctx context.Context, c *identity.OAuthClient) (*identity.OAuthClient, error) {
	var out oauthClientRow
	err := r.db.QueryRowxContext(ctx, `
		INSERT INTO oauth_clients (id, client_name, redirect_uris) VALUES ($1, $2, $3)
		RETURNING id, client_name, redirect_uris, created_at`,
		c.ID, c.ClientName, pq.StringArray(c.RedirectURIs),
	).StructScan(&out)
	if err != nil {
		return nil, fmt.Errorf("create oauth client: %w", err)
	}
	return out.toDomain(), nil
}

func (r *OAuthRepository) GetClient(ctx context.Context, id string) (*identity.OAuthClient, error) {
	var out oauthClientRow
	err := r.db.GetContext(ctx, &out, `SELECT id, client_name, redirect_uris, created_at FROM oauth_clients WHERE id = $1`, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, identity.ErrOAuthClientNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get oauth client: %w", err)
	}
	return out.toDomain(), nil
}

func (r *OAuthRepository) CreateCode(ctx context.Context, c *identity.OAuthAuthorizationCode) error {
	// Unused codes are only useful for OAuthCodeTTL; clear the expired ones as new ones arrive.
	if _, err := r.db.ExecContext(ctx, `DELETE FROM oauth_authorization_codes WHERE expires_at < NOW()`); err != nil {
		return fmt.Errorf("delete expired oauth codes: %w", err)
	}
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO oauth_authorization_codes
			(code_hash, client_id, user_id, redirect_uri, code_challenge, scope, permissions, resource, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		c.CodeHash, c.ClientID, c.UserID, c.RedirectURI, c.CodeChallenge, c.Scope,
		pq.StringArray(nonNilStrings(c.Permissions)), c.Resource, c.ExpiresAt)
	if err != nil {
		return fmt.Errorf("create oauth code: %w", err)
	}
	return nil
}

func (r *OAuthRepository) ConsumeCode(ctx context.Context, codeHash string) (*identity.OAuthAuthorizationCode, error) {
	var row struct {
		CodeHash      string         `db:"code_hash"`
		ClientID      string         `db:"client_id"`
		UserID        string         `db:"user_id"`
		RedirectURI   string         `db:"redirect_uri"`
		CodeChallenge string         `db:"code_challenge"`
		Scope         string         `db:"scope"`
		Permissions   pq.StringArray `db:"permissions"`
		Resource      string         `db:"resource"`
		ExpiresAt     time.Time      `db:"expires_at"`
	}
	err := r.db.QueryRowxContext(ctx, `
		DELETE FROM oauth_authorization_codes WHERE code_hash = $1
		RETURNING code_hash, client_id, user_id, redirect_uri, code_challenge, scope, permissions, resource, expires_at`,
		codeHash).StructScan(&row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, identity.ErrOAuthCodeNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("consume oauth code: %w", err)
	}
	return &identity.OAuthAuthorizationCode{
		CodeHash: row.CodeHash, ClientID: row.ClientID, UserID: row.UserID, RedirectURI: row.RedirectURI,
		CodeChallenge: row.CodeChallenge, Scope: row.Scope, Permissions: []string(row.Permissions),
		Resource: row.Resource, ExpiresAt: row.ExpiresAt,
	}, nil
}

func (r *OAuthRepository) CreateGrant(ctx context.Context, t *identity.APIToken) (*identity.APIToken, error) {
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("create oauth grant: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `
		UPDATE api_tokens SET revoked_at = NOW()
		WHERE user_id = $1 AND oauth_client_id = $2 AND revoked_at IS NULL`, t.UserID, t.OAuthClientID); err != nil {
		return nil, fmt.Errorf("revoke previous oauth grants: %w", err)
	}
	var out apiTokenRow
	err = tx.QueryRowxContext(ctx, `
		INSERT INTO api_tokens (user_id, name, token_hash, token_prefix, scope, permissions, expires_at,
			oauth_client_id, refresh_token_hash, refresh_expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		RETURNING `+apiTokenColumns,
		t.UserID, t.Name, t.TokenHash, t.TokenPrefix, t.Scope, pq.StringArray(nonNilStrings(t.Permissions)), t.ExpiresAt,
		t.OAuthClientID, t.RefreshTokenHash, t.RefreshExpiresAt,
	).StructScan(&out)
	if err != nil {
		return nil, fmt.Errorf("create oauth grant: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("create oauth grant: %w", err)
	}
	return out.toDomain(), nil
}

func (r *OAuthRepository) GetGrantByRefreshHash(ctx context.Context, refreshHash string) (*identity.APIToken, error) {
	var out apiTokenRow
	err := r.db.GetContext(ctx, &out, `
		SELECT `+apiTokenColumns+` FROM api_tokens
		WHERE refresh_token_hash = $1 AND oauth_client_id IS NOT NULL`, refreshHash)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, identity.ErrOAuthGrantNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get oauth grant: %w", err)
	}
	return out.toDomain(), nil
}

func (r *OAuthRepository) RotateGrant(ctx context.Context, id, oldRefreshHash string, next *identity.APIToken) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE api_tokens
		SET token_hash = $3, token_prefix = $4, expires_at = $5, refresh_token_hash = $6, refresh_expires_at = $7
		WHERE id = $1 AND refresh_token_hash = $2 AND revoked_at IS NULL`,
		id, oldRefreshHash, next.TokenHash, next.TokenPrefix, next.ExpiresAt, next.RefreshTokenHash, next.RefreshExpiresAt)
	if err != nil {
		return fmt.Errorf("rotate oauth grant: %w", err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return identity.ErrOAuthGrantNotFound
	}
	return nil
}

func (r *OAuthRepository) RevokeGrantByHash(ctx context.Context, clientID, tokenHash string) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE api_tokens SET revoked_at = NOW()
		WHERE oauth_client_id = $1 AND (token_hash = $2 OR refresh_token_hash = $2) AND revoked_at IS NULL`,
		clientID, tokenHash)
	if err != nil {
		return fmt.Errorf("revoke oauth grant: %w", err)
	}
	return nil
}
