// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package dbreplication

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/core/jobs"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
)

const (
	primaryNode = "11111111-1111-4111-8111-111111111111"
	replicaNode = "22222222-2222-4222-8222-222222222222"
	primaryVPN  = "100.64.0.1"
	replicaVPN  = "100.64.0.2"
	appNode     = "33333333-3333-4333-8333-333333333333"
	appVPN      = "100.64.0.3"
)

// memRepo keeps groups in memory with the same guards as the Postgres repository.
type memRepo struct {
	groups    map[string]*Group
	jobs      map[string]JobRef
	endpoints map[string]*Endpoint
	nextID    int
	deleted   []string
}

func newMemRepo() *memRepo {
	return &memRepo{groups: map[string]*Group{}, jobs: map[string]JobRef{}, endpoints: map[string]*Endpoint{}}
}

func (m *memRepo) Create(g *Group) (*Group, error) {
	for _, o := range m.groups {
		if o.PrimaryNodeID == g.PrimaryNodeID && o.PrimaryContainer == g.PrimaryContainer &&
			o.Status != StatusFailed && o.Status != StatusPromoted {
			return nil, ErrPrimaryInUse
		}
	}
	m.nextID++
	c := *g
	c.ID = fmt.Sprintf("00000000-0000-4000-8000-%012d", m.nextID)
	c.Warnings = []string{}
	m.groups[c.ID] = &c
	out := c
	return &out, nil
}

func (m *memRepo) GetByID(id string) (*Group, error) {
	g, ok := m.groups[id]
	if !ok {
		return nil, ErrGroupNotFound
	}
	c := *g
	c.Warnings = slices.Clone(g.Warnings)
	return &c, nil
}

func (m *memRepo) ListByUser(userID string) ([]*Group, error) {
	var out []*Group
	for id, g := range m.groups {
		if g.UserID == userID {
			c, _ := m.GetByID(id)
			out = append(out, c)
		}
	}
	return out, nil
}

func (m *memRepo) ListRunning() ([]*Group, error) {
	var out []*Group
	for id, g := range m.groups {
		if slices.Contains(runningStatuses, g.Status) {
			c, _ := m.GetByID(id)
			out = append(out, c)
		}
	}
	return out, nil
}

func (m *memRepo) ListStale(before time.Time) ([]*Group, error) {
	var out []*Group
	for id, g := range m.groups {
		if (g.Status == StatusProvisioning || g.Status == StatusSwitching || g.Status == StatusRemoving) && g.UpdatedAt.Before(before) {
			c, _ := m.GetByID(id)
			out = append(out, c)
		}
	}
	return out, nil
}

func (m *memRepo) Transition(id string, from []Status, steps []string, u Update) (bool, error) {
	g, ok := m.groups[id]
	if !ok || !slices.Contains(from, g.Status) || (len(steps) > 0 && !slices.Contains(steps, g.Step)) {
		return false, nil
	}
	set := func(dst **string, v *string) {
		if v != nil {
			s := *v
			*dst = &s
		}
	}
	if u.Mode != nil {
		g.Mode = *u.Mode
	}
	if u.Status != nil {
		g.Status = *u.Status
	}
	if u.Step != nil {
		g.Step = *u.Step
	}
	set(&g.PasswordSealed, u.Password)
	set(&g.Image, u.Image)
	set(&g.PGVersion, u.PGVersion)
	set(&g.PGData, u.PGData)
	set(&g.DataMount, u.DataMount)
	set(&g.AdminUser, u.AdminUser)
	set(&g.PrimaryHost, u.PrimaryHost)
	set(&g.PrimaryPort, u.PrimaryPort)
	set(&g.Relay, u.Relay)
	set(&g.ReplicaPort, u.ReplicaPort)
	if u.ServerArgs != nil {
		g.ServerArgs = u.ServerArgs
	}
	if u.FailedChecks != nil {
		g.FailedChecks = *u.FailedChecks
	}
	if u.RemovalDone != nil {
		g.RemovalDone = *u.RemovalDone
	}
	if u.LagSeconds != nil {
		g.LagSeconds = u.LagSeconds
	}
	for _, w := range u.Warnings {
		if !slices.Contains(g.Warnings, w) {
			g.Warnings = append(g.Warnings, w)
		}
	}
	switch {
	case u.Error != nil:
		set(&g.Error, u.Error)
	case u.ClearError:
		g.Error, g.FailedJobID = nil, nil
	}
	set(&g.FailedJobID, u.FailedJobID)
	if u.SwapRoles {
		g.PrimaryNodeID, g.ReplicaNodeID = g.ReplicaNodeID, g.PrimaryNodeID
		g.PrimaryContainer, g.ReplicaContainer = g.ReplicaContainer, g.PrimaryContainer
		g.Switched = !g.Switched
	}
	return true, nil
}

