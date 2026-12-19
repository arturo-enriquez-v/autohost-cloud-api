// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package identity

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/platform"
	"github.com/arturo/autohost-cloud-api/internal/platform/mailer"
)

type verifyToken struct {
	user    string
	expires time.Time
	created time.Time
}

type fakeVerifyRepo struct {
	auth     *mockAuthRepo
	verified map[string]bool
	tokens   map[string]verifyToken
	now      func() time.Time
}

func (f *fakeVerifyRepo) IsEmailVerified(id string) (bool, error) { return f.verified[id], nil }
func (f *fakeVerifyRepo) MarkEmailVerified(id string) error {
	f.verified[id] = true
	for h, t := range f.tokens {
		if t.user == id {
			delete(f.tokens, h)
		}
	}
	return nil
}
func (f *fakeVerifyRepo) ReplaceVerificationToken(id, hash string, exp time.Time) error {
	for h, t := range f.tokens {
		if t.user == id {
			delete(f.tokens, h)
		}
	}
	f.tokens[hash] = verifyToken{user: id, expires: exp, created: f.now()}
	return nil
}
func (f *fakeVerifyRepo) ConsumeVerificationToken(hash string, now time.Time) (string, error) {
	t, ok := f.tokens[hash]
	if !ok || !t.expires.After(now) {
		return "", ErrInvalidVerificationToken
	}
	delete(f.tokens, hash)
	return t.user, nil
}
func (f *fakeVerifyRepo) LastVerificationSentAt(id string) (time.Time, bool, error) {
	for _, t := range f.tokens {
		if t.user == id {
			return t.created, true, nil
		}
	}
	return time.Time{}, false, nil
}
func (f *fakeVerifyRepo) ClearPassword(id string) error {
	for _, u := range f.auth.users {
		if u.ID == id {
			u.PasswordHash = nil
		}
	}
	return nil
}
func (f *fakeVerifyRepo) ResetUnverifiedAccount(id, name, hash string) error {
	for _, u := range f.auth.users {
		if u.ID == id && !f.verified[id] {
			u.Name, u.PasswordHash = &name, &hash
		}
	}
	return nil
}

type fakeSender struct{ sent []mailer.Message }

func (f *fakeSender) Send(_ context.Context, m mailer.Message) error {
	f.sent = append(f.sent, m)
	return nil
}

// link returns the token of the last email sent to an address.
func (f *fakeSender) link(t *testing.T, to string) string {
	t.Helper()
	for i := len(f.sent) - 1; i >= 0; i-- {
		if f.sent[i].To == to {
			m := regexp.MustCompile(`verify-email\?token=([0-9a-f]+)`).FindStringSubmatch(f.sent[i].Text)
			if m == nil {
				t.Fatalf("no link in %q", f.sent[i].Text)
			}
			tok, _ := url.QueryUnescape(m[1])
			return tok
		}
	}
	t.Fatalf("no email to %s", to)
	return ""
}

type verifyHarness struct {
	svc    *AuthService
	auth   *mockAuthRepo
	repo   *fakeVerifyRepo
	sender *fakeSender
	clock  time.Time
}

func newVerifyHarness(t *testing.T, required bool) *verifyHarness {
	t.Helper()
	t.Setenv("JWT_SECRET", "test-secret")
	t.Setenv("ALLOW_REGISTRATION", "true")
	t.Setenv("FRONTEND_URL", "https://panel.example.com")
	h := &verifyHarness{auth: newMockAuthRepo(), sender: &fakeSender{}, clock: time.Now()}
	h.repo = &fakeVerifyRepo{auth: h.auth, verified: map[string]bool{}, tokens: map[string]verifyToken{}, now: func() time.Time { return h.clock }}
	h.svc = NewAuthService(h.auth)
	h.svc.now = func() time.Time { return h.clock }
	if err := h.svc.ConfigureEmailVerification(h.repo, h.sender, required); err != nil {
		t.Fatal(err)
	}
	h.svc.verify.send = func(f func()) { f() }
	return h
}

