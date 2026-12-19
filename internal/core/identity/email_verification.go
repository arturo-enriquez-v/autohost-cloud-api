// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package identity

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"log"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/platform"
	"github.com/arturo/autohost-cloud-api/internal/platform/mailer"
)

// Email verification: with REQUIRE_EMAIL_VERIFICATION on, a self-registered account gets no session until
// its owner opens the single-use link emailed to them. The first account (the operator), accounts an
// admin creates and accounts that sign in with Google (which verifies the address) count as verified, as
// do all accounts while the requirement is off, so turning it on later locks nobody out.

var (
	ErrEmailNotVerified         = errors.New("email address not verified")
	ErrInvalidVerificationToken = errors.New("invalid or expired verification link")
)

// EmailSender delivers an email.
type EmailSender interface {
	Send(ctx context.Context, m mailer.Message) error
}

// EmailVerificationRepository stores who verified their address and the pending links.
type EmailVerificationRepository interface {
	IsEmailVerified(userID string) (bool, error)
	MarkEmailVerified(userID string) error
	// ReplaceVerificationToken stores a link for the user and drops the ones sent before.
	ReplaceVerificationToken(userID, tokenHash string, expiresAt time.Time) error
	// ConsumeVerificationToken deletes an unexpired link and returns its user; ErrInvalidVerificationToken
	// when there is none.
	ConsumeVerificationToken(tokenHash string, now time.Time) (userID string, err error)
	// LastVerificationSentAt is when the user's pending link was created; ok is false without one.
	LastVerificationSentAt(userID string) (at time.Time, ok bool, err error)
	// ClearPassword removes the password of an account, which then signs in with its OAuth provider.
	ClearPassword(userID string) error
	// ResetUnverifiedAccount replaces the name and password of an account that never verified its email.
	ResetUnverifiedAccount(userID, name, passwordHash string) error
}

const (
	verificationLinkTTL      = 24 * time.Hour
	verificationResendCooler = time.Minute
)

type emailVerification struct {
	repo     EmailVerificationRepository
	sender   EmailSender
	required bool
	// send runs a delivery; tests make it synchronous.
	send func(func())
}

// EmailVerificationRequiredFromEnv reads REQUIRE_EMAIL_VERIFICATION.
func EmailVerificationRequiredFromEnv() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("REQUIRE_EMAIL_VERIFICATION")))
	return v == "true" || v == "1" || v == "yes"
}

// ConfigureEmailVerification sets where verification state lives and, when required is true, the sender
// of the links. Requiring verification without a sender, or without FRONTEND_URL for the links, is a
// configuration error.
func (s *AuthService) ConfigureEmailVerification(repo EmailVerificationRepository, sender EmailSender, required bool) error {
	if required && sender == nil {
		return errors.New("REQUIRE_EMAIL_VERIFICATION needs an SMTP server: set SMTP_HOST, SMTP_PORT, SMTP_USERNAME, SMTP_PASSWORD and SMTP_FROM")
	}
	if required && panelURL() == "" {
		return errors.New("REQUIRE_EMAIL_VERIFICATION needs FRONTEND_URL, the panel address the verification links point to")
	}
	s.verify = &emailVerification{repo: repo, sender: sender, required: required, send: func(f func()) { go f() }}
	return nil
}

// EmailVerificationRequired reports whether new accounts must verify their address before signing in.
func (s *AuthService) EmailVerificationRequired() bool {
	return s.verify != nil && s.verify.required
}

// afterSignup marks a new account verified, or sends its link. pending is true when the account has to
// verify before it can sign in.
func (s *AuthService) afterSignup(userID, email, name string, first bool) (pending bool, err error) {
	if s.verify == nil {
		return false, nil
	}
	if first || !s.verify.required {
		return false, s.verify.repo.MarkEmailVerified(userID)
	}
	return true, s.sendVerification(userID, email, name)
}

// sendVerification stores a new link for the user and emails it in the background.
func (s *AuthService) sendVerification(userID, email, name string) error {
	token, hash, err := newLinkToken()
	if err != nil {
		return err
	}
	if err := s.verify.repo.ReplaceVerificationToken(userID, hash, s.now().Add(verificationLinkTTL)); err != nil {
		return err
	}
	msg := verificationEmail(email, name, verificationLink(token))
	s.verify.send(func() {
		if err := s.verify.sender.Send(context.Background(), msg); err != nil {
			log.Printf("[ERROR] email verification: send to user %s: %v", userID, err)
		}
	})
	return nil
}

// reclaimUnverified handles a sign-up with the address of an account that never verified it. Whoever
// registered it first may not own the inbox: the new sign-up's password replaces theirs and a new link
// goes out, so only the inbox owner can verify, and nobody can hold an address without verifying it.
// ok is false when the account is verified (or verification is off) and the sign-up must be refused.
func (s *AuthService) reclaimUnverified(existing *User, name, password string) (ok bool, err error) {
	if !s.EmailVerificationRequired() {
		return false, nil
	}
	verified, err := s.verify.repo.IsEmailVerified(existing.ID)
	if err != nil || verified {
		return false, err
	}
	hash, err := platform.HashPassword(password)
	if err != nil {
		return false, err
	}
	if err := s.verify.repo.ResetUnverifiedAccount(existing.ID, name, hash); err != nil {
		return false, err
	}
	return true, s.sendVerification(existing.ID, existing.Email, name)
}