func (m *memRepo) SaveCheck(id, kind, result string) (*string, *string, error) {
	g := m.groups[id]
	if kind == jobInspect {
		g.InspectResult = &result
	} else {
		g.CheckResult = &result
	}
	return g.InspectResult, g.CheckResult, nil
}

func (m *memRepo) SaveStatus(id, kind, result string) (*string, *string, error) {
	g := m.groups[id]
	if kind == jobStatusPrimary {
		g.PrimaryStatus = &result
	} else {
		g.ReplicaStatus = &result
	}
	return g.PrimaryStatus, g.ReplicaStatus, nil
}

func (m *memRepo) CountRemoval(id string) (int, error) {
	m.groups[id].RemovalDone++
	return m.groups[id].RemovalDone, nil
}

func (m *memRepo) Delete(id string) error {
	delete(m.groups, id)
	for eid, e := range m.endpoints {
		if e.GroupID == id {
			delete(m.endpoints, eid)
		}
	}
	m.deleted = append(m.deleted, id)
	return nil
}

func (m *memRepo) AddJob(jobID, groupID, endpointID, kind string) error {
	m.jobs[jobID] = JobRef{GroupID: groupID, Kind: kind, EndpointID: endpointID}
	return nil
}

func (m *memRepo) FindJob(jobID string) (JobRef, error) {
	j, ok := m.jobs[jobID]
	if !ok {
		return JobRef{}, ErrGroupNotFound
	}
	if _, ok := m.groups[j.GroupID]; !ok {
		return JobRef{}, ErrGroupNotFound
	}
	if j.EndpointID != "" {
		if _, ok := m.endpoints[j.EndpointID]; !ok {
			return JobRef{}, ErrGroupNotFound // the job row goes with its access point
		}
	}
	return j, nil
}

func (m *memRepo) CreateEndpoint(e *Endpoint) (*Endpoint, error) {
	for _, o := range m.endpoints {
		if o.GroupID == e.GroupID && o.NodeID == e.NodeID {
			return nil, ErrEndpointExists
		}
	}
	m.nextID++
	c := *e
	c.ID = fmt.Sprintf("00000000-0000-4000-9000-%012d", m.nextID)
	c.Status = EndpointApplying
	m.endpoints[c.ID] = &c
	return m.GetEndpoint(c.ID)
}

func (m *memRepo) GetEndpoint(id string) (*Endpoint, error) {
	e, ok := m.endpoints[id]
	if !ok {
		return nil, ErrEndpointNotFound
	}
	c := *e
	c.Networks = slices.Clone(e.Networks)
	return &c, nil
}

