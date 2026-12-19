// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package identity

import (
	"context"
	"errors"
	"html"
	"log"
	"strings"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/platform"
	"github.com/arturo/autohost-cloud-api/internal/platform/mailer"
)

// Password reset: whoever can read an account's inbox can set a new password through a single-use link
// emailed to it. Setting it signs out every other session, and proves the address, so it also verifies
// it. It needs an SMTP server; without one the feature is off and the panel hides it.

var (
	ErrPasswordResetUnavailable = errors.New("password reset is not available on this server")
	ErrInvalidResetToken        = errors.New("invalid or expired reset link")
	ErrWeakPassword             = errors.New("password must be 8 to 72 characters")
)

// PasswordResetRepository stores the pending reset links and applies a reset.
type PasswordResetRepository interface {
	// ReplaceResetToken stores a link for the user and drops the ones sent before.
	ReplaceResetToken(userID, tokenHash string, expiresAt time.Time) error
	// LastResetSentAt is when the user's pending link was created; ok is false without one.
	LastResetSentAt(userID string) (at time.Time, ok bool, err error)
	// ConsumeResetToken deletes an unexpired link and returns its user; ErrInvalidResetToken when there
	// is none.
	ConsumeResetToken(tokenHash string, now time.Time) (userID string, err error)
	// ResetPassword sets the password, marks the email verified, revokes the user's refresh tokens and
	// drops their pending links, in one transaction.
	ResetPassword(userID, passwordHash string) error
}

const (
	resetLinkTTL      = time.Hour
	resetResendCooler = time.Minute
	minPasswordLength = 8
	maxPasswordLength = 72 // bcrypt ignores what comes after 72 bytes
)

type passwordReset struct {
	repo   PasswordResetRepository
	sender EmailSender
	// send runs a delivery; tests make it synchronous.
	send func(func())
}

// ValidatePassword checks the length of a new password.
func ValidatePassword(password string) error {
	if n := len(password); n < minPasswordLength || n > maxPasswordLength {
		return ErrWeakPassword
	}
	return nil
}

// ConfigurePasswordReset turns password reset on when there is a sender and a panel address for the
// links; otherwise it stays off.
func (s *AuthService) ConfigurePasswordReset(repo PasswordResetRepository, sender EmailSender) {
	if sender == nil || panelURL() == "" {
		if sender != nil {
			log.Printf("[WARN] password reset disabled: FRONTEND_URL is not set")
		}
		s.reset = nil
		return
	}
	s.reset = &passwordReset{repo: repo, sender: sender, send: func(f func()) { go f() }}
}

// PasswordResetEnabled reports whether users can reset a forgotten password.
func (s *AuthService) PasswordResetEnabled() bool {
	return s.reset != nil
}

// RequestPasswordReset emails a reset link to the account with this address. It says nothing about
// whether the address has an account, and sends at most one link a minute.
func (s *AuthService) RequestPasswordReset(email string) error {
	if s.reset == nil {
		return ErrPasswordResetUnavailable
	}
	user, err := s.repo.FindUserByEmail(strings.TrimSpace(email))
	if err != nil || user == nil {
		return err
	}
	if user.Role != "" && !user.IsActive {
		return nil
	}
	if at, ok, err := s.reset.repo.LastResetSentAt(user.ID); err != nil {
		return err
	} else if ok && s.now().Sub(at) < resetResendCooler {
		return nil
	}
	token, hash, err := newLinkToken()
	if err != nil {
		return err
	}
	if err := s.reset.repo.ReplaceResetToken(user.ID, hash, s.now().Add(resetLinkTTL)); err != nil {
		return err
	}
	name := ""
	if user.Name != nil {
		name = *user.Name
	}
	msg := resetEmail(user.Email, name, panelLink("/reset-password", token))
	s.reset.send(func() {
		if err := s.reset.sender.Send(context.Background(), msg); err != nil {
			log.Printf("[ERROR] password reset: send to user %s: %v", user.ID, err)
		}
	})
	return nil
}

// ResetPassword consumes a link, sets the new password, signs out every session and signs the user in.
func (s *AuthService) ResetPassword(token, password, ua, ip string) (TokenPair, error) {
	if s.reset == nil {
		return TokenPair{}, ErrPasswordResetUnavailable
	}
	if err := ValidatePassword(password); err != nil {
		return TokenPair{}, err
	}
	if strings.TrimSpace(token) == "" {
		return TokenPair{}, ErrInvalidResetToken
	}
	userID, err := s.reset.repo.ConsumeResetToken(hashLinkToken(token), s.now())
	if err != nil {
		return TokenPair{}, err
	}
	user, err := s.repo.FindUserByID(userID)
	if err != nil || user == nil {
		return TokenPair{}, ErrInvalidResetToken
	}
	if user.Role != "" && !user.IsActive {
		return TokenPair{}, ErrUserDeactivated
	}
	hash, err := platform.HashPassword(password)
	if err != nil {
		return TokenPair{}, err
	}
	if err := s.reset.repo.ResetPassword(userID, hash); err != nil {
		return TokenPair{}, err
	}
	return s.issueTokenPair(user, ua, ip)
}

func resetEmail(to, name, link string) mailer.Message {
	greeting := "Hi,"
	if n := strings.TrimSpace(name); n != "" {
		greeting = "Hi " + n + ","
	}
	text := greeting + "\n\nSomeone asked to reset the password of your AutoHost account. Set a new one here:\n\n" + link +
		"\n\nThe link works once and expires in 1 hour. Setting a new password signs out your other sessions." +
		" If you did not ask for it, ignore this email: your password stays the same.\n"
	h := `<!doctype html><html><body style="font-family:system-ui,-apple-system,Segoe UI,sans-serif;color:#111;line-height:1.5">` +
		`<p>` + html.EscapeString(greeting) + `</p>` +
		`<p>Someone asked to reset the password of your AutoHost account. Set a new one here:</p>` +
		`<p><a href="` + html.EscapeString(link) + `" style="display:inline-block;padding:10px 18px;background:#2563eb;color:#fff;border-radius:6px;text-decoration:none">Set a new password</a></p>` +
		`<p style="color:#555;font-size:13px">Or open this link: ` + html.EscapeString(link) + `</p>` +
		`<p style="color:#555;font-size:13px">The link works once and expires in 1 hour. Setting a new password signs out your other sessions. If you did not ask for it, ignore this email: your password stays the same.</p>` +
		`</body></html>`
	return mailer.Message{To: to, Subject: "Reset your AutoHost password", Text: text, HTML: h}
}
