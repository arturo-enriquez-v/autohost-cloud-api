// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
)

// oauthRegisterIPLimiter limits dynamic client registrations, which are unauthenticated and write a row.
var oauthRegisterIPLimiter = middleware.NewRateLimiter(30, time.Hour)

// oauthScopesSupported are the scopes advertised to clients. The user picks the real scope (read, custom
// with permissions, or write) on the consent screen.
var oauthScopesSupported = []string{identity.APITokenScopeRead, identity.APITokenScopeWrite}

type oauthService interface {
	RegisterClient(ctx context.Context, in identity.OAuthClientRegistration) (*identity.OAuthClient, error)
	ValidateAuthorizeRequest(ctx context.Context, req identity.OAuthAuthorizeRequest) (*identity.OAuthClient, error)
	Authorize(ctx context.Context, userID string, req identity.OAuthAuthorizeRequest, scope string, perms []string) (string, error)
	ExchangeCode(ctx context.Context, clientID, code, redirectURI, verifier, resource string) (*identity.OAuthTokenResponse, error)
	Refresh(ctx context.Context, clientID, refresh string) (*identity.OAuthTokenResponse, error)
	Revoke(ctx context.Context, clientID, token string) error
}

// OAuthHandler is the OAuth 2.1 authorization server MCP clients use to get an access token for /mcp
// (see identity.OAuthService). The protocol endpoints (/.well-known/*, /oauth/*) are public and answer
// OAuth-shaped errors ({"error": "<code>", "error_description": "..."}); the consent endpoints
// (/v1/oauth/authorize) are for the panel and need a session.
type OAuthHandler struct {
	svc oauthService
}

func NewOAuthHandler(svc *identity.OAuthService) *OAuthHandler {
	return &OAuthHandler{svc: svc}
}

// Routes are the protocol endpoints, mounted at /oauth.
func (h *OAuthHandler) Routes() chi.Router {
	r := chi.NewRouter()
	r.With(middleware.RateLimitByIP(oauthRegisterIPLimiter)).Post("/register", h.Register)
	r.With(middleware.RateLimitByIP(authIPLimiter)).Get("/authorize", h.Authorize)
	r.With(middleware.RateLimitByIP(refreshIPLimiter)).Post("/token", h.Token)
	r.With(middleware.RateLimitByIP(refreshIPLimiter)).Post("/revoke", h.Revoke)
	return r
}

// ConsentRoutes are the panel's endpoints to show and answer an authorization request, mounted at
// /v1/oauth. They take the session JWT only from the Authorization header (no cookie, so another site
// cannot submit a consent with the user's browser session) and refuse API tokens.
func (h *OAuthHandler) ConsentRoutes() chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.AuthIdentity, middleware.RequireSession)
	r.Get("/authorize", h.DescribeAuthorization)
	r.Post("/authorize", h.DecideAuthorization)
	return r
}

// ProtectedResourceMetadata serves RFC 9728 metadata for /mcp (at /.well-known/oauth-protected-resource/mcp)
// and for the API as a whole (at /.well-known/oauth-protected-resource).
func (h *OAuthHandler) ProtectedResourceMetadata(w http.ResponseWriter, r *http.Request) {
	base := publicBaseURL(r)
	resource := base
	if strings.HasSuffix(r.URL.Path, "/mcp") {
		resource = base + "/mcp"
	}
	response.RespondJSON(w, http.StatusOK, map[string]any{
		"resource":                 resource,
		"resource_name":            "AutoHost",
		"authorization_servers":    []string{base},
		"scopes_supported":         oauthScopesSupported,
		"bearer_methods_supported": []string{"header"},
	})
}

// AuthorizationServerMetadata serves RFC 8414 metadata at /.well-known/oauth-authorization-server.
func (h *OAuthHandler) AuthorizationServerMetadata(w http.ResponseWriter, r *http.Request) {
	base := publicBaseURL(r)
	response.RespondJSON(w, http.StatusOK, map[string]any{
		"issuer":                                     base,
		"authorization_endpoint":                     base + "/oauth/authorize",
		"token_endpoint":                             base + "/oauth/token",
		"registration_endpoint":                      base + "/oauth/register",
		"revocation_endpoint":                        base + "/oauth/revoke",
		"response_types_supported":                   []string{"code"},
		"grant_types_supported":                      []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":           []string{"S256"},
		"token_endpoint_auth_methods_supported":      []string{"none"},
		"revocation_endpoint_auth_methods_supported": []string{"none"},
		"scopes_supported":                           oauthScopesSupported,
	})
}