func (m *memRepo) ListEndpoints(groupID string) ([]*Endpoint, error) {
	out := []*Endpoint{}
	for id, e := range m.endpoints {
		if e.GroupID == groupID {
			c, _ := m.GetEndpoint(id)
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b *Endpoint) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

func (m *memRepo) UpdateEndpointSpec(id string, networks []string, publishPort *string) error {
	e := m.endpoints[id]
	e.Networks, e.PublishPort = networks, publishPort
	return nil
}

func (m *memRepo) EndpointApplying(id, jobID string) error {
	e := m.endpoints[id]
	e.Status, e.LastJobID, e.UpdatedAt = EndpointApplying, &jobID, time.Now()
	return nil
}

func (m *memRepo) EndpointApplied(id, jobID string, target *string, paused bool) (bool, error) {
	e, ok := m.endpoints[id]
	if !ok || e.LastJobID == nil || *e.LastJobID != jobID {
		return false, nil
	}
	e.Status, e.Target, e.Paused, e.Error = EndpointReady, target, paused, nil
	return true, nil
}

func (m *memRepo) EndpointFailed(id, jobID, msg string) (bool, error) {
	e, ok := m.endpoints[id]
	if !ok || e.LastJobID == nil || *e.LastJobID != jobID {
		return false, nil
	}
	e.Status, e.Error, e.FailedJobID = EndpointFailed, &msg, &jobID
	return true, nil
}

func (m *memRepo) DeleteEndpoint(id string) error {
	delete(m.endpoints, id)
	return nil
}

// sentJob is a job as stored (jobs table) and as sent to the agent.
type sentJob struct {
	id, node, command string
	stored, sent      string
}

// fakeAgents records jobs: the stored params through JobCreator and the sent ones through JobDispatcher.
type fakeAgents struct {
	jobs    []*sentJob
	offline map[string]bool
}

func (f *fakeAgents) DispatchWithParams(nodeID, command string, _ jobs.CommandType, params string) (*jobs.Job, error) {
	j := &sentJob{id: "job-" + strconv.Itoa(len(f.jobs)+1), node: nodeID, command: command, stored: params}
	f.jobs = append(f.jobs, j)
	return &jobs.Job{ID: j.id, NodeID: nodeID, CommandName: command}, nil
}

func (f *fakeAgents) DispatchJobWithParams(_, jobID, _ string, _ jobs.CommandType, params string) error {
	for _, j := range f.jobs {
		if j.id == jobID {
			j.sent = params
		}
	}
	return nil
}

func (f *fakeAgents) IsNodeConnected(nodeID string) bool { return !f.offline[nodeID] }

// last returns the last job sent with command.
func (f *fakeAgents) last(t *testing.T, command string) *sentJob {
	t.Helper()
	for i := len(f.jobs) - 1; i >= 0; i-- {
		if f.jobs[i].command == command {
			return f.jobs[i]
		}
	}
	t.Fatalf("no %s job was sent; sent: %v", command, f.commands())
	return nil
}

func (f *fakeAgents) commands() []string {
	var out []string
	for _, j := range f.jobs {
		out = append(out, j.command)
	}
	return out
}

type fakeNodes map[string]string // node -> VPN address

func (f fakeNodes) GetByID(id string) (*node.Node, error) {
	ip, ok := f[id]
	if !ok {
		return nil, fmt.Errorf("node %s not found", id)
	}
	return &node.Node{ID: id, IPVPN: &ip}, nil
}

// fakeBox "seals" by tagging the plaintext with the record it belongs to.
type fakeBox struct{}

func (fakeBox) Configured() bool { return true }
func (fakeBox) Seal(p, ad string) (string, error) {
	return "sealed:" + ad + ":" + p, nil
}
func (fakeBox) Open(s, ad string) (string, error) {
	p, ok := strings.CutPrefix(s, "sealed:"+ad+":")
	if !ok {
		return "", fmt.Errorf("wrong record")
	}
	return p, nil
}

type harness struct {
	t      *testing.T
	svc    *Service
	repo   *memRepo
	agents *fakeAgents
	events []Status
}

func newHarness(t *testing.T) *harness {
	h := &harness{t: t, repo: newMemRepo(), agents: &fakeAgents{offline: map[string]bool{}}}
	h.svc = NewService(h.repo, h.agents, h.agents, fakeNodes{primaryNode: primaryVPN, replicaNode: replicaVPN, appNode: appVPN}, fakeBox{})
	h.svc.SetPublisher(func(g *Group) { h.events = append(h.events, g.Status) })
	return h
}

// report delivers a job result for the last job sent with command.
func (h *harness) report(command string, ok bool, output any) *sentJob {
	h.t.Helper()
	j := h.agents.last(h.t, command)
	h.reportJob(j, ok, output)
	return j
}

// reportJob delivers a job result; output is a string as is, or JSON-encoded.
func (h *harness) reportJob(j *sentJob, ok bool, output any) {
	h.t.Helper()
	out, _ := output.(string)
	if output != nil && out == "" {
		b, _ := json.Marshal(output)
		out = string(b)
	}
	h.svc.HandleJobResult(&jobs.Job{ID: j.id, NodeID: j.node, CommandName: j.command}, ok, out)
}

func (h *harness) group(id string) *Group {
	h.t.Helper()
	g, err := h.repo.GetByID(id)
	if err != nil {
		h.t.Fatalf("group %s: %v", id, err)
	}
	return g
}

const testDigest = "postgres@sha256:" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func goodInspect() map[string]any {
	return map[string]any{
		"running": true, "image": "postgres:16", "repo_digests": []string{testDigest}, "arch": "arm64",
		"server_args": []string{"postgres", "-c", "max_connections=200"}, "pgdata": "/var/lib/postgresql/data",
		"data_mount": "/var/lib/postgresql/data", "admin_user": "app", "superuser": true, "version_num": 160004,
		"version": "PostgreSQL 16.4", "wal_level": "replica", "max_wal_senders": 10, "max_replication_slots": 10,
		"database_size_bytes": 1 << 20, "other_mounts": []string{"/docker-entrypoint-initdb.d"},
	}
}

func goodCheck() map[string]any {
	return map[string]any{"arch": "arm64", "free_bytes": int64(50) << 30}
}

// provision creates a group and takes it through every step to streaming.
func (h *harness) provision(mode Mode) *Group {
	h.t.Helper()
	return h.provisionWith(mode, "postgres")
}

// provisionContainer sets up an asynchronous group of another container on the same nodes.
func (h *harness) provisionContainer(container string) *Group {
	h.t.Helper()
	return h.provisionWith(ModeAsync, container)
}

func (h *harness) provisionWith(mode Mode, container string) *Group {
	h.t.Helper()
	g, err := h.svc.Create(CreateRequest{UserID: "alice", PrimaryNodeID: primaryNode, Container: container, ReplicaNodeID: replicaNode, Mode: mode})
	if err != nil {
		h.t.Fatalf("create: %v", err)
	}
	h.report(cmdCheck, true, goodCheck())
	h.report(cmdInspect, true, goodInspect())
	h.report(cmdPrepare, true, map[string]any{"host": primaryVPN, "port": "5432", "slot": slotName(g.ID), "relay": "autohost-dbrelay-x"})
	h.report(cmdCreate, true, map[string]any{"container": "postgres-replica", "volume": "v"})
	if got := h.group(g.ID); got.Status != StatusStreaming {
		h.t.Fatalf("status %s, want streaming (error %v)", got.Status, got.Error)
	}
	return h.group(g.ID)
}

func TestCreate_RunsEveryStepAndKeepsThePasswordOffTheJobsTable(t *testing.T) {
	h := newHarness(t)
	g := h.provision(ModeSync)

	if g.Step != StepNone || g.Image == nil || *g.Image != testDigest || *g.AdminUser != "app" || g.Mode != ModeSync {
		t.Fatalf("unexpected group: %+v", g)
	}
	if len(g.Warnings) != 1 || !strings.Contains(g.Warnings[0], "/docker-entrypoint-initdb.d") {
		t.Fatalf("warnings %v", g.Warnings)
	}

	prepare := h.agents.last(t, cmdPrepare)
	var pp map[string]any
	_ = json.Unmarshal([]byte(prepare.sent), &pp)
	verifier, _ := pp["password_verifier"].(string)
	if prepare.node != primaryNode || pp["listen_ip"] != primaryVPN || pp["replica_ip"] != replicaVPN || pp["sync"] != true ||
		!strings.HasPrefix(verifier, "SCRAM-SHA-256$4096:") {
		t.Fatalf("prepare params %s", prepare.sent)
	}

	create := h.agents.last(t, cmdCreate)
	var cp map[string]any
	_ = json.Unmarshal([]byte(create.sent), &cp)
	password, _ := cp["password"].(string)
	if create.node != replicaNode || len(password) != 40 || cp["primary_host"] != primaryVPN || cp["image"] != testDigest {
		t.Fatalf("create params %s", create.sent)
	}
	// The primary gets the verifier of the password the replica gets.
	if !verifierMatches(t, verifier, password) {
		t.Fatal("the verifier sent to the primary is not the replica's password's")
	}
	// Job params can be read back with jobs:read: neither secret is stored with its job.
	for _, j := range h.agents.jobs {
		if strings.Contains(j.stored, password) || (verifier != "" && strings.Contains(j.stored, verifier)) {
			t.Fatalf("%s job stored a secret: %s", j.command, j.stored)
		}
	}
	if !strings.Contains(create.stored, `"password":"[redacted]"`) {
		t.Fatalf("create job stored %s", create.stored)
	}
	// The password is kept sealed for this group only.
	if g.PasswordSealed == nil || *g.PasswordSealed != "sealed:"+g.ID+":"+password {
		t.Fatalf("sealed password %v", g.PasswordSealed)
	}
}

func verifierMatches(t *testing.T, verifier, password string) bool {
	t.Helper()
	var iter int
	var salt64, stored64, server64 string
	parts := strings.FieldsFunc(strings.TrimPrefix(verifier, "SCRAM-SHA-256$"), func(r rune) bool { return r == '$' || r == ':' })
	if len(parts) != 4 {
		return false
	}
	iter, _ = strconv.Atoi(parts[0])
	salt64, stored64, server64 = parts[1], parts[2], parts[3]
	salt, _ := base64.StdEncoding.DecodeString(salt64)
	salted, err := pbkdf2.Key(sha256.New, password, salt, iter, sha256.Size)
	if err != nil {
		t.Fatal(err)
	}
	mac := func(msg string) []byte {
		m := hmac.New(sha256.New, salted)
		m.Write([]byte(msg))
		return m.Sum(nil)
	}
	storedKey := sha256.Sum256(mac("Client Key"))
	return base64.StdEncoding.EncodeToString(storedKey[:]) == stored64 && base64.StdEncoding.EncodeToString(mac("Server Key")) == server64
}

func TestCreate_UnmetRequirementsFailWithoutTouchingThePrimary(t *testing.T) {
	h := newHarness(t)
	g, err := h.svc.Create(CreateRequest{UserID: "alice", PrimaryNodeID: primaryNode, Container: "postgres", ReplicaNodeID: replicaNode})
	if err != nil {
		t.Fatal(err)
	}
	in := goodInspect()
	in["wal_level"] = "minimal"
	h.report(cmdInspect, true, in)
	chk := goodCheck()
	chk["arch"] = "amd64"
	h.report(cmdCheck, true, chk)

	got := h.group(g.ID)
	if got.Status != StatusFailed || got.Error == nil || !strings.Contains(*got.Error, "wal_level") || !strings.Contains(*got.Error, "amd64") {
		t.Fatalf("got %s %v", got.Status, got.Error)
	}
	if cmds := h.agents.commands(); slices.Contains(cmds, cmdPrepare) {
		t.Fatalf("the primary was prepared: %v", cmds)
	}
}

func TestCreate_Validation(t *testing.T) {
	cases := map[string]struct {
		req  CreateRequest
		want error
	}{
		"same node":       {CreateRequest{PrimaryNodeID: primaryNode, ReplicaNodeID: primaryNode, Container: "pg"}, ErrSameNode},
		"bad container":   {CreateRequest{PrimaryNodeID: primaryNode, ReplicaNodeID: replicaNode, Container: "-x;rm"}, ErrInvalidContainer},
		"bad mode":        {CreateRequest{PrimaryNodeID: primaryNode, ReplicaNodeID: replicaNode, Container: "pg", Mode: "quorum"}, ErrInvalidMode},
		"small WAL limit": {CreateRequest{PrimaryNodeID: primaryNode, ReplicaNodeID: replicaNode, Container: "pg", WalKeepLimitMB: 10}, ErrInvalidWalKeepLimit},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			if _, err := h.svc.Create(tc.req); err != tc.want {
				t.Fatalf("err %v, want %v", err, tc.want)
			}
			if len(h.agents.jobs) > 0 {
				t.Fatalf("jobs sent: %v", h.agents.commands())
			}
		})
	}

	h := newHarness(t)
	h.agents.offline[replicaNode] = true
	if _, err := h.svc.Create(CreateRequest{PrimaryNodeID: primaryNode, ReplicaNodeID: replicaNode, Container: "pg"}); err != ErrNodeOffline {
		t.Fatalf("offline replica: %v", err)
	}
	h = newHarness(t)
	h.svc.nodes = fakeNodes{primaryNode: primaryVPN, replicaNode: " "}
	if _, err := h.svc.Create(CreateRequest{PrimaryNodeID: primaryNode, ReplicaNodeID: replicaNode, Container: "pg"}); err != ErrNodeWithoutVPN {
		t.Fatalf("no VPN: %v", err)
	}
}

