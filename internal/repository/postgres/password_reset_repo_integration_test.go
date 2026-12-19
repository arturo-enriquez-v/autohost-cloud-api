// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package postgres

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"
	_ "github.com/lib/pq"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
)

// TestPasswordResetRepository runs against a real Postgres (AUTOHOST_DB_INTEGRATION=1 + DATABASE_URL) with a
// throwaway user that is deleted afterwards (cascading to its tokens).
func TestPasswordResetRepository(t *testing.T) {
	if os.Getenv("AUTOHOST_DB_INTEGRATION") != "1" || os.Getenv("DATABASE_URL") == "" {
		t.Skip("set AUTOHOST_DB_INTEGRATION=1 and DATABASE_URL to run")
	}
	db, err := sqlx.Connect("postgres", os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var userID string
	if err := db.Get(&userID, `INSERT INTO users (email, name, password_hash) VALUES ('password-reset-repo@autohost.invalid', 'test', 'old') RETURNING id`); err != nil {
		t.Fatal(err)
	}
	defer db.Exec(`DELETE FROM users WHERE id = $1`, userID)
	if _, err := db.Exec(`INSERT INTO refresh_tokens (user_id, token_hash) VALUES ($1, 'session-1'), ($1, 'session-2')`, userID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO email_verification_tokens (token_hash, user_id, expires_at) VALUES ('verify-1', $1, now() + interval '1 day')`, userID); err != nil {
		t.Fatal(err)
	}
	repo := NewPasswordResetRepository(db)

	now := time.Now()
	if _, ok, err := repo.LastResetSentAt(userID); err != nil || ok {
		t.Fatalf("LastResetSentAt with no token: ok=%v err=%v", ok, err)
	}
	if err := repo.ReplaceResetToken(userID, "reset-1", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := repo.ReplaceResetToken(userID, "reset-2", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := repo.LastResetSentAt(userID); !ok {
		t.Fatal("no pending link after ReplaceResetToken")
	}
	if _, err := repo.ConsumeResetToken("reset-1", now); !errors.Is(err, identity.ErrInvalidResetToken) {
		t.Fatalf("replaced link consumed: %v", err)
	}
	if _, err := repo.ConsumeResetToken("reset-2", now.Add(2*time.Hour)); !errors.Is(err, identity.ErrInvalidResetToken) {
		t.Fatalf("expired link consumed: %v", err)
	}
	if got, err := repo.ConsumeResetToken("reset-2", now); err != nil || got != userID {
		t.Fatalf("consume = %q, %v", got, err)
	}

	repo.ReplaceResetToken(userID, "reset-3", now.Add(time.Hour))
	if err := repo.ResetPassword(userID, "new-hash"); err != nil {
		t.Fatal(err)
	}
	var row struct {
		Hash     string `db:"password_hash"`
		Verified bool   `db:"verified"`
	}
	db.Get(&row, `SELECT password_hash, email_verified_at IS NOT NULL AS verified FROM users WHERE id = $1`, userID)
	if row.Hash != "new-hash" || !row.Verified {
		t.Fatalf("after reset: %+v", row)
	}
	var live, links int
	db.Get(&live, `SELECT count(*) FROM refresh_tokens WHERE user_id = $1 AND revoked_at IS NULL`, userID)
	db.Get(&links, `SELECT (SELECT count(*) FROM password_reset_tokens WHERE user_id = $1) + (SELECT count(*) FROM email_verification_tokens WHERE user_id = $1)`, userID)
	if live != 0 || links != 0 {
		t.Fatalf("after reset: %d live sessions, %d pending links", live, links)
	}
}
