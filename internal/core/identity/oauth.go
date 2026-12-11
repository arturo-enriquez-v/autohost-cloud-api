// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package identity

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

// OAuth 2.1 authorization server for MCP clients (claude.ai, Claude Desktop...), so they can connect to
// /mcp without pasting an API token. Clients are public (no secret) and register themselves (RFC 7591);
// every authorization uses PKCE with S256. The user approves a client in the panel and chooses its scope
// as for a personal API token (read, custom or write). The grant is stored as an api_tokens row linked
// to the client: its access token is an ordinary API token (ahp_...) that lives OAuthAccessTokenTTL, and
// a refresh token (ahr_...) renews it. Each refresh rotates both. Revoking the row in the token list
// disconnects the client.
const (
	OAuthClientIDPrefix     = "ahc_"
	OAuthCodePrefix         = "aha_"
	OAuthRefreshTokenPrefix = "ahr_"

	OAuthCodeTTL         = 5 * time.Minute
	OAuthAccessTokenTTL  = time.Hour
	OAuthRefreshTokenTTL = 30 * 24 * time.Hour

	OAuthMaxRedirectURIs     = 10
	OAuthMaxRedirectURILen   = 2000
	OAuthMaxClientNameLength = 100
	OAuthMaxStateLength      = 2000
)

// OAuth errors. Their messages are safe to return to the client as error_description.
var (
	ErrOAuthClientNotFound = errors.New("unknown client_id")
	// ErrOAuthInvalidClientMetadata: a registration with missing or unacceptable fields.
	ErrOAuthInvalidClientMetadata = errors.New("invalid client metadata")
	ErrOAuthInvalidRedirectURI    = errors.New("redirect_uri must be https, or http on a loopback address, without a fragment")
	// ErrOAuthRedirectURIMismatch: the redirect_uri is not one the client registered.
	ErrOAuthRedirectURIMismatch = errors.New("redirect_uri is not registered for this client")
	ErrOAuthInvalidRequest      = errors.New("invalid authorization request")
	// ErrOAuthInvalidGrant: unknown, expired or used code or refresh token, PKCE failure, or a code or
	// token issued to another client or redirect_uri.
	ErrOAuthInvalidGrant = errors.New("invalid, expired or revoked grant")
	ErrOAuthCodeNotFound = errors.New("authorization code not found")
	// ErrOAuthGrantNotFound: no active grant for the refresh token, or it was rotated concurrently.
	ErrOAuthGrantNotFound = errors.New("oauth grant not found")
)

// OAuthClient is a registered (public) client.
type OAuthClient struct {
	ID           string    `json:"client_id"`
	ClientName   string    `json:"client_name"`
	RedirectURIs []string  `json:"redirect_uris"`
	CreatedAt    time.Time `json:"created_at"`
}

