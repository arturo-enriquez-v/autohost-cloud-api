// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
)

// fakeOAuthService accepts one client and redirect URI; everything else follows identity's errors.
type fakeOAuthService struct {
	authorizedUser  string
	authorizedScope string
}

const fakeRedirect = "https://claude.ai/api/mcp/auth_callback"

func (f *fakeOAuthService) RegisterClient(_ context.Context, in identity.OAuthClientRegistration) (*identity.OAuthClient, error) {
	if len(in.RedirectURIs) == 0 {
		return nil, identity.ErrOAuthInvalidRedirectURI
	}
	return &identity.OAuthClient{ID: "ahc_1", ClientName: "Claude", RedirectURIs: in.RedirectURIs}, nil
}

func (f *fakeOAuthService) ValidateAuthorizeRequest(_ context.Context, req identity.OAuthAuthorizeRequest) (*identity.OAuthClient, error) {
	switch {
	case req.ClientID != "ahc_1":
		return nil, identity.ErrOAuthClientNotFound
	case req.RedirectURI != fakeRedirect:
		return nil, identity.ErrOAuthRedirectURIMismatch
	case req.CodeChallengeMethod != "S256":
		return &identity.OAuthClient{ID: "ahc_1"}, identity.ErrOAuthInvalidRequest
	}
	return &identity.OAuthClient{ID: "ahc_1", ClientName: "Claude"}, nil
}

func (f *fakeOAuthService) Authorize(ctx context.Context, userID string, req identity.OAuthAuthorizeRequest, scope string, _ []string) (string, error) {
	if _, err := f.ValidateAuthorizeRequest(ctx, req); err != nil {
		return "", err
	}
	if scope != "read" && scope != "write" {
		return "", identity.ErrAPITokenInvalidScope
	}
	f.authorizedUser, f.authorizedScope = userID, scope
	return "aha_code", nil
}

func (f *fakeOAuthService) ExchangeCode(_ context.Context, _, code, _, _, _ string) (*identity.OAuthTokenResponse, error) {
	if code != "aha_code" {
		return nil, identity.ErrOAuthInvalidGrant
	}
	return &identity.OAuthTokenResponse{AccessToken: "ahp_x", TokenType: "Bearer", ExpiresIn: 3600, RefreshToken: "ahr_x", Scope: "read"}, nil
}

func (f *fakeOAuthService) Refresh(context.Context, string, string) (*identity.OAuthTokenResponse, error) {
	return nil, identity.ErrOAuthInvalidGrant
}

func (f *fakeOAuthService) Revoke(context.Context, string, string) error { return nil }

func validAuthorizeQuery() url.Values {
	return url.Values{
		"client_id":             {"ahc_1"},
		"redirect_uri":          {fakeRedirect},
		"response_type":         {"code"},
		"code_challenge":        {strings.Repeat("a", 43)},
		"code_challenge_method": {"S256"},
		"state":                 {"xyz"},
	}
}

func oauthJSON(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("body is not JSON: %q", rec.Body.String())
	}
	return out
}

func TestOAuthMetadataUsesPublicURL(t *testing.T) {
	h := &OAuthHandler{svc: &fakeOAuthService{}}
	req := httptest.NewRequest(http.MethodGet, "/.well-known/oauth-authorization-server", nil)
	req.Host = "api.example.com"
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	h.AuthorizationServerMetadata(rec, req)
	body := oauthJSON(t, rec)
	if body["issuer"] != "https://api.example.com" || body["token_endpoint"] != "https://api.example.com/oauth/token" {
		t.Fatalf("unexpected metadata %v", body)
	}

	req = httptest.NewRequest(http.MethodGet, "/.well-known/oauth-protected-resource/mcp", nil)
	req.Host = "api.example.com"
	rec = httptest.NewRecorder()
	h.ProtectedResourceMetadata(rec, req)
	if body := oauthJSON(t, rec); body["resource"] != "http://api.example.com/mcp" {
		t.Fatalf("resource = %v, want the /mcp URL", body["resource"])
	}
}

