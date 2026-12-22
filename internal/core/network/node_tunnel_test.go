// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package network

import (
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/core/jobs"
)

type memTunnelRepo struct {
	states map[string]*NodeTunnelState
	routes map[string]map[string]*NodeTunnelRoute
}

func newMemTunnelRepo() *memTunnelRepo {
	return &memTunnelRepo{states: map[string]*NodeTunnelState{}, routes: map[string]map[string]*NodeTunnelRoute{}}
}

func (m *memTunnelRepo) GetState(nodeID string) (*NodeTunnelState, error) {
	st, ok := m.states[nodeID]
	if !ok {
		return nil, nil
	}
	c := *st
	return &c, nil
}

func (m *memTunnelRepo) SaveReport(nodeID string, status json.RawMessage, lastError string, at time.Time) error {
	st := m.states[nodeID]
	if st == nil {
		st = &NodeTunnelState{NodeID: nodeID}
		m.states[nodeID] = st
	}
	st.Status, st.LastError, st.ReportedAt = status, lastError, &at
	return nil
}

func (m *memTunnelRepo) MarkRequested(nodeID string, at, since time.Time) (bool, error) {
	st := m.states[nodeID]
	if st == nil {
		st = &NodeTunnelState{NodeID: nodeID}
		m.states[nodeID] = st
	}
	if st.RequestedAt != nil && !st.RequestedAt.Before(since) {
		return false, nil
	}
	st.RequestedAt = &at
	return true, nil
}

func (m *memTunnelRepo) ListRoutes(nodeID string) ([]*NodeTunnelRoute, error) {
	var out []*NodeTunnelRoute
	for _, r := range m.routes[nodeID] {
		c := *r
		out = append(out, &c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Hostname < out[j].Hostname })
	return out, nil
}

func (m *memTunnelRepo) UpsertRoute(r *NodeTunnelRoute) error {
	if m.routes[r.NodeID] == nil {
		m.routes[r.NodeID] = map[string]*NodeTunnelRoute{}
	}
	c := *r
	m.routes[r.NodeID][r.Hostname] = &c
	return nil
}

func (m *memTunnelRepo) DeleteRoute(nodeID, hostname string) error {
	if _, ok := m.routes[nodeID][hostname]; !ok {
		return ErrNodeTunnelRouteNotFound
	}
	delete(m.routes[nodeID], hostname)
	return nil
}

func (m *memTunnelRepo) DeleteRoutes(nodeID string) error {
	delete(m.routes, nodeID)
	return nil
}

type sentJob struct{ node, command, params string }

type fakeTunnelJobs struct {
	online map[string]bool
	sent   []sentJob
}

func (f *fakeTunnelJobs) DispatchWithParams(nodeID, command string, _ jobs.CommandType, params string) (*jobs.Job, error) {
	return &jobs.Job{ID: "job-" + command, NodeID: nodeID, CommandName: command, Params: params}, nil
}

func (f *fakeTunnelJobs) DispatchJobWithParams(nodeID, _, command string, _ jobs.CommandType, params string) error {
	f.sent = append(f.sent, sentJob{nodeID, command, params})
	return nil
}

func (f *fakeTunnelJobs) IsNodeConnected(nodeID string) bool { return f.online[nodeID] }

const tunnelNode = "node-1"

func newTestTunnelService() (*NodeTunnelService, *memTunnelRepo, *fakeTunnelJobs, *time.Time) {
	repo := newMemTunnelRepo()
	fj := &fakeTunnelJobs{online: map[string]bool{tunnelNode: true}}
	svc := NewNodeTunnelService(repo, fj, fj)
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return now }
	return svc, repo, fj, &now
}

func report(t *testing.T, svc *NodeTunnelService, command string, ok bool, status AgentTunnelStatus, errMsg string) {
	t.Helper()
	out, _ := json.Marshal(status)
	svc.HandleJobResult(&jobs.Job{NodeID: tunnelNode, CommandName: command, Error: errMsg}, ok, string(out))
}