func TestCreate_CopyFailureUndoesThePrimary(t *testing.T) {
	h := newHarness(t)
	g, _ := h.svc.Create(CreateRequest{UserID: "alice", PrimaryNodeID: primaryNode, Container: "postgres", ReplicaNodeID: replicaNode})
	h.report(cmdInspect, true, goodInspect())
	h.report(cmdCheck, true, goodCheck())
	h.report(cmdPrepare, true, map[string]any{"host": primaryVPN, "port": "5432", "slot": slotName(g.ID)})
	failed := h.report(cmdCreate, false, "pg_basebackup: error")

	got := h.group(g.ID)
	if got.Status != StatusFailed || got.FailedJobID == nil || *got.FailedJobID != failed.id {
		t.Fatalf("got %s, failed job %v", got.Status, got.FailedJobID)
	}
	if c := h.agents.last(t, cmdCleanup); c.node != primaryNode {
		t.Fatalf("cleanup sent to %s", c.node)
	}
	// A failed group frees the container for another try.
	if _, err := h.svc.Create(CreateRequest{UserID: "alice", PrimaryNodeID: primaryNode, Container: "postgres", ReplicaNodeID: replicaNode}); err != nil {
		t.Fatalf("retry: %v", err)
	}
}

func TestPrepare_UnexpectedHostIsRejected(t *testing.T) {
	h := newHarness(t)
	g, _ := h.svc.Create(CreateRequest{UserID: "alice", PrimaryNodeID: primaryNode, Container: "postgres", ReplicaNodeID: replicaNode})
	h.report(cmdInspect, true, goodInspect())
	h.report(cmdCheck, true, goodCheck())
	// The replica connects where the primary says: only the primary's VPN address is accepted.
	h.report(cmdPrepare, true, map[string]any{"host": "203.0.113.9", "port": "5432", "slot": slotName(g.ID)})
	if got := h.group(g.ID); got.Status != StatusFailed {
		t.Fatalf("status %s", got.Status)
	}
	if slices.Contains(h.agents.commands(), cmdCreate) {
		t.Fatal("the replica was created")
	}
}

