// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package identity

import (
	"errors"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/platform"
)

var (
	ErrInvalidCredentials   = errors.New("invalid credentials")
	ErrUserAlreadyExists    = errors.New("user already exists")
	ErrInvalidRefreshToken  = errors.New("invalid or expired refresh token")
	ErrRegistrationDisabled = errors.New("public registration is disabled")
)

// SetupStatus describes the onboarding and registration state of this self-hosted instance.
type SetupStatus struct {
	NeedsSetup         bool `json:"needs_setup"`
	AllowRegistration  bool `json:"allow_registration"`
	GoogleOAuthEnabled bool `json:"google_oauth_enabled"`
	// EmailVerification is true when new accounts must confirm their address before signing in.
	EmailVerification bool `json:"email_verification"`
	// PasswordReset is true when users can reset a forgotten password by email.
	PasswordReset bool `json:"password_reset"`
}

// TokenPair holds the access and refresh tokens issued after authentication.
type TokenPair struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
}

// User representa un usuario del sistema.
type User struct {
	ID              string    `db:"id"`
	Email           string    `db:"email"`
	Name            *string   `db:"name"`
	AvatarURL       *string   `db:"avatar_url"`
	Role            string    `db:"role"`
	IsActive        bool      `db:"is_active"`
	CreatedBy       *string   `db:"created_by"`
	PasswordHash    *string   `db:"password_hash"`
	OAuthProvider   *string   `db:"oauth_provider"`
	OAuthProviderID *string   `db:"oauth_provider_id"`
	CreatedAt       time.Time `db:"created_at"`
	UpdatedAt       time.Time `db:"updated_at"`
}

// AuthRepository define las operaciones de persistencia para usuarios.
type AuthRepository interface {
	CreateUser(email, name, passwordHash string) (string, error)
	FindUserByEmail(email string) (*User, error)
	FindUserByID(id string) (*User, error)
	FindOrCreateOAuthUser(email, name, provider, providerID string) (*User, error)
	UpdateUserProfile(userID string, name, avatarURL *string) (*User, error)
	StoreRefreshToken(userID, tokenHash, userAgent, ip string) error
	RevokeRefreshToken(userID, tokenHash string) error
	FindRefreshToken(tokenHash string) (userID string, err error)
	ConsumeRefreshToken(tokenHash string) (userID string, err error)
	CountUsers() (int, error)
	FindFirstUser() (*User, error)
}

// AuthService encapsula la lógica de negocio de autenticación.
type AuthService struct {
	repo               AuthRepository
	onFirstUserCreated func(userID string)

	// signupMu serializes account creation so the "first user becomes admin" check (CountUsers == 0) and
	// the insert cannot interleave between two concurrent sign-ups. Per-process only.
	signupMu sync.Mutex

	// refreshMu serializes refresh rotations so concurrent requests presenting the same token
	// (parallel navigations, several tabs) resolve deterministically through refreshGrace.
	refreshMu sync.Mutex
	// refreshGrace maps a just-consumed refresh token hash to the pair issued for it. A request that
	// re-presents the same token within refreshGracePeriod gets that pair instead of failing and logging
	// the user out. Per-process only.
	refreshGrace map[string]refreshGraceEntry
	now          func() time.Time

	// verify is the email verification setup (ConfigureEmailVerification); nil leaves it out.
	verify *emailVerification
	// reset is the password reset setup (ConfigurePasswordReset); nil turns it off.
	reset *passwordReset
}

// refreshGracePeriod is how long a consumed refresh token may be re-presented to receive the same rotated pair.
const refreshGracePeriod = 30 * time.Second

type refreshGraceEntry struct {
	pair      TokenPair
	expiresAt time.Time
}

func NewAuthService(repo AuthRepository) *AuthService {
	return &AuthService{repo: repo, refreshGrace: make(map[string]refreshGraceEntry), now: time.Now}
}

// SetOnFirstUserCreated registers a callback invoked when the initial admin account is created.
func (s *AuthService) SetOnFirstUserCreated(fn func(userID string)) {
	s.onFirstUserCreated = fn
}

func isRegistrationExplicitlyAllowed() bool {
	val := strings.ToLower(strings.TrimSpace(os.Getenv("ALLOW_REGISTRATION")))
	return val == "true" || val == "1" || val == "yes"
}