func TestNodeTunnelUpsertRouteValidates(t *testing.T) {
	svc, _, fj, _ := newTestTunnelService()
	report(t, svc, CmdNodeTunnelStatus, true, AgentTunnelStatus{Authenticated: true, Zone: "example.com"}, "")
	fj.sent = nil

	cases := []struct {
		in   NodeTunnelRouteInput
		want error
	}{
		{NodeTunnelRouteInput{Hostname: "bad host", Port: 80}, ErrNodeTunnelInvalidRoute},
		{NodeTunnelRouteInput{Hostname: "a.example.com\n  - service: x", Port: 80}, ErrNodeTunnelInvalidRoute},
		{NodeTunnelRouteInput{Hostname: "a.example.com", Port: 0}, ErrNodeTunnelInvalidRoute},
		{NodeTunnelRouteInput{Hostname: "a.example.com", Port: 5432}, ErrNodeTunnelReservedPort},
		{NodeTunnelRouteInput{Hostname: "a.example.com", Port: 80, ContainerName: "-x;y"}, ErrNodeTunnelInvalidRoute},
		// The node's zone is example.com: another zone's hostname would never get its DNS record.
		{NodeTunnelRouteInput{Hostname: "a.other.org", Port: 80}, ErrNodeTunnelHostOutOfZone},
		{NodeTunnelRouteInput{Hostname: "notexample.com", Port: 80}, ErrNodeTunnelHostOutOfZone},
	}
	for _, tc := range cases {
		if _, err := svc.UpsertRoute(tunnelNode, tc.in); !errors.Is(err, tc.want) {
			t.Errorf("%+v: err = %v, want %v", tc.in, err, tc.want)
		}
	}
	if len(fj.sent) != 0 {
		t.Fatalf("an invalid route reached the node: %+v", fj.sent)
	}

	view, err := svc.UpsertRoute(tunnelNode, NodeTunnelRouteInput{Hostname: " HTTPS://App.Example.com/ ", Port: 3000, ContainerName: "web"})
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Routes) != 1 || view.Routes[0].Hostname != "app.example.com" || view.Routes[0].Applied {
		t.Fatalf("unexpected routes: %+v", view.Routes)
	}
	if len(fj.sent) != 1 || fj.sent[0].command != CmdNodeTunnelApply ||
		fj.sent[0].params != `{"routes":[{"hostname":"app.example.com","port":3000}]}` {
		t.Fatalf("unexpected jobs: %+v", fj.sent)
	}
}

func TestNodeTunnelChangesNeedTheNodeConnected(t *testing.T) {
	svc, _, fj, _ := newTestTunnelService()
	fj.online[tunnelNode] = false
	if _, err := svc.StartLogin(tunnelNode); !errors.Is(err, ErrNodeTunnelNodeOffline) {
		t.Errorf("login: %v", err)
	}
	if _, err := svc.UpsertRoute(tunnelNode, NodeTunnelRouteInput{Hostname: "a.example.com", Port: 80}); !errors.Is(err, ErrNodeTunnelNodeOffline) {
		t.Errorf("upsert: %v", err)
	}
	if _, err := svc.Disconnect(tunnelNode); !errors.Is(err, ErrNodeTunnelNodeOffline) {
		t.Errorf("disconnect: %v", err)
	}
	if len(fj.sent) != 0 {
		t.Fatalf("jobs sent to an offline node: %+v", fj.sent)
	}
}