func TestHandleJobResult_RepeatedResultRunsAStepOnce(t *testing.T) {
	h := newHarness(t)
	g, _ := h.svc.Create(CreateRequest{UserID: "alice", PrimaryNodeID: primaryNode, Container: "postgres", ReplicaNodeID: replicaNode})
	h.report(cmdInspect, true, goodInspect())
	h.report(cmdCheck, true, goodCheck())
	h.report(cmdCheck, true, goodCheck())
	n := 0
	for _, c := range h.agents.commands() {
		if c == cmdPrepare {
			n++
		}
	}
	if n != 1 || h.group(g.ID).Step != StepPreparing {
		t.Fatalf("%d prepare jobs, step %q", n, h.group(g.ID).Step)
	}
}

func primaryStatus(connected bool, lag float64) map[string]any {
	return map[string]any{"role": "primary", "running": true, "replica_connected": connected, "replay_lag_seconds": lag,
		"slot_exists": true, "slot_wal_status": "reserved"}
}

func TestStatus_BrokenSyncGroupGoesAsync(t *testing.T) {
	h := newHarness(t)
	g := h.provision(ModeSync)
	poll := func(connected bool, lag float64) {
		h.svc.PollStatus()
		// PollStatus asks the replica first, then the primary.
		n := len(h.agents.jobs)
		replicaJob, primaryJob := h.agents.jobs[n-2], h.agents.jobs[n-1]
		if replicaJob.node != replicaNode || primaryJob.node != primaryNode {
			t.Fatalf("status jobs sent to %s and %s", replicaJob.node, primaryJob.node)
		}
		h.reportJob(replicaJob, true, map[string]any{"role": "replica", "running": true, "in_recovery": true})
		h.reportJob(primaryJob, true, primaryStatus(connected, lag))
	}

	poll(true, 120)
	if got := h.group(g.ID); got.Status != StatusLagging {
		t.Fatalf("status %s, want lagging", got.Status)
	}
	poll(false, 0)
	if got := h.group(g.ID); got.Status != StatusLagging || got.FailedChecks != 1 {
		t.Fatalf("one bad check: %s %d", got.Status, got.FailedChecks)
	}
	poll(false, 0)
	if got := h.group(g.ID); got.Status != StatusBroken {
		t.Fatalf("status %s, want broken", got.Status)
	}
	async := h.agents.last(t, cmdAsync)
	if async.node != primaryNode {
		t.Fatalf("async sent to %s", async.node)
	}
	h.report(cmdAsync, true, `{}`)
	if got := h.group(g.ID); got.Mode != ModeAsync || len(got.Warnings) != 2 {
		t.Fatalf("mode %s, warnings %v", got.Mode, got.Warnings)
	}
	poll(true, 1)
	if got := h.group(g.ID); got.Status != StatusStreaming || got.FailedChecks != 0 {
		t.Fatalf("recovered: %s %d", got.Status, got.FailedChecks)
	}
}

