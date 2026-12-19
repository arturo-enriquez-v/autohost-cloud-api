// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"strings"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
	"github.com/arturo/autohost-cloud-api/internal/handler/response"
	"github.com/go-chi/chi/v5"
)

type AuthHandler struct {
	service         *identity.AuthService
	notificationSvc *identity.NotificationService
	rbacSvc         *identity.RBACService
}

func NewAuthHandler(service *identity.AuthService, notificationSvc *identity.NotificationService) *AuthHandler {
	return &AuthHandler{
		service:         service,
		notificationSvc: notificationSvc,
	}
}

func (h *AuthHandler) SetRBACService(rbac *identity.RBACService) {
	h.rbacSvc = rbac
}

func (h *AuthHandler) Routes() chi.Router {
	r := chi.NewRouter()
	r.Get("/setup-status", h.GetSetupStatus)
	r.With(middleware.RateLimitByIP(authIPLimiter)).Post("/register", h.Register)
	r.With(middleware.RateLimitByIP(authIPLimiter)).Post("/login", h.Login)
	r.With(middleware.RateLimitByIP(authIPLimiter)).Post("/verify-email", h.VerifyEmail)
	r.With(middleware.RateLimitByIP(authIPLimiter)).Post("/resend-verification", h.ResendVerification)
	r.With(middleware.RateLimitByIP(authIPLimiter)).Post("/forgot-password", h.ForgotPassword)
	r.With(middleware.RateLimitByIP(authIPLimiter)).Post("/reset-password", h.ResetPassword)
	r.With(middleware.RateLimitByIP(refreshIPLimiter)).Post("/refresh", h.Refresh)
	r.Post("/logout", h.Logout)
	r.With(middleware.RateLimitByIP(authIPLimiter)).Post("/oauth/google", h.OAuthGoogle)
	r.Group(func(pr chi.Router) {
		pr.Use(middleware.Auth)
		pr.Get("/me", h.Me)
		pr.Put("/profile", h.UpdateProfile)
	})
	return r
}

func (h *AuthHandler) GetSetupStatus(w http.ResponseWriter, r *http.Request) {
	status, err := h.service.GetSetupStatus()
	if err != nil {
		log.Printf("[AUTH] GetSetupStatus error: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "internal error")
		return
	}
	response.RespondJSON(w, http.StatusOK, status)
}

type creds struct {
	Email    string `json:"email"`
	Name     string `json:"name"`
	Password string `json:"password"`
}

func (h *AuthHandler) Register(w http.ResponseWriter, r *http.Request) {
	var in creds
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		response.RespondError(w, http.StatusBadRequest, "bad json")
		return
	}

	if in.Email == "" || in.Password == "" {
		response.RespondError(w, http.StatusBadRequest, "email and password required")
		return
	}
	if err := identity.ValidatePassword(in.Password); err != nil {
		response.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}

	pair, pending, err := h.service.RegisterAndIssue(in.Email, in.Name, in.Password, r.UserAgent(), clientIP(r))
	if errors.Is(err, identity.ErrRegistrationDisabled) {
		response.RespondError(w, http.StatusForbidden, "public registration is disabled on this server")
		return
	}
	if errors.Is(err, identity.ErrUserAlreadyExists) {
		response.RespondError(w, http.StatusConflict, "email already exists")
		return
	}
	if err != nil {
		log.Printf("[ERROR] register: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "internal error")
		return
	}

	if h.notificationSvc != nil {
		h.notificationSvc.PublishUserRegistered(in.Email, in.Name, "")
	}

	if pending {
		// No session yet: the emailed link signs the account in.
		response.RespondJSON(w, http.StatusAccepted, map[string]bool{"verification_required": true})
		return
	}
	response.RespondJSON(w, http.StatusCreated, pair)
}

func (h *AuthHandler) Login(w http.ResponseWriter, r *http.Request) {
	var in creds
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		response.RespondError(w, http.StatusBadRequest, "bad json")
		return
	}
	// Per-account budget: stops password guessing on one account even when the attacker rotates IPs.
	if ok, retry := loginAccountLimiter.Allow("email:" + strings.ToLower(strings.TrimSpace(in.Email))); !ok {
		middleware.WriteRateLimited(w, retry)
		return
	}

	pair, err := h.service.LoginAndIssue(in.Email, in.Password, r.UserAgent(), clientIP(r))
	if errors.Is(err, identity.ErrUserDeactivated) {
		response.RespondError(w, http.StatusForbidden, "user account is deactivated")
		return
	}
	if errors.Is(err, identity.ErrEmailNotVerified) {
		response.RespondError(w, http.StatusForbidden, "email address not verified")
		return
	}
	if errors.Is(err, identity.ErrInvalidCredentials) {
		response.RespondError(w, http.StatusUnauthorized, "invalid credentials")
		return
	}
	if err != nil {
		response.RespondError(w, http.StatusInternalServerError, "internal error")
		return
	}

	response.RespondJSON(w, http.StatusOK, pair)
}