func TestNodeTunnelGetAsksForStatusAtMostEveryFewSeconds(t *testing.T) {
	svc, _, fj, now := newTestTunnelService()
	for i := 0; i < 3; i++ {
		if _, err := svc.Get(tunnelNode); err != nil {
			t.Fatal(err)
		}
	}
	if len(fj.sent) != 1 || fj.sent[0].command != CmdNodeTunnelStatus {
		t.Fatalf("expected one status request, got %+v", fj.sent)
	}
	// A fresh report needs no request.
	report(t, svc, CmdNodeTunnelStatus, true, AgentTunnelStatus{}, "")
	*now = now.Add(5 * time.Second)
	_, _ = svc.Get(tunnelNode)
	if len(fj.sent) != 1 {
		t.Fatalf("asked again with a fresh status: %+v", fj.sent)
	}
	*now = now.Add(20 * time.Second)
	_, _ = svc.Get(tunnelNode)
	if len(fj.sent) != 2 {
		t.Fatalf("did not ask for an old status: %+v", fj.sent)
	}
}

func TestNodeTunnelReportResendsRoutesTheNodeLacks(t *testing.T) {
	svc, repo, fj, _ := newTestTunnelService()
	_ = repo.UpsertRoute(&NodeTunnelRoute{NodeID: tunnelNode, Hostname: "app.example.com", Port: 3000})

	// Not logged in yet: nothing to resend.
	report(t, svc, CmdNodeTunnelStatus, true, AgentTunnelStatus{}, "")
	if len(fj.sent) != 0 {
		t.Fatalf("resent before login: %+v", fj.sent)
	}
	// Logged in without the route (it lost its state): the stored routes go again.
	report(t, svc, CmdNodeTunnelStatus, true, AgentTunnelStatus{Authenticated: true, Zone: "example.com"}, "")
	if len(fj.sent) != 1 || fj.sent[0].command != CmdNodeTunnelApply {
		t.Fatalf("routes not resent: %+v", fj.sent)
	}
	// In sync: nothing more.
	report(t, svc, CmdNodeTunnelStatus, true, AgentTunnelStatus{Authenticated: true, Zone: "example.com",
		Routes: []AgentTunnelRoute{{Hostname: "app.example.com", Port: 3000, DNSConfigured: true}}}, "")
	if len(fj.sent) != 1 {
		t.Fatalf("resent routes already in sync: %+v", fj.sent)
	}
	view, _, err := svc.view(tunnelNode)
	if err != nil {
		t.Fatal(err)
	}
	if r := view.Routes[0]; !r.Applied || !r.DNSConfigured {
		t.Fatalf("route state not merged: %+v", r)
	}
}

func TestNodeTunnelFailedJobKeepsLastStatus(t *testing.T) {
	svc, _, _, _ := newTestTunnelService()
	report(t, svc, CmdNodeTunnelStatus, true, AgentTunnelStatus{Authenticated: true, Zone: "example.com"}, "")
	// A failed apply that answered without a status keeps the zone and records the error.
	svc.HandleJobResult(&jobs.Job{NodeID: tunnelNode, CommandName: CmdNodeTunnelApply, Error: "cloudflare.apply: invalid hostname"}, false, "")
	view, _, err := svc.view(tunnelNode)
	if err != nil {
		t.Fatal(err)
	}
	if view.Zone != "example.com" || !strings.Contains(view.Error, "invalid hostname") {
		t.Fatalf("unexpected view: %+v", view)
	}
	// Jobs of other features are ignored.
	svc.HandleJobResult(&jobs.Job{NodeID: tunnelNode, CommandName: "caddy.status"}, false, "")
	if v, _, _ := svc.view(tunnelNode); v.Error != view.Error {
		t.Fatalf("an unrelated job changed the tunnel: %+v", v)
	}
}

func TestNodeTunnelDisconnectForgetsRoutes(t *testing.T) {
	svc, repo, fj, _ := newTestTunnelService()
	_ = repo.UpsertRoute(&NodeTunnelRoute{NodeID: tunnelNode, Hostname: "app.example.com", Port: 3000})
	view, err := svc.Disconnect(tunnelNode)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Routes) != 0 || len(fj.sent) != 1 || fj.sent[0].command != CmdNodeTunnelDisconnect {
		t.Fatalf("unexpected result: %+v, jobs %+v", view.Routes, fj.sent)
	}
}
