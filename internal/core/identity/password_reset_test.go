// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package identity

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

type fakeResetRepo struct {
	verify  *fakeVerifyRepo
	tokens  map[string]verifyToken
	revoked map[string]bool
}

func (f *fakeResetRepo) ReplaceResetToken(id, hash string, exp time.Time) error {
	f.dropTokens(id)
	f.tokens[hash] = verifyToken{user: id, expires: exp, created: f.verify.now()}
	return nil
}
func (f *fakeResetRepo) LastResetSentAt(id string) (time.Time, bool, error) {
	for _, t := range f.tokens {
		if t.user == id {
			return t.created, true, nil
		}
	}
	return time.Time{}, false, nil
}
func (f *fakeResetRepo) ConsumeResetToken(hash string, now time.Time) (string, error) {
	t, ok := f.tokens[hash]
	if !ok || !t.expires.After(now) {
		return "", ErrInvalidResetToken
	}
	delete(f.tokens, hash)
	return t.user, nil
}
func (f *fakeResetRepo) ResetPassword(id, hash string) error {
	for _, u := range f.verify.auth.users {
		if u.ID == id {
			u.PasswordHash = &hash
		}
	}
	f.verify.MarkEmailVerified(id)
	f.revoked[id] = true
	f.dropTokens(id)
	return nil
}
func (f *fakeResetRepo) dropTokens(id string) {
	for h, t := range f.tokens {
		if t.user == id {
			delete(f.tokens, h)
		}
	}
}

func newResetHarness(t *testing.T) (*verifyHarness, *fakeResetRepo) {
	t.Helper()
	h := newVerifyHarness(t, true)
	r := &fakeResetRepo{verify: h.repo, tokens: map[string]verifyToken{}, revoked: map[string]bool{}}
	h.svc.ConfigurePasswordReset(r, h.sender)
	h.svc.reset.send = func(f func()) { f() }
	return h, r
}

// resetLink returns the token of the last reset email sent to an address.
func resetLink(t *testing.T, h *verifyHarness, to string) string {
	t.Helper()
	for i := len(h.sender.sent) - 1; i >= 0; i-- {
		if m := h.sender.sent[i]; m.To == to && strings.Contains(m.Subject, "password") {
			sub := regexp.MustCompile(`https://panel\.example\.com/reset-password\?token=([0-9a-f]+)`).FindStringSubmatch(m.Text)
			if sub == nil {
				t.Fatalf("no reset link in %q", m.Text)
			}
			tok, _ := url.QueryUnescape(sub[1])
			return tok
		}
	}
	t.Fatalf("no reset email to %s", to)
	return ""
}

func TestPasswordReset_SetsANewPassword(t *testing.T) {
	h, r := newResetHarness(t)
	h.svc.Register("admin@example.com", "Admin", "Admin-pass-1")

	if err := h.svc.RequestPasswordReset("admin@example.com"); err != nil {
		t.Fatal(err)
	}
	tok := resetLink(t, h, "admin@example.com")

	// A weak password is refused before the link is spent.
	if _, err := h.svc.ResetPassword(tok, "short", "", ""); !errors.Is(err, ErrWeakPassword) {
		t.Fatalf("weak password: %v", err)
	}
	pair, err := h.svc.ResetPassword(tok, "New-pass-123", "", "")
	if err != nil || pair.AccessToken == "" {
		t.Fatalf("reset: %v", err)
	}
	if !r.revoked["user-admin@example.com"] {
		t.Fatal("other sessions were not signed out")
	}
	if _, err := h.svc.ResetPassword(tok, "Other-pass-123", "", ""); !errors.Is(err, ErrInvalidResetToken) {
		t.Fatalf("link used twice: %v", err)
	}
	if _, err := h.svc.LoginAndIssue("admin@example.com", "Admin-pass-1", "", ""); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("old password still works: %v", err)
	}
	if _, err := h.svc.LoginAndIssue("admin@example.com", "New-pass-123", "", ""); err != nil {
		t.Fatalf("new password: %v", err)
	}
}