// Register is dynamic client registration (RFC 7591), for public clients only.
func (h *OAuthHandler) Register(w http.ResponseWriter, r *http.Request) {
	var in identity.OAuthClientRegistration
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_client_metadata", "invalid json body")
		return
	}
	client, err := h.svc.RegisterClient(r.Context(), in)
	switch {
	case errors.Is(err, identity.ErrOAuthInvalidRedirectURI):
		oauthError(w, http.StatusBadRequest, "invalid_redirect_uri", err.Error())
		return
	case errors.Is(err, identity.ErrOAuthInvalidClientMetadata):
		oauthError(w, http.StatusBadRequest, "invalid_client_metadata", err.Error())
		return
	case err != nil:
		log.Printf("[ERROR] oauth register client: %v", err)
		oauthError(w, http.StatusInternalServerError, "server_error", "could not register the client")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	response.RespondJSON(w, http.StatusCreated, map[string]any{
		"client_id":                  client.ID,
		"client_id_issued_at":        client.CreatedAt.Unix(),
		"client_name":                client.ClientName,
		"redirect_uris":              client.RedirectURIs,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	})
}

func authorizeRequestFromQuery(q url.Values) identity.OAuthAuthorizeRequest {
	return identity.OAuthAuthorizeRequest{
		ClientID:            q.Get("client_id"),
		RedirectURI:         q.Get("redirect_uri"),
		ResponseType:        q.Get("response_type"),
		CodeChallenge:       q.Get("code_challenge"),
		CodeChallengeMethod: q.Get("code_challenge_method"),
		State:               q.Get("state"),
		Scope:               q.Get("scope"),
		Resource:            q.Get("resource"),
	}
}

// authorizeQuery encodes an authorization request back into query parameters.
func authorizeQuery(req identity.OAuthAuthorizeRequest) url.Values {
	q := url.Values{}
	set := func(k, v string) {
		if v != "" {
			q.Set(k, v)
		}
	}
	set("client_id", req.ClientID)
	set("redirect_uri", req.RedirectURI)
	set("response_type", req.ResponseType)
	set("code_challenge", req.CodeChallenge)
	set("code_challenge_method", req.CodeChallengeMethod)
	set("state", req.State)
	set("scope", req.Scope)
	set("resource", req.Resource)
	return q
}

// Authorize is the authorization endpoint. It validates the request and sends the browser to the panel's
// consent page (<FRONTEND_URL>/oauth/consent) with the same parameters. Errors that make the redirect URI
// untrustworthy (unknown client, unregistered redirect_uri) are answered here; the rest go back to the
// client's redirect_uri.
func (h *OAuthHandler) Authorize(w http.ResponseWriter, r *http.Request) {
	req := authorizeRequestFromQuery(r.URL.Query())
	_, err := h.svc.ValidateAuthorizeRequest(r.Context(), req)
	if err == nil && req.Resource != "" && !validResource(publicBaseURL(r), req.Resource) {
		redirectWithParams(w, r, req.RedirectURI, url.Values{
			"error":             {"invalid_target"},
			"error_description": {"resource must be this API's MCP endpoint"},
			"state":             {req.State},
		})
		return
	}
	switch {
	case errors.Is(err, identity.ErrOAuthClientNotFound), errors.Is(err, identity.ErrOAuthRedirectURIMismatch):
		oauthError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	case errors.Is(err, identity.ErrOAuthInvalidRequest):
		redirectWithParams(w, r, req.RedirectURI, url.Values{
			"error":             {"invalid_request"},
			"error_description": {err.Error()},
			"state":             {req.State},
		})
		return
	case err != nil:
		log.Printf("[ERROR] oauth authorize: %v", err)
		oauthError(w, http.StatusInternalServerError, "server_error", "could not process the authorization request")
		return
	}
	http.Redirect(w, r, frontendBaseURL(r)+"/oauth/consent?"+authorizeQuery(req).Encode(), http.StatusFound)
}

