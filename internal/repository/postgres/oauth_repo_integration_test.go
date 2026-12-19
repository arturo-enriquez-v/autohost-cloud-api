// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package postgres

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jmoiron/sqlx"
	_ "github.com/lib/pq"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
)

// TestOAuthRepository runs the OAuth flow's SQL against a real Postgres (AUTOHOST_DB_INTEGRATION=1 +
// DATABASE_URL) with a throwaway user and client that are deleted afterwards.
func TestOAuthRepository(t *testing.T) {
	if os.Getenv("AUTOHOST_DB_INTEGRATION") != "1" || os.Getenv("DATABASE_URL") == "" {
		t.Skip("set AUTOHOST_DB_INTEGRATION=1 and DATABASE_URL to run")
	}
	db, err := sqlx.Connect("postgres", os.Getenv("DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()

	var userID string
	if err := db.Get(&userID, `INSERT INTO users (email, name) VALUES ('oauth-owner@autohost.invalid', 'test') RETURNING id`); err != nil {
		t.Fatal(err)
	}
	defer db.Exec(`DELETE FROM users WHERE id = $1`, userID)

	repo := NewOAuthRepository(db)
	tokens := NewAPITokenRepository(db)
	client, err := repo.CreateClient(ctx, &identity.OAuthClient{ID: "ahc_integration_test", ClientName: "Claude", RedirectURIs: []string{"https://claude.ai/cb"}})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Exec(`DELETE FROM oauth_clients WHERE id = $1`, client.ID)
	if got, err := repo.GetClient(ctx, client.ID); err != nil || got.RedirectURIs[0] != "https://claude.ai/cb" {
		t.Fatalf("GetClient = %+v, %v", got, err)
	}
	if _, err := repo.GetClient(ctx, "ahc_missing"); !errors.Is(err, identity.ErrOAuthClientNotFound) {
		t.Fatalf("GetClient(missing) = %v", err)
	}

	code := &identity.OAuthAuthorizationCode{
		CodeHash: "code-hash", ClientID: client.ID, UserID: userID, RedirectURI: "https://claude.ai/cb",
		CodeChallenge: "challenge", Scope: "custom", Permissions: []string{"node:read"}, ExpiresAt: time.Now().Add(time.Minute),
	}
	if err := repo.CreateCode(ctx, code); err != nil {
		t.Fatal(err)
	}
	got, err := repo.ConsumeCode(ctx, "code-hash")
	if err != nil || got.UserID != userID || got.Scope != "custom" || len(got.Permissions) != 1 {
		t.Fatalf("ConsumeCode = %+v, %v", got, err)
	}
	if _, err := repo.ConsumeCode(ctx, "code-hash"); !errors.Is(err, identity.ErrOAuthCodeNotFound) {
		t.Fatalf("a code must be consumed once: %v", err)
	}

	newGrant := func(access, refresh string) *identity.APIToken {
		exp := time.Now().Add(30 * 24 * time.Hour)
		return &identity.APIToken{
			UserID: userID, Name: "Claude", TokenHash: access, TokenPrefix: "ahp_12345678", Scope: "read",
			ExpiresAt: time.Now().Add(time.Hour), OAuthClientID: &client.ID, RefreshTokenHash: &refresh, RefreshExpiresAt: &exp,
		}
	}
	first, err := repo.CreateGrant(ctx, newGrant("access-1", "refresh-1"))
	if err != nil || first.OAuthClientID == nil || *first.OAuthClientID != client.ID {
		t.Fatalf("CreateGrant = %+v, %v", first, err)
	}
	if n, err := tokens.CountActiveByUser(ctx, userID); err != nil || n != 0 {
		t.Fatalf("CountActiveByUser = %d, %v; OAuth grants must not count", n, err)
	}
	second, err := repo.CreateGrant(ctx, newGrant("access-2", "refresh-2"))
	if err != nil {
		t.Fatal(err)
	}
	if old, _ := tokens.GetByHash(ctx, "access-1"); old == nil || old.RevokedAt == nil {
		t.Fatal("a new grant for the same client must revoke the previous one")
	}

	g, err := repo.GetGrantByRefreshHash(ctx, "refresh-2")
	if err != nil || g.ID != second.ID {
		t.Fatalf("GetGrantByRefreshHash = %+v, %v", g, err)
	}
	if err := repo.RotateGrant(ctx, g.ID, "refresh-2", newGrant("access-3", "refresh-3")); err != nil {
		t.Fatal(err)
	}
	if err := repo.RotateGrant(ctx, g.ID, "refresh-2", newGrant("access-4", "refresh-4")); !errors.Is(err, identity.ErrOAuthGrantNotFound) {
		t.Fatalf("rotating with a stale refresh token = %v, want ErrOAuthGrantNotFound", err)
	}
	if rotated, err := tokens.GetByHash(ctx, "access-3"); err != nil || rotated.ID != second.ID {
		t.Fatalf("rotated grant = %+v, %v", rotated, err)
	}

	if err := repo.RevokeGrantByHash(ctx, "ahc_other", "refresh-3"); err != nil {
		t.Fatal(err)
	}
	if still, _ := tokens.GetByHash(ctx, "access-3"); still.RevokedAt != nil {
		t.Fatal("another client must not revoke this grant")
	}
	if err := repo.RevokeGrantByHash(ctx, client.ID, "refresh-3"); err != nil {
		t.Fatal(err)
	}
	if revoked, _ := tokens.GetByHash(ctx, "access-3"); revoked.RevokedAt == nil {
		t.Fatal("RevokeGrantByHash with the refresh token must revoke the grant")
	}
}