// checkVerified returns ErrEmailNotVerified for an account that still has to verify.
func (s *AuthService) checkVerified(userID string) error {
	if !s.EmailVerificationRequired() {
		return nil
	}
	ok, err := s.verify.repo.IsEmailVerified(userID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrEmailNotVerified
	}
	return nil
}

// VerifyEmail consumes a link, marks the address verified and signs the user in.
func (s *AuthService) VerifyEmail(token, ua, ip string) (TokenPair, error) {
	if s.verify == nil || strings.TrimSpace(token) == "" {
		return TokenPair{}, ErrInvalidVerificationToken
	}
	userID, err := s.verify.repo.ConsumeVerificationToken(hashLinkToken(token), s.now())
	if err != nil {
		return TokenPair{}, err
	}
	if err := s.verify.repo.MarkEmailVerified(userID); err != nil {
		return TokenPair{}, err
	}
	user, err := s.repo.FindUserByID(userID)
	if err != nil || user == nil {
		return TokenPair{}, ErrInvalidVerificationToken
	}
	if user.Role != "" && !user.IsActive {
		return TokenPair{}, ErrUserDeactivated
	}
	return s.issueTokenPair(user, ua, ip)
}

// ResendVerification emails a new link to an account that still has to verify. It says nothing about
// whether the address has an account, and sends at most one link a minute.
func (s *AuthService) ResendVerification(email string) error {
	if !s.EmailVerificationRequired() {
		return nil
	}
	user, err := s.repo.FindUserByEmail(strings.TrimSpace(email))
	if err != nil || user == nil {
		return err
	}
	if verified, err := s.verify.repo.IsEmailVerified(user.ID); err != nil || verified {
		return err
	}
	if at, ok, err := s.verify.repo.LastVerificationSentAt(user.ID); err != nil {
		return err
	} else if ok && s.now().Sub(at) < verificationResendCooler {
		return nil
	}
	name := ""
	if user.Name != nil {
		name = *user.Name
	}
	return s.sendVerification(user.ID, user.Email, name)
}

// trustOAuthEmail runs when a provider that verifies addresses (Google) signs in an account. An
// existing account whose address was never verified may have been registered by someone else with a
// password of theirs, waiting for the owner to link it: that password goes before the owner gets in.
func (s *AuthService) trustOAuthEmail(existing *User) error {
	if s.verify == nil || existing == nil {
		return nil
	}
	verified, err := s.verify.repo.IsEmailVerified(existing.ID)
	if err != nil {
		return err
	}
	if !verified && existing.PasswordHash != nil {
		if err := s.verify.repo.ClearPassword(existing.ID); err != nil {
			return err
		}
		existing.PasswordHash = nil
	}
	return s.verify.repo.MarkEmailVerified(existing.ID)
}

// newLinkToken returns a random single-use token for an emailed link and the hash that is stored.
func newLinkToken() (token, hash string, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", fmt.Errorf("link token: %w", err)
	}
	token = hex.EncodeToString(b)
	return token, hashLinkToken(token), nil
}

func hashLinkToken(token string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return hex.EncodeToString(sum[:])
}

// panelURL is the address of the panel that emailed links point to: the first FRONTEND_URL.
func panelURL() string {
	return strings.TrimRight(strings.TrimSpace(strings.Split(os.Getenv("FRONTEND_URL"), ",")[0]), "/")
}

// panelLink is a panel page carrying an emailed link's token.
func panelLink(page, token string) string {
	return panelURL() + page + "?token=" + url.QueryEscape(token)
}

// verificationLink is the panel page that verifies the token.
func verificationLink(token string) string {
	return panelLink("/verify-email", token)
}

func verificationEmail(to, name, link string) mailer.Message {
	greeting := "Hi,"
	if n := strings.TrimSpace(name); n != "" {
		greeting = "Hi " + n + ","
	}
	text := greeting + "\n\nConfirm your email address to start using AutoHost:\n\n" + link +
		"\n\nThe link works once and expires in 24 hours. If you did not create an account, ignore this email.\n"
	h := `<!doctype html><html><body style="font-family:system-ui,-apple-system,Segoe UI,sans-serif;color:#111;line-height:1.5">` +
		`<p>` + html.EscapeString(greeting) + `</p>` +
		`<p>Confirm your email address to start using AutoHost:</p>` +
		`<p><a href="` + html.EscapeString(link) + `" style="display:inline-block;padding:10px 18px;background:#2563eb;color:#fff;border-radius:6px;text-decoration:none">Confirm email</a></p>` +
		`<p style="color:#555;font-size:13px">Or open this link: ` + html.EscapeString(link) + `</p>` +
		`<p style="color:#555;font-size:13px">The link works once and expires in 24 hours. If you did not create an account, ignore this email.</p>` +
		`</body></html>`
	return mailer.Message{To: to, Subject: "Confirm your email for AutoHost", Text: text, HTML: h}
}
