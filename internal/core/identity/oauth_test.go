// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package identity

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"
)

// fakeOAuthRepo keeps grants in a fakeAPITokenRepo, so API token authentication sees them as the real
// repositories (one table) do.
type fakeOAuthRepo struct {
	tokens  *fakeAPITokenRepo
	clients map[string]*OAuthClient
	codes   map[string]*OAuthAuthorizationCode
}

func (r *fakeOAuthRepo) CreateClient(_ context.Context, c *OAuthClient) (*OAuthClient, error) {
	cp := *c
	cp.CreatedAt = time.Now()
	r.clients[c.ID] = &cp
	return &cp, nil
}

func (r *fakeOAuthRepo) GetClient(_ context.Context, id string) (*OAuthClient, error) {
	c, ok := r.clients[id]
	if !ok {
		return nil, ErrOAuthClientNotFound
	}
	return c, nil
}

func (r *fakeOAuthRepo) CreateCode(_ context.Context, c *OAuthAuthorizationCode) error {
	r.codes[c.CodeHash] = c
	return nil
}

func (r *fakeOAuthRepo) ConsumeCode(_ context.Context, h string) (*OAuthAuthorizationCode, error) {
	c, ok := r.codes[h]
	if !ok {
		return nil, ErrOAuthCodeNotFound
	}
	delete(r.codes, h)
	return c, nil
}

func (r *fakeOAuthRepo) CreateGrant(ctx context.Context, t *APIToken) (*APIToken, error) {
	now := time.Now()
	for _, old := range r.tokens.tokens {
		if old.UserID == t.UserID && old.OAuthClientID != nil && *old.OAuthClientID == *t.OAuthClientID && old.RevokedAt == nil {
			old.RevokedAt = &now
		}
	}
	return r.tokens.Create(ctx, t)
}

func (r *fakeOAuthRepo) GetGrantByRefreshHash(_ context.Context, h string) (*APIToken, error) {
	for _, t := range r.tokens.tokens {
		if t.RefreshTokenHash != nil && *t.RefreshTokenHash == h {
			c := *t
			return &c, nil
		}
	}
	return nil, ErrOAuthGrantNotFound
}

func (r *fakeOAuthRepo) RotateGrant(_ context.Context, id, oldHash string, next *APIToken) error {
	t, ok := r.tokens.tokens[id]
	if !ok || t.RevokedAt != nil || t.RefreshTokenHash == nil || *t.RefreshTokenHash != oldHash {
		return ErrOAuthGrantNotFound
	}
	t.TokenHash, t.TokenPrefix, t.ExpiresAt = next.TokenHash, next.TokenPrefix, next.ExpiresAt
	t.RefreshTokenHash, t.RefreshExpiresAt = next.RefreshTokenHash, next.RefreshExpiresAt
	return nil
}

func (r *fakeOAuthRepo) RevokeGrantByHash(_ context.Context, clientID, h string) error {
	now := time.Now()
	for _, t := range r.tokens.tokens {
		if t.OAuthClientID != nil && *t.OAuthClientID == clientID && (t.TokenHash == h || (t.RefreshTokenHash != nil && *t.RefreshTokenHash == h)) {
			t.RevokedAt = &now
		}
	}
	return nil
}

type oauthTestEnv struct {
	oauth  *OAuthService
	tokens *APITokenService
	repo   *fakeOAuthRepo
	client *OAuthClient
}

func newOAuthTestEnv(t *testing.T) *oauthTestEnv {
	t.Helper()
	users := fakeUserLookup{
		"u1": {ID: "u1", Email: "a@x", Role: RoleMember, IsActive: true},
		"u2": {ID: "u2", Email: "b@x", Role: RoleMember, IsActive: false},
	}
	tokenRepo := newFakeAPITokenRepo()
	repo := &fakeOAuthRepo{tokens: tokenRepo, clients: map[string]*OAuthClient{}, codes: map[string]*OAuthAuthorizationCode{}}
	env := &oauthTestEnv{
		oauth:  &OAuthService{repo: repo, users: users, now: time.Now},
		tokens: &APITokenService{repo: tokenRepo, users: users, now: time.Now},
		repo:   repo,
	}
	c, err := env.oauth.RegisterClient(context.Background(), OAuthClientRegistration{
		ClientName:   "Claude",
		RedirectURIs: []string{"https://claude.ai/api/mcp/auth_callback", "http://127.0.0.1:33418/callback"},
	})
	if err != nil {
		t.Fatal(err)
	}
	env.client = c
	return env
}

const testVerifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"

func testChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (env *oauthTestEnv) request() OAuthAuthorizeRequest {
	return OAuthAuthorizeRequest{
		ClientID:            env.client.ID,
		RedirectURI:         "https://claude.ai/api/mcp/auth_callback",
		ResponseType:        "code",
		CodeChallenge:       testChallenge(testVerifier),
		CodeChallengeMethod: "S256",
		State:               "xyz",
	}
}

func (env *oauthTestEnv) authorize(t *testing.T, userID, scope string, perms []string) string {
	t.Helper()
	code, err := env.oauth.Authorize(context.Background(), userID, env.request(), scope, perms)
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func TestOAuthRegisterClientValidatesMetadata(t *testing.T) {
	env := newOAuthTestEnv(t)
	ctx := context.Background()
	cases := map[string]struct {
		in   OAuthClientRegistration
		want error
	}{
		"no redirect":         {OAuthClientRegistration{}, ErrOAuthInvalidRedirectURI},
		"plain http":          {OAuthClientRegistration{RedirectURIs: []string{"http://evil.example/cb"}}, ErrOAuthInvalidRedirectURI},
		"custom scheme":       {OAuthClientRegistration{RedirectURIs: []string{"javascript://x/alert(1)"}}, ErrOAuthInvalidRedirectURI},
		"fragment":            {OAuthClientRegistration{RedirectURIs: []string{"https://a.example/cb#x"}}, ErrOAuthInvalidRedirectURI},
		"userinfo":            {OAuthClientRegistration{RedirectURIs: []string{"https://u:p@a.example/cb"}}, ErrOAuthInvalidRedirectURI},
		"confidential client": {OAuthClientRegistration{RedirectURIs: []string{"https://a.example/cb"}, TokenEndpointAuthMethod: "client_secret_basic"}, ErrOAuthInvalidClientMetadata},
		"implicit grant":      {OAuthClientRegistration{RedirectURIs: []string{"https://a.example/cb"}, GrantTypes: []string{"implicit"}}, ErrOAuthInvalidClientMetadata},
		"token response":      {OAuthClientRegistration{RedirectURIs: []string{"https://a.example/cb"}, ResponseTypes: []string{"token"}}, ErrOAuthInvalidClientMetadata},
		"long name":           {OAuthClientRegistration{RedirectURIs: []string{"https://a.example/cb"}, ClientName: strings.Repeat("x", 101)}, ErrOAuthInvalidClientMetadata},
	}
	for name, tc := range cases {
		if _, err := env.oauth.RegisterClient(ctx, tc.in); !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, want %v", name, err, tc.want)
		}
	}
	c, err := env.oauth.RegisterClient(ctx, OAuthClientRegistration{RedirectURIs: []string{"http://localhost:5000/cb"}})
	if err != nil || !strings.HasPrefix(c.ID, OAuthClientIDPrefix) || c.ClientName != "MCP client" {
		t.Fatalf("loopback client = %+v, %v", c, err)
	}
}

func TestOAuthValidateAuthorizeRequest(t *testing.T) {
	env := newOAuthTestEnv(t)
	ctx := context.Background()
	mod := func(f func(*OAuthAuthorizeRequest)) OAuthAuthorizeRequest {
		r := env.request()
		f(&r)
		return r
	}
	cases := map[string]struct {
		req  OAuthAuthorizeRequest
		want error
	}{
		"unknown client":    {mod(func(r *OAuthAuthorizeRequest) { r.ClientID = "ahc_nope" }), ErrOAuthClientNotFound},
		"other redirect":    {mod(func(r *OAuthAuthorizeRequest) { r.RedirectURI = "https://evil.example/cb" }), ErrOAuthRedirectURIMismatch},
		"prefix redirect":   {mod(func(r *OAuthAuthorizeRequest) { r.RedirectURI += "/../x" }), ErrOAuthRedirectURIMismatch},
		"loopback path":     {mod(func(r *OAuthAuthorizeRequest) { r.RedirectURI = "http://127.0.0.1:9999/other" }), ErrOAuthRedirectURIMismatch},
		"token flow":        {mod(func(r *OAuthAuthorizeRequest) { r.ResponseType = "token" }), ErrOAuthInvalidRequest},
		"plain PKCE":        {mod(func(r *OAuthAuthorizeRequest) { r.CodeChallengeMethod = "plain" }), ErrOAuthInvalidRequest},
		"no PKCE":           {mod(func(r *OAuthAuthorizeRequest) { r.CodeChallenge = "" }), ErrOAuthInvalidRequest},
		"loopback any port": {mod(func(r *OAuthAuthorizeRequest) { r.RedirectURI = "http://127.0.0.1:9999/callback" }), nil},
	}
	for name, tc := range cases {
		if _, err := env.oauth.ValidateAuthorizeRequest(ctx, tc.req); !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, want %v", name, err, tc.want)
		}
	}
}