// GetSetupStatus returns whether the instance requires initial admin setup and whether public signups are allowed.
func (s *AuthService) GetSetupStatus() (*SetupStatus, error) {
	count, err := s.repo.CountUsers()
	if err != nil {
		return nil, err
	}
	needsSetup := count == 0
	return &SetupStatus{
		NeedsSetup:         needsSetup,
		AllowRegistration:  needsSetup || isRegistrationExplicitlyAllowed(),
		GoogleOAuthEnabled: strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_ID")) != "",
		EmailVerification:  s.EmailVerificationRequired(),
		PasswordReset:      s.PasswordResetEnabled(),
	}, nil
}

// GetFirstUser returns the earliest registered user (typically the self-hosted admin).
func (s *AuthService) GetFirstUser() (*User, error) {
	return s.repo.FindFirstUser()
}

func (s *AuthService) issueTokenPair(user *User, ua, ip string) (TokenPair, error) {
	name := ""
	if user.Name != nil {
		name = *user.Name
	}
	role := user.Role
	if role == "" {
		role = RoleMember
	}
	access, err := platform.SignAccessToken(user.ID, user.Email, name, role)
	if err != nil {
		return TokenPair{}, err
	}
	rt, rtHash := platform.MakeRefreshPair()
	if err := s.repo.StoreRefreshToken(user.ID, rtHash, ua, ip); err != nil {
		return TokenPair{}, err
	}
	return TokenPair{AccessToken: access, RefreshToken: rt}, nil
}

// Register registra un nuevo usuario.
// En modo self-hosted, permite el registro libre del primer usuario (Setup Wizard)
// y bloquea registros posteriores a menos que ALLOW_REGISTRATION=true.
func (s *AuthService) Register(email, name, password string) (userID string, err error) {
	userID, _, err = s.register(email, name, password)
	return userID, err
}

// register creates the account; pending is true when it must verify its email before signing in.
func (s *AuthService) register(email, name, password string) (userID string, pending bool, err error) {
	s.signupMu.Lock()
	defer s.signupMu.Unlock()

	count, err := s.repo.CountUsers()
	if err != nil {
		return "", false, err
	}
	if count > 0 && !isRegistrationExplicitlyAllowed() {
		return "", false, ErrRegistrationDisabled
	}

	existing, _ := s.repo.FindUserByEmail(email)
	if existing != nil {
		if ok, err := s.reclaimUnverified(existing, name, password); err != nil {
			return "", false, err
		} else if ok {
			return existing.ID, true, nil
		}
		return "", false, ErrUserAlreadyExists
	}

	hash, err := platform.HashPassword(password)
	if err != nil {
		return "", false, err
	}

	id, err := s.repo.CreateUser(email, name, hash)
	if err != nil {
		return "", false, err
	}

	if count == 0 && s.onFirstUserCreated != nil {
		s.onFirstUserCreated(id)
	}

	pending, err = s.afterSignup(id, email, name, count == 0)
	if err != nil {
		return "", false, err
	}
	return id, pending, nil
}

// RegisterAndIssue creates an account and signs it in. When the account must verify its email first,
// pending is true and no tokens are issued: the link it was sent signs it in.
func (s *AuthService) RegisterAndIssue(email, name, password, ua, ip string) (pair TokenPair, pending bool, err error) {
	userID, pending, err := s.register(email, name, password)
	if err != nil || pending {
		return TokenPair{}, pending, err
	}
	role := RoleMember
	if u, _ := s.repo.FindUserByID(userID); u != nil && u.Role != "" {
		role = u.Role
	} else if count, err := s.repo.CountUsers(); err == nil && count == 1 {
		role = RoleAdmin
	}
	access, err := platform.SignAccessToken(userID, email, name, role)
	if err != nil {
		return TokenPair{}, false, err
	}
	rt, rtHash := platform.MakeRefreshPair()
	if err := s.repo.StoreRefreshToken(userID, rtHash, ua, ip); err != nil {
		return TokenPair{}, false, err
	}
	return TokenPair{AccessToken: access, RefreshToken: rt}, false, nil
}

// Login autentica a un usuario con email y contraseña.
func (s *AuthService) Login(email, password string) (*User, error) {
	user, err := s.repo.FindUserByEmail(email)
	if err != nil || user == nil {
		return nil, ErrInvalidCredentials
	}

	if user.Role != "" && !user.IsActive {
		return nil, ErrUserDeactivated
	}

	if user.PasswordHash == nil {
		return nil, ErrInvalidCredentials
	}

	if err := platform.CheckPassword(*user.PasswordHash, password); err != nil {
		return nil, ErrInvalidCredentials
	}
	// Only once the password is right, so the answer says nothing about accounts to someone guessing.
	if err := s.checkVerified(user.ID); err != nil {
		return nil, err
	}

	return user, nil
}