// Token is the token endpoint: grant_type authorization_code (with PKCE) or refresh_token.
func (h *OAuthHandler) Token(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "the body must be application/x-www-form-urlencoded")
		return
	}
	clientID := oauthClientID(r)
	if clientID == "" {
		oauthError(w, http.StatusUnauthorized, "invalid_client", "client_id is required")
		return
	}
	var (
		tokens *identity.OAuthTokenResponse
		err    error
	)
	switch grant := r.PostForm.Get("grant_type"); grant {
	case "authorization_code":
		tokens, err = h.svc.ExchangeCode(r.Context(), clientID, r.PostForm.Get("code"), r.PostForm.Get("redirect_uri"),
			r.PostForm.Get("code_verifier"), r.PostForm.Get("resource"))
	case "refresh_token":
		tokens, err = h.svc.Refresh(r.Context(), clientID, r.PostForm.Get("refresh_token"))
	default:
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type", "grant_type must be authorization_code or refresh_token")
		return
	}
	switch {
	case errors.Is(err, identity.ErrOAuthInvalidGrant):
		oauthError(w, http.StatusBadRequest, "invalid_grant", err.Error())
		return
	case err != nil:
		log.Printf("[ERROR] oauth token for client %s: %v", clientID, err)
		oauthError(w, http.StatusInternalServerError, "server_error", "could not issue a token")
		return
	}
	response.RespondJSON(w, http.StatusOK, tokens)
}

// Revoke is the revocation endpoint (RFC 7009): it revokes the grant of an access or refresh token.
func (h *OAuthHandler) Revoke(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "the body must be application/x-www-form-urlencoded")
		return
	}
	clientID := oauthClientID(r)
	if clientID == "" {
		oauthError(w, http.StatusUnauthorized, "invalid_client", "client_id is required")
		return
	}
	if r.PostForm.Get("token") == "" {
		oauthError(w, http.StatusBadRequest, "invalid_request", "token is required")
		return
	}
	if err := h.svc.Revoke(r.Context(), clientID, r.PostForm.Get("token")); err != nil {
		log.Printf("[ERROR] oauth revoke for client %s: %v", clientID, err)
		oauthError(w, http.StatusInternalServerError, "server_error", "could not revoke the token")
		return
	}
	w.WriteHeader(http.StatusOK)
}

// DescribeAuthorization validates an authorization request for the consent page and says who is asking.
func (h *OAuthHandler) DescribeAuthorization(w http.ResponseWriter, r *http.Request) {
	req := authorizeRequestFromQuery(r.URL.Query())
	client, err := h.svc.ValidateAuthorizeRequest(r.Context(), req)
	if respondConsentError(w, err) {
		return
	}
	redirectHost := ""
	if u, err := url.Parse(req.RedirectURI); err == nil {
		redirectHost = u.Host
	}
	response.RespondJSON(w, http.StatusOK, map[string]any{
		"client_id":       client.ID,
		"client_name":     client.ClientName,
		"redirect_uri":    req.RedirectURI,
		"redirect_host":   redirectHost,
		"requested_scope": req.Scope,
	})
}

type decideAuthorizationInput struct {
	ClientID            string `json:"client_id"`
	RedirectURI         string `json:"redirect_uri"`
	ResponseType        string `json:"response_type"`
	CodeChallenge       string `json:"code_challenge"`
	CodeChallengeMethod string `json:"code_challenge_method"`
	State               string `json:"state"`
	Resource            string `json:"resource"`
	// Approve is the user's answer. When false the client gets access_denied.
	Approve bool `json:"approve"`
	// Scope and Permissions are what the user grants, as for a personal API token.
	Scope       string   `json:"scope"`
	Permissions []string `json:"permissions"`
}