func TestOAuthAuthorizeValidatesScope(t *testing.T) {
	env := newOAuthTestEnv(t)
	ctx := context.Background()
	if _, err := env.oauth.Authorize(ctx, "u1", env.request(), "admin", nil); !errors.Is(err, ErrAPITokenInvalidScope) {
		t.Fatalf("got %v, want ErrAPITokenInvalidScope", err)
	}
	if _, err := env.oauth.Authorize(ctx, "u1", env.request(), "custom", []string{"*"}); !errors.Is(err, ErrAPITokenInvalidPermission) {
		t.Fatalf("got %v, want ErrAPITokenInvalidPermission", err)
	}
	if len(env.repo.codes) != 0 {
		t.Fatal("no code may be stored for a rejected consent")
	}
}

// The full flow: the access token is an API token with the approved scope, refresh rotates both tokens
// and the old ones stop working.
func TestOAuthCodeExchangeAndRefresh(t *testing.T) {
	env := newOAuthTestEnv(t)
	ctx := context.Background()
	code := env.authorize(t, "u1", "custom", []string{"files:write"})
	for h := range env.repo.codes {
		if strings.Contains(h, code) || h != HashAPIToken(code) {
			t.Fatal("only the code's hash may be stored")
		}
	}

	pair, err := env.oauth.ExchangeCode(ctx, env.client.ID, code, "https://claude.ai/api/mcp/auth_callback", testVerifier, "")
	if err != nil {
		t.Fatal(err)
	}
	if pair.TokenType != "Bearer" || pair.ExpiresIn != 3600 || pair.Scope != "custom" ||
		!strings.HasPrefix(pair.AccessToken, APITokenPrefix) || !strings.HasPrefix(pair.RefreshToken, OAuthRefreshTokenPrefix) {
		t.Fatalf("unexpected token response %+v", pair)
	}
	p, err := env.tokens.Authenticate(ctx, pair.AccessToken)
	if err != nil {
		t.Fatalf("the access token must authenticate as an API token: %v", err)
	}
	if p.User.ID != "u1" || p.Scope != "custom" || !strings.Contains(strings.Join(p.Permissions, ","), "files:write") {
		t.Fatalf("unexpected principal %+v", p)
	}
	if list, _ := env.tokens.List(ctx, "u1"); len(list) != 1 || list[0].Name != "Claude" || list[0].OAuthClientID == nil {
		t.Fatalf("the grant must be listed under the client's name: %+v", list)
	}

	if _, err := env.oauth.ExchangeCode(ctx, env.client.ID, code, "https://claude.ai/api/mcp/auth_callback", testVerifier, ""); !errors.Is(err, ErrOAuthInvalidGrant) {
		t.Fatalf("a code must work once: %v", err)
	}

	renewed, err := env.oauth.Refresh(ctx, env.client.ID, pair.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	if renewed.AccessToken == pair.AccessToken || renewed.RefreshToken == pair.RefreshToken || renewed.Scope != "custom" {
		t.Fatalf("refresh must rotate both tokens: %+v", renewed)
	}
	if _, err := env.tokens.Authenticate(ctx, pair.AccessToken); !errors.Is(err, ErrAPITokenInvalid) {
		t.Fatalf("the old access token must stop working: %v", err)
	}
	if _, err := env.oauth.Refresh(ctx, env.client.ID, pair.RefreshToken); !errors.Is(err, ErrOAuthInvalidGrant) {
		t.Fatalf("the old refresh token must stop working: %v", err)
	}
	if _, err := env.tokens.Authenticate(ctx, renewed.AccessToken); err != nil {
		t.Fatalf("the new access token must work: %v", err)
	}
}

func TestOAuthCodeExchangeRejectsMismatches(t *testing.T) {
	env := newOAuthTestEnv(t)
	ctx := context.Background()
	other, err := env.oauth.RegisterClient(ctx, OAuthClientRegistration{RedirectURIs: []string{"https://claude.ai/api/mcp/auth_callback"}})
	if err != nil {
		t.Fatal(err)
	}
	redirect := "https://claude.ai/api/mcp/auth_callback"
	cases := map[string]func(code string) error{
		"wrong verifier": func(code string) error {
			_, err := env.oauth.ExchangeCode(ctx, env.client.ID, code, redirect, strings.Repeat("a", 43), "")
			return err
		},
		"no verifier": func(code string) error {
			_, err := env.oauth.ExchangeCode(ctx, env.client.ID, code, redirect, "", "")
			return err
		},
		"other client": func(code string) error {
			_, err := env.oauth.ExchangeCode(ctx, other.ID, code, redirect, testVerifier, "")
			return err
		},
		"other redirect": func(code string) error {
			_, err := env.oauth.ExchangeCode(ctx, env.client.ID, code, "http://127.0.0.1:33418/callback", testVerifier, "")
			return err
		},
		"expired": func(code string) error {
			env.repo.codes[HashAPIToken(code)].ExpiresAt = time.Now().Add(-time.Second)
			_, err := env.oauth.ExchangeCode(ctx, env.client.ID, code, redirect, testVerifier, "")
			return err
		},
	}
	for name, try := range cases {
		code := env.authorize(t, "u1", "read", nil)
		if err := try(code); !errors.Is(err, ErrOAuthInvalidGrant) {
			t.Errorf("%s: got %v, want ErrOAuthInvalidGrant", name, err)
		}
		if _, ok := env.repo.codes[HashAPIToken(code)]; ok {
			t.Errorf("%s: a failed exchange must still burn the code", name)
		}
	}
	if code := env.authorize(t, "u2", "read", nil); code != "" {
		if _, err := env.oauth.ExchangeCode(ctx, env.client.ID, code, redirect, testVerifier, ""); !errors.Is(err, ErrOAuthInvalidGrant) {
			t.Errorf("deactivated user: got %v, want ErrOAuthInvalidGrant", err)
		}
	}
}

func TestOAuthRefreshRejectsOtherClientRevokedAndExpired(t *testing.T) {
	env := newOAuthTestEnv(t)
	ctx := context.Background()
	exchange := func() *OAuthTokenResponse {
		code := env.authorize(t, "u1", "read", nil)
		pair, err := env.oauth.ExchangeCode(ctx, env.client.ID, code, "https://claude.ai/api/mcp/auth_callback", testVerifier, "")
		if err != nil {
			t.Fatal(err)
		}
		return pair
	}

	pair := exchange()
	if _, err := env.oauth.Refresh(ctx, "ahc_other", pair.RefreshToken); !errors.Is(err, ErrOAuthInvalidGrant) {
		t.Errorf("other client: got %v", err)
	}
	if _, err := env.oauth.Refresh(ctx, env.client.ID, pair.AccessToken); !errors.Is(err, ErrOAuthInvalidGrant) {
		t.Errorf("an access token is not a refresh token: got %v", err)
	}

	// Approving the client again replaces its grant: the first one stops working.
	second := exchange()
	if _, err := env.oauth.Refresh(ctx, env.client.ID, pair.RefreshToken); !errors.Is(err, ErrOAuthInvalidGrant) {
		t.Errorf("replaced grant: got %v", err)
	}
	if _, err := env.tokens.Authenticate(ctx, pair.AccessToken); !errors.Is(err, ErrAPITokenInvalid) {
		t.Errorf("replaced grant's access token: got %v", err)
	}

	for _, tok := range env.repo.tokens.tokens {
		if tok.RevokedAt == nil {
			past := time.Now().Add(-time.Second)
			tok.RefreshExpiresAt = &past
		}
	}
	if _, err := env.oauth.Refresh(ctx, env.client.ID, second.RefreshToken); !errors.Is(err, ErrOAuthInvalidGrant) {
		t.Errorf("expired refresh token: got %v", err)
	}

	third := exchange()
	if err := env.oauth.Revoke(ctx, env.client.ID, third.RefreshToken); err != nil {
		t.Fatal(err)
	}
	if _, err := env.tokens.Authenticate(ctx, third.AccessToken); !errors.Is(err, ErrAPITokenInvalid) {
		t.Errorf("revoking the refresh token must revoke the grant: got %v", err)
	}
}

func TestOAuthGrantStoresClientAndShortAccessToken(t *testing.T) {
	env := newOAuthTestEnv(t)
	ctx := context.Background()
	code := env.authorize(t, "u1", "write", nil)
	if _, err := env.oauth.ExchangeCode(ctx, env.client.ID, code, "https://claude.ai/api/mcp/auth_callback", testVerifier, ""); err != nil {
		t.Fatal(err)
	}
	stored := env.repo.tokens.tokens
	for _, tok := range stored {
		if tok.RefreshTokenHash == nil || tok.OAuthClientID == nil || *tok.OAuthClientID != env.client.ID {
			t.Fatalf("grant stored without its OAuth fields: %+v", tok)
		}
		if d := time.Until(tok.ExpiresAt); d > OAuthAccessTokenTTL || d < OAuthAccessTokenTTL-time.Minute {
			t.Fatalf("access token lifetime = %v, want %v", d, OAuthAccessTokenTTL)
		}
	}
}
