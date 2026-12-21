// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/platform/billingticket"
	"github.com/go-chi/chi/v5"
)

const linkUser = "33333333-3333-3333-3333-333333333333"

type linkPlanRepo struct{ identity.PlanRepository }

func (linkPlanRepo) GetUserPlan(string) (*identity.UserPlan, error) {
	return &identity.UserPlan{Role: identity.RoleMember, IsActive: true, Plan: &identity.Plan{ID: "free"}}, nil
}

func (linkPlanRepo) GetPlan(id string) (*identity.Plan, error) {
	if id != "pro" {
		return nil, identity.ErrPlanNotFound
	}
	return &identity.Plan{ID: id}, nil
}

type linkAuthRepo struct {
	identity.AuthRepository
	active bool
}

func (a linkAuthRepo) FindUserByID(id string) (*identity.User, error) {
	if id != linkUser {
		return nil, nil
	}
	return &identity.User{ID: id, Email: "ana@example.com", Role: identity.RoleMember, IsActive: a.active}, nil
}

func newLinkRouter(active bool) http.Handler {
	h := NewInternalBillingHandler(identity.NewPlanService(linkPlanRepo{}), identity.NewAuthService(linkAuthRepo{active: active}))
	r := chi.NewRouter()
	r.Mount("/v1/billing", h.LinkRoutes())
	return r
}

func postLink(t *testing.T, r http.Handler, auth, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/billing/link", strings.NewReader(body))
	if auth != "" {
		req.Header.Set("Authorization", "Bearer "+auth)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestBillingLink_OffWithoutConfig(t *testing.T) {
	tok := migrationToken(t, linkUser)
	t.Setenv("BILLING_SERVICE_TOKEN", strings.Repeat("k", 40))
	t.Setenv("BILLING_URL", "")
	if w := postLink(t, newLinkRouter(true), tok, `{"action":"portal"}`); w.Code != http.StatusNotFound {
		t.Fatalf("without BILLING_URL = %d, want 404", w.Code)
	}
	t.Setenv("BILLING_URL", "https://billing.example.com")
	t.Setenv("BILLING_SERVICE_TOKEN", "")
	if w := postLink(t, newLinkRouter(true), tok, `{"action":"portal"}`); w.Code != http.StatusNotFound {
		t.Fatalf("without BILLING_SERVICE_TOKEN = %d, want 404", w.Code)
	}
	if err := CheckBillingLinkConfig(); err == nil {
		t.Fatal("BILLING_URL without a token must not start")
	}
}

func TestBillingLink_SignsTheCaller(t *testing.T) {
	secret := strings.Repeat("k", 40)
	t.Setenv("BILLING_SERVICE_TOKEN", secret)
	t.Setenv("BILLING_URL", "https://billing.example.com/")
	r := newLinkRouter(true)

	if w := postLink(t, r, "", `{"action":"portal"}`); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d, want 401", w.Code)
	}
	tok := migrationToken(t, linkUser)
	for body, want := range map[string]int{
		`{"action":"checkout"}`:                  http.StatusBadRequest,
		`{"action":"checkout","plan_id":"gold"}`: http.StatusBadRequest,
		`{"action":"refund"}`:                    http.StatusBadRequest,
		`not json`:                               http.StatusBadRequest,
	} {
		if w := postLink(t, r, tok, body); w.Code != want {
			t.Errorf("%s = %d %s, want %d", body, w.Code, w.Body.String(), want)
		}
	}

	w := postLink(t, r, tok, `{"action":"checkout","plan_id":"pro"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("checkout = %d %s", w.Code, w.Body.String())
	}
	var out billingLinkResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(out.URL)
	if err != nil || u.Host != "billing.example.com" || u.Path != "/start" {
		t.Fatalf("url = %q", out.URL)
	}
	c, err := billingticket.Verify(secret, u.Query().Get("ticket"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if c.UserID != linkUser || c.Email != "ana@example.com" || c.PlanID != "free" || c.Action != "checkout" || c.Target != "pro" {
		t.Fatalf("claims = %+v", c)
	}

	if w := postLink(t, newLinkRouter(false), tok, `{"action":"portal"}`); w.Code != http.StatusForbidden {
		t.Fatalf("disabled account = %d, want 403", w.Code)
	}
}