func TestEmailVerification_Required(t *testing.T) {
	h := newVerifyHarness(t, true)

	// The operator's first account needs no email.
	if _, pending, err := h.svc.RegisterAndIssue("admin@example.com", "Admin", "Admin-pass-1", "", ""); err != nil || pending {
		t.Fatalf("first account: pending=%v err=%v", pending, err)
	}
	if len(h.sender.sent) != 0 {
		t.Fatalf("emailed the first account: %v", h.sender.sent)
	}

	pair, pending, err := h.svc.RegisterAndIssue("ana@example.com", "Ana", "Ana-pass-1", "", "")
	if err != nil || !pending || pair.AccessToken != "" {
		t.Fatalf("new account: pending=%v tokens=%v err=%v", pending, pair.AccessToken != "", err)
	}
	if !strings.Contains(h.sender.sent[0].Text, "https://panel.example.com/verify-email?token=") {
		t.Fatalf("link not to the panel: %s", h.sender.sent[0].Text)
	}
	if _, err := h.svc.LoginAndIssue("ana@example.com", "wrong-pass", "", ""); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong password: %v", err)
	}
	if _, err := h.svc.LoginAndIssue("ana@example.com", "Ana-pass-1", "", ""); !errors.Is(err, ErrEmailNotVerified) {
		t.Fatalf("unverified login: %v", err)
	}

	tok := h.sender.link(t, "ana@example.com")
	if pair, err := h.svc.VerifyEmail(tok, "", ""); err != nil || pair.AccessToken == "" {
		t.Fatalf("verify: %v", err)
	}
	if _, err := h.svc.VerifyEmail(tok, "", ""); !errors.Is(err, ErrInvalidVerificationToken) {
		t.Fatalf("link used twice: %v", err)
	}
	if _, err := h.svc.LoginAndIssue("ana@example.com", "Ana-pass-1", "", ""); err != nil {
		t.Fatalf("verified login: %v", err)
	}
	if _, _, err := h.svc.RegisterAndIssue("ana@example.com", "Eve", "Eve-pass-1", "", ""); !errors.Is(err, ErrUserAlreadyExists) {
		t.Fatalf("sign-up over a verified account: %v", err)
	}
}

func TestEmailVerification_LinkExpires(t *testing.T) {
	h := newVerifyHarness(t, true)
	h.svc.Register("admin@example.com", "Admin", "Admin-pass-1")
	h.svc.Register("ana@example.com", "Ana", "Ana-pass-1")
	tok := h.sender.link(t, "ana@example.com")
	h.clock = h.clock.Add(verificationLinkTTL + time.Minute)
	if _, err := h.svc.VerifyEmail(tok, "", ""); !errors.Is(err, ErrInvalidVerificationToken) {
		t.Fatalf("expired link: %v", err)
	}
}

func TestEmailVerification_Resend(t *testing.T) {
	h := newVerifyHarness(t, true)
	h.svc.Register("admin@example.com", "Admin", "Admin-pass-1")
	h.svc.Register("ana@example.com", "Ana", "Ana-pass-1")
	first := h.sender.link(t, "ana@example.com")

	// Unknown and verified addresses get nothing, and the caller cannot tell.
	for _, email := range []string{"nobody@example.com", "admin@example.com"} {
		if err := h.svc.ResendVerification(email); err != nil {
			t.Fatalf("resend to %s: %v", email, err)
		}
	}
	if len(h.sender.sent) != 1 {
		t.Fatalf("sent %d emails", len(h.sender.sent))
	}
	// At most one a minute.
	h.svc.ResendVerification("ana@example.com")
	if len(h.sender.sent) != 1 {
		t.Fatal("resent within the minute")
	}
	h.clock = h.clock.Add(2 * time.Minute)
	h.svc.ResendVerification("ana@example.com")
	if len(h.sender.sent) != 2 {
		t.Fatal("did not resend after the minute")
	}
	if _, err := h.svc.VerifyEmail(first, "", ""); !errors.Is(err, ErrInvalidVerificationToken) {
		t.Fatalf("the replaced link still works: %v", err)
	}
	if _, err := h.svc.VerifyEmail(h.sender.link(t, "ana@example.com"), "", ""); err != nil {
		t.Fatalf("new link: %v", err)
	}
}

