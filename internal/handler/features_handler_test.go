// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFeaturesHandler_ListsExperimental(t *testing.T) {
	for env, want := range map[string]bool{"": false, "all": true} {
		t.Setenv("EXPERIMENTAL_FEATURES", env)
		rec := httptest.NewRecorder()
		NewFeaturesHandler().Get(rec, httptest.NewRequest(http.MethodGet, "/v1/features", nil))
		var body struct {
			Experimental map[string]bool `json:"experimental"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil {
			t.Fatalf("EXPERIMENTAL_FEATURES=%q: %d %s", env, rec.Code, rec.Body.String())
		}
		if got, ok := body.Experimental["clusters"]; !ok || got != want {
			t.Errorf("EXPERIMENTAL_FEATURES=%q: clusters = %v (present %v), want %v", env, got, ok, want)
		}
	}
}