func TestStatus_PrimaryCheckCarriesTheRelay(t *testing.T) {
	h := newHarness(t)
	g := h.provision(ModeAsync) // provision's prepare reports a relay on port 5432
	h.svc.PollStatus()
	n := len(h.agents.jobs)
	var replicaParams, primaryParams map[string]any
	_ = json.Unmarshal([]byte(h.agents.jobs[n-2].sent), &replicaParams)
	_ = json.Unmarshal([]byte(h.agents.jobs[n-1].sent), &primaryParams)
	if primaryParams["relay_listen_ip"] != primaryVPN || primaryParams["relay_port"] != "5432" || primaryParams["group_id"] != g.ID {
		t.Fatalf("primary status params %v", primaryParams)
	}
	if _, ok := replicaParams["relay_port"]; ok {
		t.Fatalf("replica status params %v", replicaParams)
	}
}

func TestStatus_OfflineNodeCountsAsBadCheck(t *testing.T) {
	h := newHarness(t)
	g := h.provision(ModeAsync)
	h.agents.offline[primaryNode] = true
	h.svc.PollStatus()
	h.svc.PollStatus()
	if got := h.group(g.ID); got.Status != StatusBroken {
		t.Fatalf("status %s, want broken", got.Status)
	}
	if slices.Contains(h.agents.commands(), cmdAsync) {
		t.Fatal("an async group was switched to async")
	}
}

