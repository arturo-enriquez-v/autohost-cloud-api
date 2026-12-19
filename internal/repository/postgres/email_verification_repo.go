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

// EmailVerificationRepository stores verified addresses and pending verification links (hashed).
type EmailVerificationRepository struct {
	db *sqlx.DB
}

func NewEmailVerificationRepository(db *sqlx.DB) *EmailVerificationRepository {
	return &EmailVerificationRepository{db: db}
}

func (r *EmailVerificationRepository) IsEmailVerified(userID string) (bool, error) {
	var verified bool
	err := r.db.GetContext(context.Background(), &verified,
		`SELECT email_verified_at IS NOT NULL FROM users WHERE id = $1`, userID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("email_verification.IsEmailVerified: %w", err)
	}
	return verified, nil
}

func (r *EmailVerificationRepository) MarkEmailVerified(userID string) error {
	ctx := context.Background()
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`UPDATE users SET email_verified_at = COALESCE(email_verified_at, now()) WHERE id = $1`, userID); err != nil {
		return fmt.Errorf("email_verification.MarkEmailVerified: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM email_verification_tokens WHERE user_id = $1`, userID); err != nil {
		return fmt.Errorf("email_verification.MarkEmailVerified: %w", err)
	}
	return tx.Commit()
}

func (r *EmailVerificationRepository) ReplaceVerificationToken(userID, tokenHash string, expiresAt time.Time) error {
	ctx := context.Background()
	tx, err := r.db.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM email_verification_tokens WHERE user_id = $1`, userID); err != nil {
		return fmt.Errorf("email_verification.ReplaceVerificationToken: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO email_verification_tokens (token_hash, user_id, expires_at) VALUES ($1, $2, $3)`,
		tokenHash, userID, expiresAt); err != nil {
		return fmt.Errorf("email_verification.ReplaceVerificationToken: %w", err)
	}
	return tx.Commit()
}

func (r *EmailVerificationRepository) ConsumeVerificationToken(tokenHash string, now time.Time) (string, error) {
	var userID string
	err := r.db.GetContext(context.Background(), &userID, `
		DELETE FROM email_verification_tokens WHERE token_hash = $1 AND expires_at > $2
		RETURNING user_id`, tokenHash, now)
	if errors.Is(err, sql.ErrNoRows) {
		return "", identity.ErrInvalidVerificationToken
	}
	if err != nil {
		return "", fmt.Errorf("email_verification.ConsumeVerificationToken: %w", err)
	}
	return userID, nil
}

func (r *EmailVerificationRepository) LastVerificationSentAt(userID string) (time.Time, bool, error) {
	var at time.Time
	err := r.db.GetContext(context.Background(), &at,
		`SELECT created_at FROM email_verification_tokens WHERE user_id = $1 ORDER BY created_at DESC LIMIT 1`, userID)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("email_verification.LastVerificationSentAt: %w", err)
	}
	return at, true, nil
}

func (r *EmailVerificationRepository) ClearPassword(userID string) error {
	if _, err := r.db.ExecContext(context.Background(),
		`UPDATE users SET password_hash = NULL, updated_at = now() WHERE id = $1`, userID); err != nil {
		return fmt.Errorf("email_verification.ClearPassword: %w", err)
	}
	return nil
}

func (r *EmailVerificationRepository) ResetUnverifiedAccount(userID, name, passwordHash string) error {
	if _, err := r.db.ExecContext(context.Background(), `
		UPDATE users SET name = NULLIF($2, ''), password_hash = $3, updated_at = now()
		WHERE id = $1 AND email_verified_at IS NULL`, userID, name, passwordHash); err != nil {
		return fmt.Errorf("email_verification.ResetUnverifiedAccount: %w", err)
	}
	return nil
}