// OAuthClientRegistration is the part of an RFC 7591 registration request the server uses.
type OAuthClientRegistration struct {
	ClientName              string   `json:"client_name"`
	RedirectURIs            []string `json:"redirect_uris"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
}

// OAuthAuthorizationCode is a pending code. Only its hash is stored; it is deleted when exchanged.
type OAuthAuthorizationCode struct {
	CodeHash      string
	ClientID      string
	UserID        string
	RedirectURI   string
	CodeChallenge string
	Scope         string
	Permissions   []string
	Resource      string
	ExpiresAt     time.Time
}

// OAuthAuthorizeRequest is the client's authorization request (the /oauth/authorize query).
type OAuthAuthorizeRequest struct {
	ClientID            string
	RedirectURI         string
	ResponseType        string
	CodeChallenge       string
	CodeChallengeMethod string
	State               string
	Scope               string
	Resource            string
}

// OAuthTokenResponse is the token endpoint's success response (RFC 6749 section 5.1).
type OAuthTokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
}

type OAuthRepository interface {
	CreateClient(ctx context.Context, c *OAuthClient) (*OAuthClient, error)
	// GetClient returns ErrOAuthClientNotFound for an unknown ID.
	GetClient(ctx context.Context, id string) (*OAuthClient, error)
	// CreateCode stores a code (and may delete expired ones).
	CreateCode(ctx context.Context, c *OAuthAuthorizationCode) error
	// ConsumeCode deletes the code and returns it, or ErrOAuthCodeNotFound; a code is usable once.
	ConsumeCode(ctx context.Context, codeHash string) (*OAuthAuthorizationCode, error)
	// CreateGrant stores an api_tokens row with OAuthClientID set and revokes the user's previous active
	// grants for the same client, so reconnecting a client replaces its grant.
	CreateGrant(ctx context.Context, t *APIToken) (*APIToken, error)
	// GetGrantByRefreshHash returns ErrOAuthGrantNotFound when no grant has that refresh token.
	GetGrantByRefreshHash(ctx context.Context, refreshHash string) (*APIToken, error)
	// RotateGrant replaces the grant's access and refresh tokens, only if its refresh token is still
	// oldRefreshHash and it is not revoked; ErrOAuthGrantNotFound otherwise.
	RotateGrant(ctx context.Context, id, oldRefreshHash string, next *APIToken) error
	// RevokeGrantByHash revokes the clientID's grant whose access or refresh token has this hash. It is a
	// no-op when there is none.
	RevokeGrantByHash(ctx context.Context, clientID, tokenHash string) error
}

type OAuthService struct {
	repo  OAuthRepository
	users apiTokenUserLookup
	now   func() time.Time
}

func NewOAuthService(repo OAuthRepository, users AuthRepository) *OAuthService {
	return &OAuthService{repo: repo, users: users, now: time.Now}
}

// RegisterClient registers a public client (RFC 7591). Only the authorization_code and refresh_token
// grants, the "code" response type and token_endpoint_auth_method "none" are supported.
func (s *OAuthService) RegisterClient(ctx context.Context, in OAuthClientRegistration) (*OAuthClient, error) {
	name := strings.TrimSpace(in.ClientName)
	if name == "" {
		name = "MCP client"
	}
	if utf8.RuneCountInString(name) > OAuthMaxClientNameLength {
		return nil, fmt.Errorf("%w: client_name must be at most %d characters", ErrOAuthInvalidClientMetadata, OAuthMaxClientNameLength)
	}
	if m := in.TokenEndpointAuthMethod; m != "" && m != "none" {
		return nil, fmt.Errorf("%w: only token_endpoint_auth_method 'none' is supported (public clients with PKCE)", ErrOAuthInvalidClientMetadata)
	}
	for _, g := range in.GrantTypes {
		if g != "authorization_code" && g != "refresh_token" {
			return nil, fmt.Errorf("%w: unsupported grant type %q", ErrOAuthInvalidClientMetadata, g)
		}
	}
	for _, rt := range in.ResponseTypes {
		if rt != "code" {
			return nil, fmt.Errorf("%w: unsupported response type %q", ErrOAuthInvalidClientMetadata, rt)
		}
	}
	if len(in.RedirectURIs) == 0 || len(in.RedirectURIs) > OAuthMaxRedirectURIs {
		return nil, fmt.Errorf("%w: between 1 and %d redirect_uris are required", ErrOAuthInvalidRedirectURI, OAuthMaxRedirectURIs)
	}
	for _, u := range in.RedirectURIs {
		if err := validateRedirectURI(u); err != nil {
			return nil, err
		}
	}
	id, err := randomToken(OAuthClientIDPrefix, 16)
	if err != nil {
		return nil, err
	}
	return s.repo.CreateClient(ctx, &OAuthClient{ID: id, ClientName: name, RedirectURIs: in.RedirectURIs})
}

// ValidateAuthorizeRequest checks an authorization request: a known client, one of its redirect URIs,
// response_type "code" and an S256 PKCE challenge. ErrOAuthClientNotFound and ErrOAuthRedirectURIMismatch
// must not be redirected to the client (the redirect URI cannot be trusted); other errors can.
func (s *OAuthService) ValidateAuthorizeRequest(ctx context.Context, req OAuthAuthorizeRequest) (*OAuthClient, error) {
	client, err := s.repo.GetClient(ctx, req.ClientID)
	if err != nil {
		return nil, err
	}
	if !redirectURIRegistered(client.RedirectURIs, req.RedirectURI) {
		return nil, ErrOAuthRedirectURIMismatch
	}
	switch {
	case req.ResponseType != "code":
		return client, fmt.Errorf("%w: response_type must be 'code'", ErrOAuthInvalidRequest)
	case req.CodeChallengeMethod != "S256":
		return client, fmt.Errorf("%w: code_challenge_method must be 'S256'", ErrOAuthInvalidRequest)
	case !validPKCEValue(req.CodeChallenge):
		return client, fmt.Errorf("%w: code_challenge must be 43 to 128 characters [A-Za-z0-9-._~]", ErrOAuthInvalidRequest)
	case len(req.State) > OAuthMaxStateLength:
		return client, fmt.Errorf("%w: state is too long", ErrOAuthInvalidRequest)
	case len(req.Resource) > OAuthMaxRedirectURILen:
		return client, fmt.Errorf("%w: resource is too long", ErrOAuthInvalidRequest)
	}
	return client, nil
}

// Authorize records the user's approval of a validated request with the scope they chose (as for an API
// token: read, custom with permissions, or write) and returns the authorization code.
func (s *OAuthService) Authorize(ctx context.Context, userID string, req OAuthAuthorizeRequest, scope string, perms []string) (string, error) {
	if _, err := s.ValidateAuthorizeRequest(ctx, req); err != nil {
		return "", err
	}
	scope, perms, err := validateTokenScope(scope, perms)
	if err != nil {
		return "", err
	}
	code, err := randomToken(OAuthCodePrefix, 32)
	if err != nil {
		return "", err
	}
	err = s.repo.CreateCode(ctx, &OAuthAuthorizationCode{
		CodeHash:      HashAPIToken(code),
		ClientID:      req.ClientID,
		UserID:        userID,
		RedirectURI:   req.RedirectURI,
		CodeChallenge: req.CodeChallenge,
		Scope:         scope,
		Permissions:   perms,
		Resource:      req.Resource,
		ExpiresAt:     s.now().Add(OAuthCodeTTL),
	})
	if err != nil {
		return "", err
	}
	return code, nil
}

// ExchangeCode redeems an authorization code (grant_type=authorization_code). The code must belong to
// clientID, have been issued for redirectURI (and resource, when given) and match the PKCE verifier.
func (s *OAuthService) ExchangeCode(ctx context.Context, clientID, code, redirectURI, verifier, resource string) (*OAuthTokenResponse, error) {
	if code == "" || clientID == "" {
		return nil, ErrOAuthInvalidGrant
	}
	c, err := s.repo.ConsumeCode(ctx, HashAPIToken(code))
	if errors.Is(err, ErrOAuthCodeNotFound) {
		return nil, ErrOAuthInvalidGrant
	}
	if err != nil {
		return nil, err
	}
	switch {
	case !s.now().Before(c.ExpiresAt),
		c.ClientID != clientID,
		c.RedirectURI != redirectURI,
		resource != "" && c.Resource != "" && resource != c.Resource,
		!pkceMatches(c.CodeChallenge, verifier):
		return nil, ErrOAuthInvalidGrant
	}
	if err := s.checkUserActive(c.UserID); err != nil {
		return nil, err
	}
	client, err := s.repo.GetClient(ctx, clientID)
	if errors.Is(err, ErrOAuthClientNotFound) {
		return nil, ErrOAuthInvalidGrant
	}
	if err != nil {
		return nil, err
	}

	pair, next, err := s.newTokenPair()
	if err != nil {
		return nil, err
	}
	next.UserID = c.UserID
	next.Name = client.ClientName
	next.Scope = c.Scope
	next.Permissions = c.Permissions
	next.OAuthClientID = &client.ID
	if _, err := s.repo.CreateGrant(ctx, next); err != nil {
		return nil, err
	}
	pair.Scope = c.Scope
	return pair, nil
}

// Refresh renews a grant (grant_type=refresh_token): it returns a new access and refresh token and
// invalidates the old ones.
func (s *OAuthService) Refresh(ctx context.Context, clientID, refresh string) (*OAuthTokenResponse, error) {
	if !strings.HasPrefix(refresh, OAuthRefreshTokenPrefix) || clientID == "" {
		return nil, ErrOAuthInvalidGrant
	}
	oldHash := HashAPIToken(refresh)
	g, err := s.repo.GetGrantByRefreshHash(ctx, oldHash)
	if errors.Is(err, ErrOAuthGrantNotFound) {
		return nil, ErrOAuthInvalidGrant
	}
	if err != nil {
		return nil, err
	}
	switch {
	case g.OAuthClientID == nil || *g.OAuthClientID != clientID,
		g.RevokedAt != nil,
		g.RefreshExpiresAt == nil || !s.now().Before(*g.RefreshExpiresAt):
		return nil, ErrOAuthInvalidGrant
	}
	if err := s.checkUserActive(g.UserID); err != nil {
		return nil, err
	}
	pair, next, err := s.newTokenPair()
	if err != nil {
		return nil, err
	}
	err = s.repo.RotateGrant(ctx, g.ID, oldHash, next)
	if errors.Is(err, ErrOAuthGrantNotFound) {
		return nil, ErrOAuthInvalidGrant
	}
	if err != nil {
		return nil, err
	}
	pair.Scope = g.Scope
	return pair, nil
}

// Revoke revokes the grant of an access or refresh token issued to clientID (RFC 7009). Unknown tokens
// are not an error.
func (s *OAuthService) Revoke(ctx context.Context, clientID, token string) error {
	if clientID == "" || token == "" {
		return nil
	}
	return s.repo.RevokeGrantByHash(ctx, clientID, HashAPIToken(token))
}

// newTokenPair generates an access and a refresh token, and the api_tokens fields that store them.
func (s *OAuthService) newTokenPair() (*OAuthTokenResponse, *APIToken, error) {
	access, err := randomToken(APITokenPrefix, 32)
	if err != nil {
		return nil, nil, err
	}
	refresh, err := randomToken(OAuthRefreshTokenPrefix, 32)
	if err != nil {
		return nil, nil, err
	}
	now := s.now()
	refreshHash := HashAPIToken(refresh)
	refreshExpires := now.Add(OAuthRefreshTokenTTL)
	t := &APIToken{
		TokenHash:        HashAPIToken(access),
		TokenPrefix:      access[:len(APITokenPrefix)+8],
		ExpiresAt:        now.Add(OAuthAccessTokenTTL),
		RefreshTokenHash: &refreshHash,
		RefreshExpiresAt: &refreshExpires,
	}
	return &OAuthTokenResponse{
		AccessToken:  access,
		TokenType:    "Bearer",
		ExpiresIn:    int(OAuthAccessTokenTTL.Seconds()),
		RefreshToken: refresh,
	}, t, nil
}

func (s *OAuthService) checkUserActive(userID string) error {
	u, err := s.users.FindUserByID(userID)
	if err != nil {
		return err
	}
	if u == nil || !u.IsActive {
		return ErrOAuthInvalidGrant
	}
	return nil
}

func randomToken(prefix string, n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate oauth token: %w", err)
	}
	return prefix + hex.EncodeToString(b), nil
}

// validateRedirectURI accepts https URIs and, for native clients (RFC 8252), http URIs on a loopback
// address. Fragments and user info are refused.
func validateRedirectURI(raw string) error {
	if raw == "" || len(raw) > OAuthMaxRedirectURILen {
		return ErrOAuthInvalidRedirectURI
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Fragment != "" || strings.Contains(raw, "#") || u.User != nil {
		return ErrOAuthInvalidRedirectURI
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if isLoopbackHost(u.Hostname()) {
			return nil
		}
	}
	return ErrOAuthInvalidRedirectURI
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// redirectURIRegistered reports whether uri is one of the registered URIs. Loopback http URIs match on
// any port (RFC 8252 section 7.3): native clients pick a free port when they start listening.
func redirectURIRegistered(registered []string, uri string) bool {
	got, err := url.Parse(uri)
	if err != nil {
		return false
	}
	for _, r := range registered {
		if r == uri {
			return true
		}
		want, err := url.Parse(r)
		if err != nil || want.Scheme != "http" || got.Scheme != "http" || !isLoopbackHost(want.Hostname()) {
			continue
		}
		if strings.EqualFold(want.Hostname(), got.Hostname()) && want.Path == got.Path && want.RawQuery == got.RawQuery && got.User == nil && got.Fragment == "" {
			return true
		}
	}
	return false
}

// validPKCEValue checks a code challenge or verifier: 43 to 128 unreserved characters (RFC 7636).
func validPKCEValue(v string) bool {
	if len(v) < 43 || len(v) > 128 {
		return false
	}
	for _, c := range v {
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '.', c == '_', c == '~':
		default:
			return false
		}
	}
	return true
}

// pkceMatches checks an S256 verifier against its challenge.
func pkceMatches(challenge, verifier string) bool {
	if !validPKCEValue(verifier) {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	computed := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(computed), []byte(challenge)) == 1
}