// LoginAndIssue autentica con email/password y emite tokens.
func (s *AuthService) LoginAndIssue(email, password, ua, ip string) (TokenPair, error) {
	user, err := s.Login(email, password)
	if err != nil {
		return TokenPair{}, err
	}
	return s.issueTokenPair(user, ua, ip)
}

// RefreshTokens rota el refresh token y emite un nuevo par.
func (s *AuthService) RefreshTokens(oldPlain, ua, ip string) (TokenPair, error) {
	oldHash := platform.HashRefreshToken(oldPlain)

	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()

	now := s.now()
	for h, e := range s.refreshGrace {
		if now.After(e.expiresAt) {
			delete(s.refreshGrace, h)
		}
	}
	if e, ok := s.refreshGrace[oldHash]; ok {
		return e.pair, nil
	}

	// Atomically consume the old token: an expired, revoked or already-used token is rejected.
	userID, err := s.repo.ConsumeRefreshToken(oldHash)
	if err != nil {
		return TokenPair{}, ErrInvalidRefreshToken
	}

	user, err := s.repo.FindUserByID(userID)
	if err != nil || user == nil {
		return TokenPair{}, ErrInvalidRefreshToken
	}
	if user.Role != "" && !user.IsActive {
		return TokenPair{}, ErrInvalidRefreshToken
	}

	pair, err := s.issueTokenPair(user, ua, ip)
	if err != nil {
		return TokenPair{}, err
	}
	s.refreshGrace[oldHash] = refreshGraceEntry{pair: pair, expiresAt: now.Add(refreshGracePeriod)}
	return pair, nil
}

// RevokeToken revoca un refresh token si existe.
func (s *AuthService) RevokeToken(plainToken string) {
	hash := platform.HashRefreshToken(plainToken)
	userID, err := s.repo.FindRefreshToken(hash)
	if err != nil {
		return
	}
	_ = s.repo.RevokeRefreshToken(userID, hash)
}

// LoginOAuth busca o crea un usuario mediante proveedor OAuth y emite tokens.
// Si ya existe un usuario administrador y ALLOW_REGISTRATION no está activo,
// permite iniciar sesión a cuentas existentes pero bloquea el alta de cuentas nuevas.
func (s *AuthService) LoginOAuth(email, name, provider, providerID string) (*User, error) {
	existing, _ := s.repo.FindUserByEmail(email)
	if existing != nil {
		if err := s.trustOAuthEmail(existing); err != nil {
			return nil, err
		}
		return s.repo.FindOrCreateOAuthUser(email, name, provider, providerID)
	}

	s.signupMu.Lock()
	defer s.signupMu.Unlock()

	count, err := s.repo.CountUsers()
	if err != nil {
		return nil, err
	}
	if count > 0 && !isRegistrationExplicitlyAllowed() {
		return nil, ErrRegistrationDisabled
	}

	user, err := s.repo.FindOrCreateOAuthUser(email, name, provider, providerID)
	if err != nil {
		return nil, err
	}

	if count == 0 && user != nil && s.onFirstUserCreated != nil {
		s.onFirstUserCreated(user.ID)
	}
	if user != nil && s.verify != nil {
		if err := s.verify.repo.MarkEmailVerified(user.ID); err != nil {
			return nil, err
		}
	}

	return user, nil
}

// OAuthLoginAndIssue verifica un ID token de Google y emite tokens.
func (s *AuthService) OAuthLoginAndIssue(idToken, ua, ip string) (TokenPair, error) {
	claims, err := platform.VerifyGoogleIDToken(idToken)
	if err != nil {
		return TokenPair{}, err
	}

	user, err := s.LoginOAuth(claims.Email, claims.Name, "google", claims.Sub)
	if err != nil {
		return TokenPair{}, err
	}

	return s.issueTokenPair(user, ua, ip)
}

// GetByID returns the user with the given ID.
func (s *AuthService) GetByID(id string) (*User, error) {
	return s.repo.FindUserByID(id)
}

// UpdateProfile updates the user's name and/or avatar_url.
func (s *AuthService) UpdateProfile(userID string, name, avatarURL *string) (*User, error) {
	return s.repo.UpdateUserProfile(userID, name, avatarURL)
}
