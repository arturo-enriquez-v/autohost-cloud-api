// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/arturo/autohost-cloud-api/internal/core/identity"
	"github.com/arturo/autohost-cloud-api/internal/handler"
	"github.com/go-chi/chi/v5"
)

const billingUser = "11111111-1111-1111-1111-111111111111"

type billingPlanRepo struct {
	identity.PlanRepository
	planOf map[string]string
}

func (b *billingPlanRepo) GetUserPlan(id string) (*identity.UserPlan, error) {
	if p, ok := b.planOf[id]; ok {
		return &identity.UserPlan{Role: identity.RoleMember, IsActive: true, Plan: &identity.Plan{ID: p}}, nil
	}
	return &identity.UserPlan{Role: identity.RoleMember, IsActive: true}, nil
}

func (b *billingPlanRepo) SetUserPlan(id string, planID *string) error {
	if id != billingUser {
		return identity.ErrUserNotFound
	}
	if planID == nil || (*planID != "free" && *planID != "pro") {
		return identity.ErrPlanNotFound
	}
	b.planOf[id] = *planID
	return nil
}

type billingAuthRepo struct{ identity.AuthRepository }

func (billingAuthRepo) FindUserByID(id string) (*identity.User, error) {
	if id != billingUser {
		return nil, nil
	}
	return &identity.User{ID: id, Email: "ana@example.com", Role: identity.RoleMember, IsActive: true}, nil
}

func TestInternalBilling_SetUserPlan(t *testing.T) {
	token := strings.Repeat("b2", 20)
	t.Setenv("BILLING_SERVICE_TOKEN", token)
	plans := &billingPlanRepo{planOf: map[string]string{billingUser: "free"}}
	h := handler.NewInternalBillingHandler(identity.NewPlanService(plans), identity.NewAuthService(billingAuthRepo{}))
	r := chi.NewRouter()
	r.Mount("/v1/internal", h.Routes())

	put := func(user, body string) (int, string) {
		req := httptest.NewRequest(http.MethodPut, "/v1/internal/users/"+user+"/plan", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code, w.Body.String()
	}

	// No plan_id (or null) is refused: it would leave the user without limits.
	for _, body := range []string{`{}`, `{"plan_id":null}`, `{"plan_id":"  "}`} {
		if code, out := put(billingUser, body); code != http.StatusBadRequest {
			t.Fatalf("body %s: %d %s", body, code, out)
		}
	}
	if plans.planOf[billingUser] != "free" {
		t.Fatalf("plan changed by a refused request: %q", plans.planOf[billingUser])
	}
	if code, _ := put(billingUser, `{"plan_id":"gold"}`); code != http.StatusBadRequest {
		t.Fatalf("unknown plan: %d", code)
	}
	if code, _ := put("22222222-2222-2222-2222-222222222222", `{"plan_id":"pro"}`); code != http.StatusNotFound {
		t.Fatalf("unknown user: %d", code)
	}
	code, out := put(billingUser, `{"plan_id":"pro"}`)
	if code != http.StatusOK || !strings.Contains(out, `"plan_id":"pro"`) || !strings.Contains(out, "ana@example.com") {
		t.Fatalf("move to pro: %d %s", code, out)
	}
}
