// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/jmoiron/sqlx"
)

// PasswordResetRepository stores pending password reset links (hashed) and applies resets.
type PasswordResetRepository struct {
	db *sqlx.DB
}

func NewPasswordResetRepository(db *sqlx.DB) *PasswordResetRepository {
	return &PasswordResetRepository{db: db}
}

func (r *PasswordResetRepository) ReplaceResetToken(userID, tokenHash string, expiresAt time.Time) error {
	ctx := context.Background()
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM password_reset_tokens WHERE user_id = $1`, userID); err != nil {
		return fmt.Errorf("password_reset.ReplaceResetToken: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO password_reset_tokens (token_hash, user_id, expires_at) VALUES ($1, $2, $3)`,
		tokenHash, userID, expiresAt); err != nil {
		return fmt.Errorf("password_reset.ReplaceResetToken: %w", err)
	}
	return tx.Commit()
}

func (r *PasswordResetRepository) LastResetSentAt(userID string) (time.Time, bool, error) {
	var at time.Time
	err := r.db.GetContext(context.Background(), &at,
		`SELECT created_at FROM password_reset_tokens WHERE user_id = $1 ORDER BY created_at DESC LIMIT 1`, userID)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("password_reset.LastResetSentAt: %w", err)
	}
	return at, true, nil
}

func (r *PasswordResetRepository) ConsumeResetToken(tokenHash string, now time.Time) (string, error) {
	var userID string
	err := r.db.GetContext(context.Background(), &userID, `
		DELETE FROM password_reset_tokens WHERE token_hash = $1 AND expires_at > $2
		RETURNING user_id`, tokenHash, now)
	if errors.Is(err, sql.ErrNoRows) {
		return "", identity.ErrInvalidResetToken
	}
	if err != nil {
		return "", fmt.Errorf("password_reset.ConsumeResetToken: %w", err)
	}
	return userID, nil
}

func (r *PasswordResetRepository) ResetPassword(userID, passwordHash string) error {
	ctx := context.Background()
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE users SET password_hash = $2, email_verified_at = COALESCE(email_verified_at, now()), updated_at = now()
		  WHERE id = $1`, []any{userID, passwordHash}},
		{`UPDATE refresh_tokens SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`, []any{userID}},
		{`DELETE FROM password_reset_tokens WHERE user_id = $1`, []any{userID}},
		{`DELETE FROM email_verification_tokens WHERE user_id = $1`, []any{userID}},
	} {
		if _, err := tx.ExecContext(ctx, q.sql, q.args...); err != nil {
			return fmt.Errorf("password_reset.ResetPassword: %w", err)
		}
	}
	return tx.Commit()
}
