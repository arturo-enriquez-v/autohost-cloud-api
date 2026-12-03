// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package handler_test

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/arturo/autohost-cloud-api/internal/core/node"
	"github.com/arturo/autohost-cloud-api/internal/handler"
	"github.com/arturo/autohost-cloud-api/internal/handler/middleware"
)

type failingVPNNodeRepo struct{ MockNodeRepo }

func (failingVPNNodeRepo) UpdateVPNIP(string, string) error {
	return errors.New(`pq: relation "nodes" internal detail`)
}

// A database error while saving the VPN IP is logged, not sent to the agent.
func TestUpdateVPNStatusHidesInternalErrors(t *testing.T) {
	h := handler.NewVPNHandler(nil, node.NewNodeService(&failingVPNNodeRepo{}))
	req := httptest.NewRequest(http.MethodPost, "/v1/vpn/status", bytes.NewBufferString(`{"ip_vpn":"100.64.0.5"}`))
	req = req.WithContext(middleware.ContextWithNodeToken(req.Context(), &node.NodeToken{NodeID: "n1"}))
	rec := httptest.NewRecorder()
	h.UpdateVPNStatus(rec, req)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "pq:") {
		t.Fatalf("status %d, body %q", rec.Code, rec.Body.String())
	}
}