// Someone registers the owner's address with a password of their own; the owner then signs up. The
// owner's password replaces it, so after verifying, the first registrant's password does not work.
func TestEmailVerification_SignUpReclaimsAnUnverifiedAddress(t *testing.T) {
	h := newVerifyHarness(t, true)
	h.svc.Register("admin@example.com", "Admin", "Admin-pass-1")
	if _, pending, err := h.svc.RegisterAndIssue("ana@example.com", "Eve", "Eve-pass-1", "", ""); err != nil || !pending {
		t.Fatalf("squatter: %v %v", pending, err)
	}
	if _, pending, err := h.svc.RegisterAndIssue("ana@example.com", "Ana", "Ana-pass-1", "", ""); err != nil || !pending {
		t.Fatalf("owner sign-up: pending=%v err=%v", pending, err)
	}
	if _, err := h.svc.VerifyEmail(h.sender.link(t, "ana@example.com"), "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.LoginAndIssue("ana@example.com", "Eve-pass-1", "", ""); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("squatter's password: %v", err)
	}
	if _, err := h.svc.LoginAndIssue("ana@example.com", "Ana-pass-1", "", ""); err != nil {
		t.Fatalf("owner's password: %v", err)
	}
}

// Someone registers the owner's address with a password; the owner signs in with Google, which links the
// account. The password they never set must not open it.
func TestEmailVerification_GoogleDropsAnUnverifiedPassword(t *testing.T) {
	h := newVerifyHarness(t, true)
	h.svc.Register("admin@example.com", "Admin", "Admin-pass-1")
	h.svc.Register("ana@example.com", "Eve", "Eve-pass-1")
	if _, err := h.svc.LoginOAuth("ana@example.com", "Ana", "google", "g-ana"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.LoginAndIssue("ana@example.com", "Eve-pass-1", "", ""); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("password set before Google linked the account: %v", err)
	}
	if !h.repo.verified["user-ana@example.com"] {
		t.Fatal("Google sign-in did not verify the address")
	}
	// A verified account keeps its password when it links Google.
	hash, _ := platform.HashPassword("Admin-pass-1")
	h.auth.users["admin@example.com"].PasswordHash = &hash
	h.svc.LoginOAuth("admin@example.com", "Admin", "google", "g-admin")
	if _, err := h.svc.LoginAndIssue("admin@example.com", "Admin-pass-1", "", ""); err != nil {
		t.Fatalf("verified account lost its password: %v", err)
	}
}

func TestEmailVerification_Off(t *testing.T) {
	h := newVerifyHarness(t, false)
	h.svc.Register("admin@example.com", "Admin", "Admin-pass-1")
	pair, pending, err := h.svc.RegisterAndIssue("ana@example.com", "Ana", "Ana-pass-1", "", "")
	if err != nil || pending || pair.AccessToken == "" {
		t.Fatalf("pending=%v err=%v", pending, err)
	}
	if !h.repo.verified["user-ana@example.com"] || len(h.sender.sent) != 0 {
		t.Fatal("accounts made while verification is off must count as verified, without email")
	}
	if st, _ := h.svc.GetSetupStatus(); st.EmailVerification {
		t.Fatal("setup status says verification is on")
	}
}

func TestEmailVerification_RequiresASender(t *testing.T) {
	t.Setenv("FRONTEND_URL", "https://panel.example.com")
	svc := NewAuthService(newMockAuthRepo())
	if err := svc.ConfigureEmailVerification(&fakeVerifyRepo{}, nil, true); err == nil {
		t.Fatal("required verification without SMTP was accepted")
	}
}

func TestEmailVerification_RequiresThePanelURL(t *testing.T) {
	t.Setenv("FRONTEND_URL", "")
	svc := NewAuthService(newMockAuthRepo())
	if err := svc.ConfigureEmailVerification(&fakeVerifyRepo{}, &fakeSender{}, true); err == nil {
		t.Fatal("required verification without FRONTEND_URL was accepted")
	}
}