func TestOAuthAuthorizeRedirects(t *testing.T) {
	t.Setenv("FRONTEND_URL", "https://panel.example.com")
	h := &OAuthHandler{svc: &fakeOAuthService{}}
	serve := func(q url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+q.Encode(), nil)
		req.Host = "api.example.com"
		rec := httptest.NewRecorder()
		h.Authorize(rec, req)
		return rec
	}

	rec := serve(validAuthorizeQuery())
	loc, _ := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusFound || loc == nil || loc.Host != "panel.example.com" || loc.Path != "/oauth/consent" ||
		loc.Query().Get("client_id") != "ahc_1" || loc.Query().Get("state") != "xyz" {
		t.Fatalf("valid request: %d to %q, want the panel's consent page with the parameters", rec.Code, rec.Header().Get("Location"))
	}

	// The redirect URI cannot be trusted: answer here, never redirect.
	for name, q := range map[string]url.Values{
		"unknown client": func() url.Values { q := validAuthorizeQuery(); q.Set("client_id", "ahc_x"); return q }(),
		"unregistered target": func() url.Values {
			q := validAuthorizeQuery()
			q.Set("redirect_uri", "https://evil.example/cb")
			return q
		}(),
	} {
		rec := serve(q)
		if rec.Code != http.StatusBadRequest || rec.Header().Get("Location") != "" || oauthJSON(t, rec)["error"] != "invalid_request" {
			t.Errorf("%s: got %d (Location %q), want a 400 JSON error", name, rec.Code, rec.Header().Get("Location"))
		}
	}

	q := validAuthorizeQuery()
	q.Set("code_challenge_method", "plain")
	rec = serve(q)
	loc, _ = url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusFound || !strings.HasPrefix(loc.String(), fakeRedirect) || loc.Query().Get("error") != "invalid_request" || loc.Query().Get("state") != "xyz" {
		t.Fatalf("invalid request: got %d to %q, want the error at the client's redirect_uri", rec.Code, loc)
	}

	q = validAuthorizeQuery()
	q.Set("resource", "https://other.example/mcp")
	rec = serve(q)
	loc, _ = url.Parse(rec.Header().Get("Location"))
	if loc == nil || loc.Query().Get("error") != "invalid_target" {
		t.Fatalf("foreign resource: got %q, want invalid_target", rec.Header().Get("Location"))
	}
	q.Set("resource", "http://api.example.com/mcp")
	if rec := serve(q); !strings.HasPrefix(rec.Header().Get("Location"), "https://panel.example.com/oauth/consent") {
		t.Fatalf("own resource: got %q, want the consent page", rec.Header().Get("Location"))
	}
}

func TestOAuthToken(t *testing.T) {
	h := &OAuthHandler{svc: &fakeOAuthService{}}
	serve := func(form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.Token(rec, req)
		return rec
	}
	cases := []struct {
		name   string
		form   url.Values
		status int
		error  string
	}{
		{"no client", url.Values{"grant_type": {"authorization_code"}, "code": {"aha_code"}}, http.StatusUnauthorized, "invalid_client"},
		{"bad grant type", url.Values{"grant_type": {"password"}, "client_id": {"ahc_1"}}, http.StatusBadRequest, "unsupported_grant_type"},
		{"bad code", url.Values{"grant_type": {"authorization_code"}, "client_id": {"ahc_1"}, "code": {"nope"}}, http.StatusBadRequest, "invalid_grant"},
		{"bad refresh", url.Values{"grant_type": {"refresh_token"}, "client_id": {"ahc_1"}, "refresh_token": {"ahr_x"}}, http.StatusBadRequest, "invalid_grant"},
	}
	for _, tc := range cases {
		rec := serve(tc.form)
		if rec.Code != tc.status || oauthJSON(t, rec)["error"] != tc.error {
			t.Errorf("%s: got %d %s, want %d %s", tc.name, rec.Code, rec.Body.String(), tc.status, tc.error)
		}
	}
	rec := serve(url.Values{"grant_type": {"authorization_code"}, "client_id": {"ahc_1"}, "code": {"aha_code"}})
	if rec.Code != http.StatusOK || oauthJSON(t, rec)["access_token"] != "ahp_x" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("exchange: got %d %s (Cache-Control %q)", rec.Code, rec.Body.String(), rec.Header().Get("Cache-Control"))
	}
}