func TestPasswordReset_UnknownAddressAndCooldown(t *testing.T) {
	h, _ := newResetHarness(t)
	h.svc.Register("admin@example.com", "Admin", "Admin-pass-1")

	if err := h.svc.RequestPasswordReset("nobody@example.com"); err != nil {
		t.Fatalf("unknown address: %v", err)
	}
	if len(h.sender.sent) != 0 {
		t.Fatalf("emailed an unknown address: %v", h.sender.sent)
	}
	h.svc.RequestPasswordReset("admin@example.com")
	h.svc.RequestPasswordReset("admin@example.com")
	if len(h.sender.sent) != 1 {
		t.Fatalf("sent %d emails within a minute", len(h.sender.sent))
	}
	first := resetLink(t, h, "admin@example.com")
	h.clock = h.clock.Add(resetResendCooler + time.Second)
	h.svc.RequestPasswordReset("admin@example.com")
	if len(h.sender.sent) != 2 {
		t.Fatalf("no new email after the cooldown")
	}
	// The new link replaces the old one.
	if _, err := h.svc.ResetPassword(first, "New-pass-123", "", ""); !errors.Is(err, ErrInvalidResetToken) {
		t.Fatalf("replaced link still works: %v", err)
	}
}

func TestPasswordReset_LinkExpires(t *testing.T) {
	h, _ := newResetHarness(t)
	h.svc.Register("admin@example.com", "Admin", "Admin-pass-1")
	h.svc.RequestPasswordReset("admin@example.com")
	tok := resetLink(t, h, "admin@example.com")
	h.clock = h.clock.Add(resetLinkTTL + time.Minute)
	if _, err := h.svc.ResetPassword(tok, "New-pass-123", "", ""); !errors.Is(err, ErrInvalidResetToken) {
		t.Fatalf("expired link: %v", err)
	}
}

func TestPasswordReset_DeactivatedAccount(t *testing.T) {
	h, _ := newResetHarness(t)
	h.svc.Register("admin@example.com", "Admin", "Admin-pass-1")
	h.svc.RequestPasswordReset("admin@example.com")
	tok := resetLink(t, h, "admin@example.com")

	u := h.auth.users["admin@example.com"]
	u.Role, u.IsActive = "admin", false
	if _, err := h.svc.ResetPassword(tok, "New-pass-123", "", ""); !errors.Is(err, ErrUserDeactivated) {
		t.Fatalf("deactivated account reset: %v", err)
	}
	h.clock = h.clock.Add(resetResendCooler + time.Second)
	sent := len(h.sender.sent)
	h.svc.RequestPasswordReset("admin@example.com")
	if len(h.sender.sent) != sent {
		t.Fatal("emailed a reset link to a deactivated account")
	}
}

// Someone signs up with an address they do not own and never verifies it. The inbox owner resets the
// password: the account becomes theirs and verified, and the squatter's password stops working.
func TestPasswordReset_OwnerTakesBackAnUnverifiedAddress(t *testing.T) {
	h, _ := newResetHarness(t)
	h.svc.Register("admin@example.com", "Admin", "Admin-pass-1")
	if _, pending, err := h.svc.RegisterAndIssue("ana@example.com", "Eve", "Eve-pass-1", "", ""); err != nil || !pending {
		t.Fatalf("squatter sign-up: pending=%v err=%v", pending, err)
	}

	h.svc.RequestPasswordReset("ana@example.com")
	if _, err := h.svc.ResetPassword(resetLink(t, h, "ana@example.com"), "Ana-pass-123", "", ""); err != nil {
		t.Fatalf("owner reset: %v", err)
	}
	if _, err := h.svc.LoginAndIssue("ana@example.com", "Eve-pass-1", "", ""); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("squatter password still works: %v", err)
	}
	if _, err := h.svc.LoginAndIssue("ana@example.com", "Ana-pass-123", "", ""); err != nil {
		t.Fatalf("owner sign-in after reset: %v", err)
	}
}

func TestPasswordReset_OffWithoutSMTPOrPanelURL(t *testing.T) {
	h, r := newResetHarness(t)
	h.svc.ConfigurePasswordReset(r, nil)
	if h.svc.PasswordResetEnabled() {
		t.Fatal("enabled without a sender")
	}
	if err := h.svc.RequestPasswordReset("admin@example.com"); !errors.Is(err, ErrPasswordResetUnavailable) {
		t.Fatalf("request without SMTP: %v", err)
	}
	if _, err := h.svc.ResetPassword("x", "New-pass-123", "", ""); !errors.Is(err, ErrPasswordResetUnavailable) {
		t.Fatalf("reset without SMTP: %v", err)
	}
	t.Setenv("FRONTEND_URL", "")
	h.svc.ConfigurePasswordReset(r, h.sender)
	if h.svc.PasswordResetEnabled() {
		t.Fatal("enabled without FRONTEND_URL")
	}
}