func TestPromote(t *testing.T) {
	h := newHarness(t)
	g := h.provision(ModeAsync)
	if _, err := h.svc.Promote("bob", g.ID); err != ErrGroupNotFound {
		t.Fatalf("another user promoted: %v", err)
	}
	if _, err := h.svc.Promote("alice", g.ID); err != nil {
		t.Fatal(err)
	}
	if p := h.agents.last(t, cmdPromote); p.node != replicaNode {
		t.Fatalf("promote sent to %s", p.node)
	}
	h.report(cmdPromote, true, `{}`)
	if got := h.group(g.ID); got.Status != StatusPromoted {
		t.Fatalf("status %s", got.Status)
	}
	if c := h.agents.last(t, cmdCleanup); c.node != primaryNode {
		t.Fatalf("cleanup sent to %s", c.node)
	}
	if _, err := h.svc.Promote("alice", g.ID); err != ErrNotPromotable {
		t.Fatalf("promoted twice: %v", err)
	}
	// Deleting a promoted group forgets it without touching its replica.
	if _, err := h.svc.Delete("alice", g.ID, true); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(h.agents.commands(), cmdRemove) {
		t.Fatal("the promoted replica was removed")
	}
	if _, err := h.repo.GetByID(g.ID); err != ErrGroupNotFound {
		t.Fatalf("group kept: %v", err)
	}
}