// VerifyEmail consumes an emailed verification link and signs the account in.
// POST /v1/auth/verify-email
func (h *AuthHandler) VerifyEmail(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || strings.TrimSpace(in.Token) == "" || len(in.Token) > 256 {
		response.RespondError(w, http.StatusBadRequest, "token required")
		return
	}
	pair, err := h.service.VerifyEmail(in.Token, r.UserAgent(), clientIP(r))
	if errors.Is(err, identity.ErrInvalidVerificationToken) {
		response.RespondError(w, http.StatusBadRequest, "invalid or expired verification link")
		return
	}
	if errors.Is(err, identity.ErrUserDeactivated) {
		response.RespondError(w, http.StatusForbidden, "user account is deactivated")
		return
	}
	if err != nil {
		log.Printf("[ERROR] verify email: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "internal error")
		return
	}
	response.RespondJSON(w, http.StatusOK, pair)
}

// ResendVerification emails a new verification link. It answers the same whether or not the address has
// an account that needs one.
// POST /v1/auth/resend-verification
func (h *AuthHandler) ResendVerification(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || strings.TrimSpace(in.Email) == "" {
		response.RespondError(w, http.StatusBadRequest, "email required")
		return
	}
	if ok, retry := loginAccountLimiter.Allow("verify:" + strings.ToLower(strings.TrimSpace(in.Email))); !ok {
		middleware.WriteRateLimited(w, retry)
		return
	}
	if err := h.service.ResendVerification(in.Email); err != nil {
		log.Printf("[ERROR] resend verification: %v", err)
	}
	response.RespondJSON(w, http.StatusAccepted, map[string]bool{"sent": true})
}

func (h *AuthHandler) Refresh(w http.ResponseWriter, r *http.Request) {
	var body struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.RefreshToken == "" {
		response.RespondError(w, http.StatusUnauthorized, "no refresh")
		return
	}

	pair, err := h.service.RefreshTokens(body.RefreshToken, r.UserAgent(), clientIP(r))
	if errors.Is(err, identity.ErrInvalidRefreshToken) {
		response.RespondError(w, http.StatusUnauthorized, "invalid or expired refresh token")
		return
	}
	if err != nil {
		response.RespondError(w, http.StatusInternalServerError, "internal error")
		return
	}

	response.RespondJSON(w, http.StatusOK, pair)
}

func (h *AuthHandler) Logout(w http.ResponseWriter, r *http.Request) {
	var body struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err == nil && body.RefreshToken != "" {
		h.service.RevokeToken(body.RefreshToken)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *AuthHandler) Me(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	user, err := h.service.GetByID(claims.UserID)
	if err != nil || user == nil {
		response.RespondJSON(w, http.StatusOK, map[string]any{
			"uid":        claims.UserID,
			"email":      claims.Email,
			"name":       claims.Name,
			"avatar_url": "",
		})
		return
	}

	name := ""
	if user.Name != nil {
		name = *user.Name
	}
	avatarURL := ""
	if user.AvatarURL != nil {
		avatarURL = *user.AvatarURL
	}
	role := user.Role
	if role == "" {
		role = identity.RoleMember
	}

	resp := map[string]any{
		"uid":        user.ID,
		"email":      user.Email,
		"name":       name,
		"avatar_url": avatarURL,
		"role":       role,
		"is_admin":   role == identity.RoleAdmin,
		"is_active":  user.IsActive,
	}

	if h.rbacSvc != nil {
		if enriched, err := h.rbacSvc.GetUserWithPermissions(user.ID); err == nil && enriched != nil {
			resp["role"] = enriched.Role
			resp["is_admin"] = enriched.IsAdmin
			resp["is_active"] = enriched.IsActive
			resp["projects"] = enriched.Projects
			resp["node_permissions"] = enriched.NodePermissions
		}
	}

	response.RespondJSON(w, http.StatusOK, resp)
}

type updateProfileReq struct {
	Name      *string `json:"name"`
	AvatarURL *string `json:"avatar_url"`
}

func (h *AuthHandler) UpdateProfile(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetClaims(r.Context())
	if claims == nil {
		response.RespondError(w, http.StatusUnauthorized, "unauthorized")
		return
	}

	var req updateProfileReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		response.RespondError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	user, err := h.service.UpdateProfile(claims.UserID, req.Name, req.AvatarURL)
	if err != nil || user == nil {
		response.RespondError(w, http.StatusInternalServerError, "could not update profile")
		return
	}

	name := ""
	if user.Name != nil {
		name = *user.Name
	}
	avatarURL := ""
	if user.AvatarURL != nil {
		avatarURL = *user.AvatarURL
	}
	role := user.Role
	if role == "" {
		role = identity.RoleMember
	}

	resp := map[string]any{
		"uid":        user.ID,
		"email":      user.Email,
		"name":       name,
		"avatar_url": avatarURL,
		"role":       role,
		"is_admin":   role == identity.RoleAdmin,
		"is_active":  user.IsActive,
	}

	if h.rbacSvc != nil {
		if enriched, err := h.rbacSvc.GetUserWithPermissions(user.ID); err == nil && enriched != nil {
			resp["role"] = enriched.Role
			resp["is_admin"] = enriched.IsAdmin
			resp["is_active"] = enriched.IsActive
			resp["projects"] = enriched.Projects
			resp["node_permissions"] = enriched.NodePermissions
		}
	}

	response.RespondJSON(w, http.StatusOK, resp)
}

func (h *AuthHandler) OAuthGoogle(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IDToken string `json:"id_token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.IDToken == "" {
		response.RespondError(w, http.StatusBadRequest, "id_token required")
		return
	}

	pair, err := h.service.OAuthLoginAndIssue(body.IDToken, r.UserAgent(), clientIP(r))
	if errors.Is(err, identity.ErrRegistrationDisabled) {
		response.RespondError(w, http.StatusForbidden, "public registration is disabled on this server")
		return
	}
	if err != nil {
		log.Printf("[AUTH] OAuthGoogle error: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "internal error")
		return
	}

	response.RespondJSON(w, http.StatusOK, pair)
}

// clientIP returns the remote IP address of the request.
// middleware.TrustedRealIP (registered globally in the router) has already
// rewritten r.RemoteAddr from X-Forwarded-For / X-Real-IP, but only when the
// direct peer is listed in TRUSTED_PROXIES, so clients cannot spoof their IP.
func clientIP(r *http.Request) string {
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return ip
}

// ForgotPassword emails a password reset link. It answers the same whether or not the address has an
// account.
// POST /v1/auth/forgot-password
func (h *AuthHandler) ForgotPassword(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || strings.TrimSpace(in.Email) == "" {
		response.RespondError(w, http.StatusBadRequest, "email required")
		return
	}
	if !h.service.PasswordResetEnabled() {
		response.RespondError(w, http.StatusNotFound, identity.ErrPasswordResetUnavailable.Error())
		return
	}
	if ok, retry := loginAccountLimiter.Allow("reset:" + strings.ToLower(strings.TrimSpace(in.Email))); !ok {
		middleware.WriteRateLimited(w, retry)
		return
	}
	if err := h.service.RequestPasswordReset(in.Email); err != nil {
		log.Printf("[ERROR] forgot password: %v", err)
	}
	response.RespondJSON(w, http.StatusAccepted, map[string]bool{"sent": true})
}

// ResetPassword sets a new password with a reset link, signs out every other session and signs in.
// POST /v1/auth/reset-password
func (h *AuthHandler) ResetPassword(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Token    string `json:"token"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || strings.TrimSpace(in.Token) == "" || len(in.Token) > 256 {
		response.RespondError(w, http.StatusBadRequest, "token required")
		return
	}
	if err := identity.ValidatePassword(in.Password); err != nil {
		response.RespondError(w, http.StatusBadRequest, err.Error())
		return
	}
	pair, err := h.service.ResetPassword(in.Token, in.Password, r.UserAgent(), clientIP(r))
	switch {
	case errors.Is(err, identity.ErrPasswordResetUnavailable):
		response.RespondError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, identity.ErrInvalidResetToken):
		response.RespondError(w, http.StatusBadRequest, "invalid or expired reset link")
	case errors.Is(err, identity.ErrUserDeactivated):
		response.RespondError(w, http.StatusForbidden, "user account is deactivated")
	case err != nil:
		log.Printf("[ERROR] reset password: %v", err)
		response.RespondError(w, http.StatusInternalServerError, "internal error")
	default:
		response.RespondJSON(w, http.StatusOK, pair)
	}
}