// Consent is a session-only action: no cookie (another site could submit it with the user's browser
// session) and no API token (a token could approve clients for itself).
func TestOAuthConsentRequiresSessionInHeader(t *testing.T) {
	h := &OAuthHandler{svc: &fakeOAuthService{}}
	routes := h.ConsentRoutes()

	req := httptest.NewRequest(http.MethodPost, "/authorize", strings.NewReader(`{"approve":true}`))
	req.AddCookie(&http.Cookie{Name: "access_token", Value: "eyJ.session.jwt"})
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("cookie session: got %d, want 401", rec.Code)
	}

	req = httptest.NewRequest(http.MethodPost, "/authorize", strings.NewReader(`{"approve":true}`))
	req = req.WithContext(middleware.ContextWithClaims(req.Context(), &middleware.Claims{UserID: "u1", APITokenID: "t1", APITokenScope: "write"}))
	rec = httptest.NewRecorder()
	middleware.RequireSession(http.HandlerFunc(h.DecideAuthorization)).ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("api token: got %d, want 403", rec.Code)
	}
}

func TestOAuthDecideAuthorization(t *testing.T) {
	svc := &fakeOAuthService{}
	h := &OAuthHandler{svc: svc}
	serve := func(body map[string]any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, "/v1/oauth/authorize", strings.NewReader(string(raw)))
		req = req.WithContext(middleware.ContextWithClaims(req.Context(), &middleware.Claims{UserID: "u1"}))
		rec := httptest.NewRecorder()
		h.DecideAuthorization(rec, req)
		return rec
	}
	base := func() map[string]any {
		return map[string]any{
			"client_id": "ahc_1", "redirect_uri": fakeRedirect, "response_type": "code",
			"code_challenge": strings.Repeat("a", 43), "code_challenge_method": "S256", "state": "xyz",
		}
	}

	approve := base()
	approve["approve"], approve["scope"] = true, "read"
	rec := serve(approve)
	to, _ := url.Parse(oauthJSON(t, rec)["redirect_to"].(string))
	if rec.Code != http.StatusOK || to.Query().Get("code") != "aha_code" || to.Query().Get("state") != "xyz" || svc.authorizedUser != "u1" {
		t.Fatalf("approve: got %d %s", rec.Code, rec.Body.String())
	}

	deny := base()
	deny["approve"] = false
	rec = serve(deny)
	to, _ = url.Parse(oauthJSON(t, rec)["redirect_to"].(string))
	if rec.Code != http.StatusOK || to.Query().Get("error") != "access_denied" || to.Query().Get("code") != "" {
		t.Fatalf("deny: got %d %s", rec.Code, rec.Body.String())
	}

	badScope := base()
	badScope["approve"], badScope["scope"] = true, "admin"
	if rec := serve(badScope); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad scope: got %d, want 400", rec.Code)
	}

	foreign := base()
	foreign["approve"], foreign["scope"], foreign["redirect_uri"] = false, "read", "https://evil.example/cb"
	if rec := serve(foreign); rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), "evil.example") {
		t.Fatalf("a denial must not redirect to an unregistered URI: got %d %s", rec.Code, rec.Body.String())
	}
}

func TestMCPAuthChallengeOn401(t *testing.T) {
	h := MCPAuthChallenge(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			response.RespondError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	req.Host = "api.example.com"
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	want := `Bearer resource_metadata="https://api.example.com/.well-known/oauth-protected-resource/mcp"`
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") != want {
		t.Fatalf("got %d, WWW-Authenticate %q", rec.Code, rec.Header().Get("WWW-Authenticate"))
	}

	req.Header.Set("Authorization", "Bearer ahp_x")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Header().Get("WWW-Authenticate") != "" {
		t.Fatal("successful requests must not carry the challenge")
	}
}