func TestDelete_WaitsForBothNodesAndCanBeRetried(t *testing.T) {
	h := newHarness(t)
	g := h.provision(ModeAsync)
	if _, err := h.svc.Delete("bob", g.ID, false); err != ErrGroupNotFound {
		t.Fatalf("another user deleted: %v", err)
	}
	if _, err := h.svc.Delete("alice", g.ID, true); err != nil {
		t.Fatal(err)
	}
	if r := h.agents.last(t, cmdRemove); r.node != replicaNode || !strings.Contains(r.sent, `"delete_volume":true`) {
		t.Fatalf("remove %s %s", r.node, r.sent)
	}
	h.report(cmdRemove, false, "docker error")
	if got := h.group(g.ID); got.Status != StatusFailed {
		t.Fatalf("status %s, want failed", got.Status)
	}

	// The retry starts the count again.
	if _, err := h.svc.Delete("alice", g.ID, true); err != nil {
		t.Fatal(err)
	}
	h.report(cmdCleanup, true, `{}`)
	if got := h.group(g.ID); got.Status != StatusRemoving {
		t.Fatalf("deleted before both nodes reported: %s", got.Status)
	}
	h.report(cmdRemove, true, `{}`)
	if _, err := h.repo.GetByID(g.ID); err != ErrGroupNotFound {
		t.Fatalf("group kept after both nodes reported: %v", err)
	}
}

func TestDelete_BusyWhileProvisioning(t *testing.T) {
	h := newHarness(t)
	g, _ := h.svc.Create(CreateRequest{UserID: "alice", PrimaryNodeID: primaryNode, Container: "postgres", ReplicaNodeID: replicaNode})
	if _, err := h.svc.Delete("alice", g.ID, false); err != ErrBusy {
		t.Fatalf("err %v, want busy", err)
	}
}

func TestFailStale(t *testing.T) {
	h := newHarness(t)
	now := time.Now()
	h.svc.now = func() time.Time { return now }
	g, _ := h.svc.Create(CreateRequest{UserID: "alice", PrimaryNodeID: primaryNode, Container: "postgres", ReplicaNodeID: replicaNode})

	h.repo.groups[g.ID].UpdatedAt = now.Add(-2 * time.Hour) // a copy can take hours
	if n, _ := h.svc.FailStale(); n != 0 {
		t.Fatalf("failed %d groups still copying", n)
	}
	h.repo.groups[g.ID].UpdatedAt = now.Add(-8 * time.Hour)
	if n, _ := h.svc.FailStale(); n != 1 || h.group(g.ID).Status != StatusFailed {
		t.Fatalf("n %d status %s", n, h.group(g.ID).Status)
	}
}

func TestScramVerifierFormat(t *testing.T) {
	v, err := scramVerifier("secret")
	if err != nil {
		t.Fatal(err)
	}
	if !verifierMatches(t, v, "secret") || verifierMatches(t, v, "other") {
		t.Fatalf("verifier %s", v)
	}
	w, _ := scramVerifier("secret")
	if v == w {
		t.Fatal("same salt twice")
	}
}