// DecideAuthorization records the user's answer to an authorization request and returns the URL to send
// the browser to: the client's redirect_uri with a code, or with error=access_denied.
func (h *OAuthHandler) DecideAuthorization(w http.ResponseWriter, r *http.Request) {
	userID, ok := middleware.RequireUserID(w, r)
	if !ok {
		return
	}
	var in decideAuthorizationInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid json body")
		return
	}
	req := identity.OAuthAuthorizeRequest{
		ClientID: in.ClientID, RedirectURI: in.RedirectURI, ResponseType: in.ResponseType,
		CodeChallenge: in.CodeChallenge, CodeChallengeMethod: in.CodeChallengeMethod,
		State: in.State, Resource: in.Resource,
	}
	params := url.Values{}
	if in.State != "" {
		params.Set("state", in.State)
	}
	if !in.Approve {
		if _, err := h.svc.ValidateAuthorizeRequest(r.Context(), req); respondConsentError(w, err) {
			return
		}
		params.Set("error", "access_denied")
		params.Set("error_description", "the user denied the request")
		response.RespondJSON(w, http.StatusOK, map[string]string{"redirect_to": withQuery(in.RedirectURI, params)})
		return
	}
	code, err := h.svc.Authorize(r.Context(), userID, req, in.Scope, in.Permissions)
	switch {
	case errors.Is(err, identity.ErrAPITokenInvalidScope),
		errors.Is(err, identity.ErrAPITokenPermissionsRequired),
		errors.Is(err, identity.ErrAPITokenInvalidPermission):
		response.RespondError(w, http.StatusBadRequest, err.Error())
		return
	case respondConsentError(w, err):
		return
	}
	params.Set("code", code)
	response.RespondJSON(w, http.StatusOK, map[string]string{"redirect_to": withQuery(in.RedirectURI, params)})
}

// respondConsentError answers a consent endpoint error and reports whether there was one.
func respondConsentError(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, identity.ErrOAuthClientNotFound):
		response.RespondError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, identity.ErrOAuthRedirectURIMismatch), errors.Is(err, identity.ErrOAuthInvalidRequest):
		response.RespondError(w, http.StatusBadRequest, err.Error())
	default:
		log.Printf("[ERROR] oauth consent: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "could not process the authorization request")
	}
	return true
}

// MCPAuthChallenge adds the RFC 9728 WWW-Authenticate challenge to 401 responses from /mcp, so MCP
// clients find the authorization server and start the OAuth flow.
func MCPAuthChallenge(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		challenge := `Bearer resource_metadata="` + publicBaseURL(r) + `/.well-known/oauth-protected-resource/mcp"`
		next.ServeHTTP(&challengeWriter{ResponseWriter: w, challenge: challenge}, r)
	})
}

type challengeWriter struct {
	http.ResponseWriter
	challenge string
}

func (c *challengeWriter) WriteHeader(code int) {
	if code == http.StatusUnauthorized {
		c.Header().Set("WWW-Authenticate", c.challenge)
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c *challengeWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

func oauthError(w http.ResponseWriter, status int, code, description string) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	response.RespondJSON(w, status, map[string]string{"error": code, "error_description": description})
}

// oauthClientID reads client_id from the form or, for clients that use HTTP Basic with an empty secret,
// from the Authorization header.
func oauthClientID(r *http.Request) string {
	if id := r.PostForm.Get("client_id"); id != "" {
		return id
	}
	if id, _, ok := r.BasicAuth(); ok {
		return id
	}
	return ""
}

// publicBaseURL is the API's URL as the client sees it: the request's host, with the scheme from
// X-Forwarded-Proto behind a TLS-terminating proxy.
func publicBaseURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if p := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0])); p == "https" || p == "http" {
		scheme = p
	}
	return scheme + "://" + r.Host
}

// frontendBaseURL is the panel's URL: the first origin in FRONTEND_URL or, without it, the API's host on
// port 3000 (the self-hosted layout).
func frontendBaseURL(r *http.Request) string {
	if origins := middleware.AllowedOrigins(); len(origins) > 0 {
		return origins[0]
	}
	u, _ := url.Parse(publicBaseURL(r))
	return u.Scheme + "://" + net.JoinHostPort(u.Hostname(), "3000")
}

// validResource reports whether an RFC 8707 resource indicator names this API or its MCP endpoint.
func validResource(base, resource string) bool {
	resource = strings.TrimRight(resource, "/")
	return resource == base || resource == base+"/mcp"
}

func redirectWithParams(w http.ResponseWriter, r *http.Request, target string, params url.Values) {
	if params.Get("state") == "" {
		params.Del("state")
	}
	http.Redirect(w, r, withQuery(target, params), http.StatusFound)
}

// withQuery adds params to a URL's query, keeping the parameters it already has.
func withQuery(target string, params url.Values) string {
	u, err := url.Parse(target)
	if err != nil {
		return target
	}
	q := u.Query()
	for k, vs := range params {
		for _, v := range vs {
			q.Add(k, v)
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}
