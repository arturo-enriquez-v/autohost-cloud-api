// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package dbreplication

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/core/jobs"
	"github.com/arturo/autohost-cloud-api/internal/core/node"
)

// Agent commands (autohost-agent internal/dispatcher/db_replication_commands.go).
const (
	cmdInspect = "db.inspect"
	cmdCheck   = "db.replica.check"
	cmdPrepare = "db.replication.prepare"
	cmdCreate  = "db.replica.create"
	cmdStatus  = "db.replication.status"
	cmdPromote = "db.replica.promote"
	cmdAsync   = "db.replication.async"
	cmdCleanup = "db.replication.cleanup"
	cmdRemove  = "db.replica.remove"
)

const (
	// DefaultWalKeepLimitMB caps the WAL a primary keeps for a replica that falls behind.
	DefaultWalKeepLimitMB = 2048
	// LagThreshold is when a replica counts as lagging.
	LagThreshold = 60 * time.Second
	// brokenAfterChecks is how many bad status checks in a row make a group broken.
	brokenAfterChecks = 2
	// Groups without news for this long are failed: the copy may take up to 6 h on the agent.
	provisioningStaleAfter = 7 * time.Hour
	removingStaleAfter     = time.Hour
	// redacted replaces secrets in the params stored with a job: a job sent again from the database fails
	// on the agent instead of carrying them.
	redacted = "[redacted]"
)

// Fixed messages per failed step; the node's own reason is in the job (FailedJobID).
const (
	errInspect   = "could not inspect the database on the primary node"
	errCheck     = "could not check the replica node"
	errPrepare   = "could not prepare the primary for replication"
	errCreate    = "could not copy the database to the replica node"
	errResult    = "a node returned an unexpected result"
	errPromote   = "the promotion failed on the replica node"
	errAsync     = "could not switch the primary to asynchronous"
	errRemoval   = "the removal failed on a node: delete the group again to retry"
	errDispatch  = "could not send the job to the node"
	errStale     = "the node stopped responding"
	errSecretBox = "could not read the replication password"
	errNodeLost  = "a node is gone or lost its VPN address"
)

var (
	safeContainerName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	safePort          = regexp.MustCompile(`^[1-9][0-9]{0,4}$`)
)

// JobDispatcher sends jobs to connected nodes (grpc.NodeAgentServer).
type JobDispatcher interface {
	DispatchJobWithParams(nodeID, jobID, commandName string, commandType jobs.CommandType, params string) error
	IsNodeConnected(nodeID string) bool
}

// JobCreator records jobs (jobs.JobService).
type JobCreator interface {
	DispatchWithParams(nodeID, commandName string, commandType jobs.CommandType, params string) (*jobs.Job, error)
}

// NodeLookup finds nodes (node.NodeService).
type NodeLookup interface {
	GetByID(id string) (*node.Node, error)
}

// Sealer encrypts secrets at rest (secretbox.Box).
type Sealer interface {
	Configured() bool
	Seal(plaintext, associatedData string) (string, error)
	Open(sealed, associatedData string) (string, error)
}

// Service sets up and follows replication groups. Each step starts when the previous job reports, in
// whichever API process receives the result; steps are guarded by the stored status and step, so a result
// handled twice does not run a step twice.
type Service struct {
	repo       Repository
	jobs       JobCreator
	dispatcher JobDispatcher
	nodes      NodeLookup
	box        Sealer
	publish    func(*Group)
	now        func() time.Time
}

func NewService(repo Repository, jobSvc JobCreator, dispatcher JobDispatcher, nodes NodeLookup, box Sealer) *Service {
	return &Service{repo: repo, jobs: jobSvc, dispatcher: dispatcher, nodes: nodes, box: box, now: time.Now}
}

// SetPublisher sets the function that announces changed groups.
func (s *Service) SetPublisher(fn func(*Group)) { s.publish = fn }

// CreateRequest asks for a replica of a PostgreSQL container on another node.
type CreateRequest struct {
	UserID           string
	PrimaryNodeID    string
	Container        string
	ReplicaNodeID    string
	ReplicaContainer string
	Mode             Mode
	PublishReplica   bool
	WalKeepLimitMB   int
}

// Create starts setting up a replica. The caller must already have checked the user may deploy containers
// on both nodes.
func (s *Service) Create(req CreateRequest) (*Group, error) {
	if req.Mode == "" {
		req.Mode = ModeAsync
	}
	if req.Mode != ModeAsync && req.Mode != ModeSync {
		return nil, ErrInvalidMode
	}
	if req.WalKeepLimitMB == 0 {
		req.WalKeepLimitMB = DefaultWalKeepLimitMB
	}
	if req.WalKeepLimitMB < 64 || req.WalKeepLimitMB > 1<<20 {
		return nil, ErrInvalidWalKeepLimit
	}
	if req.ReplicaContainer == "" {
		req.ReplicaContainer = req.Container + "-replica"
	}
	if !safeContainerName.MatchString(req.Container) || !safeContainerName.MatchString(req.ReplicaContainer) {
		return nil, ErrInvalidContainer
	}
	if req.PrimaryNodeID == req.ReplicaNodeID {
		return nil, ErrSameNode
	}
	if s.box == nil || !s.box.Configured() {
		return nil, ErrEncryptionUnavailable
	}
	if _, _, err := s.vpnAddresses(req.PrimaryNodeID, req.ReplicaNodeID); err != nil {
		return nil, err
	}
	if !s.dispatcher.IsNodeConnected(req.PrimaryNodeID) || !s.dispatcher.IsNodeConnected(req.ReplicaNodeID) {
		return nil, ErrNodeOffline
	}

	g, err := s.repo.Create(&Group{
		UserID: req.UserID, Engine: "postgres", Mode: req.Mode, Status: StatusProvisioning, Step: StepChecking,
		PrimaryNodeID: req.PrimaryNodeID, PrimaryContainer: req.Container,
		ReplicaNodeID: req.ReplicaNodeID, ReplicaContainer: req.ReplicaContainer,
		PublishReplica: req.PublishReplica, WalKeepLimitMB: req.WalKeepLimitMB,
	})
	if err != nil {
		return nil, err
	}
	if _, err := s.dispatch(g, g.PrimaryNodeID, cmdInspect, jobInspect, map[string]any{"container": g.PrimaryContainer}, nil); err != nil {
		s.fail(g, errDispatch, "")
		return nil, err
	}
	if _, err := s.dispatch(g, g.ReplicaNodeID, cmdCheck, jobCheck, map[string]any{"group_id": g.ID, "container": g.ReplicaContainer}, nil); err != nil {
		s.fail(g, errDispatch, "")
		return nil, err
	}
	s.announce(g)
	return g, nil
}

// vpnAddresses returns both nodes' VPN addresses: replication only goes over the VPN.
func (s *Service) vpnAddresses(primaryID, replicaID string) (string, string, error) {
	var ips [2]string
	for i, id := range []string{primaryID, replicaID} {
		n, err := s.nodes.GetByID(id)
		if err != nil || n == nil {
			return "", "", fmt.Errorf("node %s: %w", id, ErrNodeOffline)
		}
		if n.IPVPN == nil || strings.TrimSpace(*n.IPVPN) == "" {
			return "", "", ErrNodeWithoutVPN
		}
		ips[i] = strings.TrimSpace(*n.IPVPN)
	}
	return ips[0], ips[1], nil
}

// Get returns a group of the user.
func (s *Service) Get(userID, id string) (*Group, error) {
	g, err := s.repo.GetByID(id)
	if err != nil {
		return nil, err
	}
	if g.UserID != userID {
		return nil, ErrGroupNotFound
	}
	s.withEndpoints(g)
	return g, nil
}

// List returns the user's groups.
func (s *Service) List(userID string) ([]*Group, error) {
	groups, err := s.repo.ListByUser(userID)
	if err != nil {
		return nil, err
	}
	s.withEndpoints(groups...)
	return groups, nil
}

// Promote turns the replica into a standalone read-write database. The primary keeps running: stopping
// writes to it is up to the user in this stage.
func (s *Service) Promote(userID, id string) (*Group, error) {
	g, err := s.Get(userID, id)
	if err != nil {
		return nil, err
	}
	if !isRunning(g.Status) {
		return nil, ErrNotPromotable
	}
	if !s.dispatcher.IsNodeConnected(g.ReplicaNodeID) {
		return nil, ErrNodeOffline
	}
	if _, err := s.dispatch(g, g.ReplicaNodeID, cmdPromote, jobPromote,
		map[string]any{"container": g.ReplicaContainer, "group_id": g.ID}, nil); err != nil {
		return nil, err
	}
	return g, nil
}

// MakeAsync stops the primary waiting for the replica.
func (s *Service) MakeAsync(userID, id string) (*Group, error) {
	g, err := s.Get(userID, id)
	if err != nil {
		return nil, err
	}
	if g.Mode != ModeSync || !isRunning(g.Status) {
		return nil, ErrNotSync
	}
	if !s.dispatcher.IsNodeConnected(g.PrimaryNodeID) {
		return nil, ErrNodeOffline
	}
	if _, err := s.dispatch(g, g.PrimaryNodeID, cmdAsync, jobAsync,
		map[string]any{"container": g.PrimaryContainer, "group_id": g.ID}, nil); err != nil {
		return nil, err
	}
	return g, nil
}

// Delete removes the replica and the replication settings of the primary; the group goes once both nodes
// report. A promoted group is only forgotten: its replica is now a database of its own.
func (s *Service) Delete(userID, id string, deleteVolume bool) (*Group, error) {
	g, err := s.Get(userID, id)
	if err != nil {
		return nil, err
	}
	switch {
	case g.Status == StatusProvisioning || g.Status == StatusRemoving || g.Status == StatusSwitching:
		return nil, ErrBusy
	case g.Status == StatusPromoted:
		s.removeEndpoints(g)
		if s.dispatcher.IsNodeConnected(g.PrimaryNodeID) {
			_, _ = s.dispatch(g, g.PrimaryNodeID, cmdCleanup, jobCleanupPrimary,
				map[string]any{"container": g.PrimaryContainer, "group_id": g.ID}, nil)
		}
		if err := s.repo.Delete(g.ID); err != nil {
			return nil, err
		}
		g.Status = StatusRemoving
		s.announce(g)
		return g, nil
	case g.Switched:
		// The replica removal deletes the copy the group created, which is the primary now.
		return nil, ErrSwitched
	}
	removing, zero, none := StatusRemoving, 0, StepNone
	ok, err := s.repo.Transition(g.ID, []Status{StatusStreaming, StatusLagging, StatusBroken, StatusFailed}, nil,
		Update{Status: &removing, Step: &none, FailedChecks: &zero, RemovalDone: &zero, ClearError: true})
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrBusy
	}
	g = s.reload(g)
	// The proxies go too, without waiting for them: a node that is offline removes its proxy when it
	// reconnects, and the access points go with the group.
	s.removeEndpoints(g)
	if _, err := s.dispatch(g, g.PrimaryNodeID, cmdCleanup, jobRemovePrimary,
		map[string]any{"container": g.PrimaryContainer, "group_id": g.ID}, nil); err != nil {
		s.failRemoval(g, "")
		return nil, err
	}
	if _, err := s.dispatch(g, g.ReplicaNodeID, cmdRemove, jobRemoveReplica,
		map[string]any{"group_id": g.ID, "delete_volume": deleteVolume}, nil); err != nil {
		s.failRemoval(g, "")
		return nil, err
	}
	s.announce(g)
	return g, nil
}

// HandleJobResult advances the group a job belongs to. Jobs of no group are ignored.
func (s *Service) HandleJobResult(job *jobs.Job, succeeded bool, output string) {
	if job == nil {
		return
	}
	ref, err := s.repo.FindJob(job.ID)
	if errors.Is(err, ErrGroupNotFound) {
		return
	}
	if err != nil {
		log.Printf("[ERROR] db replication: find job %s: %v", job.ID, err)
		return
	}
	kind := ref.Kind
	g, err := s.repo.GetByID(ref.GroupID)
	if err != nil {
		if !errors.Is(err, ErrGroupNotFound) {
			log.Printf("[ERROR] db replication: load group %s: %v", ref.GroupID, err)
		}
		return
	}
	switch kind {
	case jobEndpointApply, jobEndpointRemove:
		s.endpointJobFinished(g, ref, job.ID, succeeded, output)
	case jobInspect, jobCheck:
		s.checkFinished(g, kind, job.ID, succeeded, output)
	case jobPrepare:
		s.prepareFinished(g, job.ID, succeeded, output)
	case jobCreate:
		s.createFinished(g, job.ID, succeeded, output)
	case jobStatusPrimary, jobStatusReplica:
		s.statusFinished(g, kind, succeeded, output)
	case jobPromote:
		s.promoteFinished(g, job.ID, succeeded)
	case jobAsync, jobAutoAsync:
		s.asyncFinished(g, kind, job.ID, succeeded)
	case jobRemovePrimary, jobRemoveReplica:
		s.removalFinished(g, job.ID, succeeded)
	case jobSwitchCheck, jobSwitchStop, jobSwitchPromote, jobSwitchPrepare, jobSwitchFollow, jobSwitchRestart:
		s.handleSwitchResult(g, kind, job.ID, succeeded, output)
	case jobCleanupPrimary:
		if !succeeded {
			log.Printf("[db-replication] group %s: cleanup of the primary failed (job %s)", g.ID, job.ID)
		}
	}
}

func (s *Service) checkFinished(g *Group, kind, jobID string, succeeded bool, output string) {
	if g.Status != StatusProvisioning || g.Step != StepChecking {
		return
	}
	if !succeeded {
		msg := errInspect
		if kind == jobCheck {
			msg = errCheck
		}
		s.fail(g, msg, jobID)
		return
	}
	if !json.Valid([]byte(output)) {
		s.fail(g, errResult, jobID)
		return
	}
	inspectRaw, checkRaw, err := s.repo.SaveCheck(g.ID, kind, output)
	if err != nil {
		log.Printf("[ERROR] db replication: save %s result of %s: %v", kind, g.ID, err)
		s.fail(g, errResult, jobID)
		return
	}
	if inspectRaw == nil || checkRaw == nil {
		return // the other one has not reported yet
	}
	var in inspectResult
	var chk checkResult
	if json.Unmarshal([]byte(*inspectRaw), &in) != nil || json.Unmarshal([]byte(*checkRaw), &chk) != nil {
		s.fail(g, errResult, jobID)
		return
	}
	if unmet := unmetRequirements(&in, &chk, g.Mode, slotName(g.ID)); len(unmet) > 0 {
		s.fail(g, "requirements not met: "+strings.Join(unmet, "; "), "")
		return
	}

	password, err := newPassword()
	if err != nil {
		log.Printf("[ERROR] db replication: password for %s: %v", g.ID, err)
		s.fail(g, errResult, "")
		return
	}
	sealed, err := s.box.Seal(password, g.ID)
	if err != nil {
		log.Printf("[ERROR] db replication: seal password for %s: %v", g.ID, err)
		s.fail(g, errSecretBox, "")
		return
	}
	verifier, err := scramVerifier(password)
	if err != nil {
		log.Printf("[ERROR] db replication: verifier for %s: %v", g.ID, err)
		s.fail(g, errResult, "")
		return
	}
	image := imageRef(&in)
	version := displayVersion(in.Version)
	step := StepPreparing
	applied, err := s.repo.Transition(g.ID, []Status{StatusProvisioning}, []string{StepChecking}, Update{
		Step: &step, Password: &sealed, Image: &image, PGVersion: &version,
		PGData: &in.PGData, DataMount: &in.DataMount, AdminUser: &in.AdminUser, ServerArgs: in.ServerArgs,
		Warnings: replicaWarnings(&in),
	})
	if err != nil || !applied {
		if err != nil {
			log.Printf("[ERROR] db replication: start preparing %s: %v", g.ID, err)
		}
		return
	}
	g = s.reload(g)
	primaryIP, replicaIP, err := s.vpnAddresses(g.PrimaryNodeID, g.ReplicaNodeID)
	if err != nil {
		s.fail(g, errNodeLost, "")
		return
	}
	params := map[string]any{
		"container": g.PrimaryContainer, "group_id": g.ID, "password_verifier": verifier,
		"listen_ip": primaryIP, "replica_ip": replicaIP, "sync": g.Mode == ModeSync, "wal_keep_limit_mb": g.WalKeepLimitMB,
	}
	if _, err := s.dispatch(g, g.PrimaryNodeID, cmdPrepare, jobPrepare, params, []string{"password_verifier"}); err != nil {
		s.fail(g, errDispatch, "")
		return
	}
	s.announce(g)
}

type prepareOutput struct {
	Host  string `json:"host"`
	Port  string `json:"port"`
	Slot  string `json:"slot"`
	Relay string `json:"relay"`
}

func (s *Service) prepareFinished(g *Group, jobID string, succeeded bool, output string) {
	if g.Status != StatusProvisioning || g.Step != StepPreparing {
		return
	}
	if !succeeded {
		// db.replication.prepare undoes its own changes when it fails.
		s.fail(g, errPrepare, jobID)
		return
	}
	primaryIP, replicaIP, err := s.vpnAddresses(g.PrimaryNodeID, g.ReplicaNodeID)
	var out prepareOutput
	if err != nil || json.Unmarshal([]byte(output), &out) != nil || out.Host != primaryIP ||
		!safePort.MatchString(out.Port) || out.Slot != slotName(g.ID) {
		s.failAndClean(g, errResult, jobID)
		return
	}
	step := StepCopying
	relay := out.Relay
	if !safeContainerName.MatchString(relay) {
		relay = ""
	}
	applied, err := s.repo.Transition(g.ID, []Status{StatusProvisioning}, []string{StepPreparing}, Update{
		Step: &step, PrimaryHost: &out.Host, PrimaryPort: &out.Port, Relay: &relay,
	})
	if err != nil || !applied {
		if err != nil {
			log.Printf("[ERROR] db replication: start copying %s: %v", g.ID, err)
		}
		return
	}
	g = s.reload(g)
	if g.PasswordSealed == nil {
		s.failAndClean(g, errSecretBox, "")
		return
	}
	password, err := s.box.Open(*g.PasswordSealed, g.ID)
	if err != nil {
		log.Printf("[ERROR] db replication: open password of %s: %v", g.ID, err)
		s.failAndClean(g, errSecretBox, "")
		return
	}
	params := map[string]any{
		"group_id": g.ID, "container": g.ReplicaContainer, "image": deref(g.Image),
		"pgdata": deref(g.PGData), "data_mount": deref(g.DataMount), "server_args": nonNil(g.ServerArgs),
		"admin_user": deref(g.AdminUser), "primary_host": out.Host, "primary_port": out.Port, "password": password,
	}
	if g.PublishReplica {
		params["publish_ip"] = replicaIP
	}
	if _, err := s.dispatch(g, g.ReplicaNodeID, cmdCreate, jobCreate, params, []string{"password"}); err != nil {
		s.failAndClean(g, errDispatch, "")
		return
	}
	s.announce(g)
}

func (s *Service) createFinished(g *Group, jobID string, succeeded bool, output string) {
	if g.Status != StatusProvisioning || g.Step != StepCopying {
		return
	}
	if !succeeded {
		// db.replica.create removes what it created; the primary's settings are undone here.
		s.failAndClean(g, errCreate, jobID)
		return
	}
	var out struct {
		PublishedPort string `json:"published_port"`
	}
	_ = json.Unmarshal([]byte(output), &out)
	streaming, none, zero := StatusStreaming, StepNone, 0
	u := Update{Status: &streaming, Step: &none, FailedChecks: &zero, ClearError: true}
	if safePort.MatchString(out.PublishedPort) {
		u.ReplicaPort = &out.PublishedPort
	}
	if applied, err := s.repo.Transition(g.ID, []Status{StatusProvisioning}, []string{StepCopying}, u); err != nil || !applied {
		if err != nil {
			log.Printf("[ERROR] db replication: finish %s: %v", g.ID, err)
		}
		return
	}
	g = s.reload(g)
	s.applyEndpoints(g)
	s.announce(g)
}

// statusOutput is db.replication.status's output.
type statusOutput struct {
	Running           bool    `json:"running"`
	RelayRestored     bool    `json:"relay_restored"`
	ReplicaConnected  bool    `json:"replica_connected"`
	ReplayLagSeconds  float64 `json:"replay_lag_seconds"`
	SlotExists        bool    `json:"slot_exists"`
	SlotWalStatus     string  `json:"slot_wal_status"`
	SlotRetainedBytes int64   `json:"slot_retained_bytes"`
	InRecovery        bool    `json:"in_recovery"`
}

func (s *Service) statusFinished(g *Group, kind string, succeeded bool, output string) {
	if !isRunning(g.Status) {
		return
	}
	var parsed statusOutput
	if !succeeded || json.Unmarshal([]byte(output), &parsed) != nil {
		output = `{}` // a node that could not answer counts as a bad check
	}
	primaryRaw, replicaRaw, err := s.repo.SaveStatus(g.ID, kind, output)
	if err != nil {
		log.Printf("[ERROR] db replication: save status of %s: %v", g.ID, err)
		return
	}
	// Each poll sends both sides; the group is judged once per poll, when the primary reports.
	if kind != jobStatusPrimary {
		return
	}
	var primary, replica statusOutput
	if primaryRaw != nil {
		_ = json.Unmarshal([]byte(*primaryRaw), &primary)
	}
	if primary.RelayRestored {
		log.Printf("[db-replication] group %s: the primary's node brought the relay back", g.ID)
	}
	replicaKnown := replicaRaw != nil
	if replicaKnown {
		_ = json.Unmarshal([]byte(*replicaRaw), &replica)
	}
	healthy := primary.Running && primary.ReplicaConnected && primary.SlotExists && primary.SlotWalStatus != "lost" &&
		(!replicaKnown || (replica.Running && replica.InRecovery))

	checks := 0
	if !healthy {
		checks = g.FailedChecks + 1
	}
	status := g.Status
	switch {
	case healthy && time.Duration(primary.ReplayLagSeconds*float64(time.Second)) > LagThreshold:
		status = StatusLagging
	case healthy:
		status = StatusStreaming
	case checks >= brokenAfterChecks:
		status = StatusBroken
	}
	now := s.now()
	lag, retained := primary.ReplayLagSeconds, primary.SlotRetainedBytes
	u := Update{Status: &status, FailedChecks: &checks, CheckedAt: &now, LagSeconds: &lag, RetainedBytes: &retained}
	if applied, err := s.repo.Transition(g.ID, runningStatuses, nil, u); err != nil || !applied {
		if err != nil {
			log.Printf("[ERROR] db replication: update status of %s: %v", g.ID, err)
		}
		return
	}
	if status != g.Status {
		s.announce(s.reload(g))
	}
	// A synchronous primary without its replica cannot commit: stop it waiting.
	if status == StatusBroken && g.Mode == ModeSync && s.dispatcher.IsNodeConnected(g.PrimaryNodeID) {
		if _, err := s.dispatch(g, g.PrimaryNodeID, cmdAsync, jobAutoAsync,
			map[string]any{"container": g.PrimaryContainer, "group_id": g.ID}, nil); err != nil {
			log.Printf("[ERROR] db replication: switch %s to async: %v", g.ID, err)
		}
	}
}

func (s *Service) promoteFinished(g *Group, jobID string, succeeded bool) {
	if !isRunning(g.Status) {
		return
	}
	if !succeeded {
		msg := errPromote
		_, _ = s.repo.Transition(g.ID, runningStatuses, nil, Update{Error: &msg, FailedJobID: &jobID})
		s.announce(s.reload(g))
		return
	}
	promoted := StatusPromoted
	if applied, err := s.repo.Transition(g.ID, runningStatuses, nil, Update{Status: &promoted, ClearError: true}); err != nil || !applied {
		return
	}
	g = s.reload(g)
	s.applyEndpoints(g)
	// The old primary keeps a slot and a rule for a replica that no longer follows it.
	if s.dispatcher.IsNodeConnected(g.PrimaryNodeID) {
		_, _ = s.dispatch(g, g.PrimaryNodeID, cmdCleanup, jobCleanupPrimary,
			map[string]any{"container": g.PrimaryContainer, "group_id": g.ID}, nil)
	}
	s.announce(s.reload(g))
}

func (s *Service) asyncFinished(g *Group, kind, jobID string, succeeded bool) {
	if !succeeded {
		msg := errAsync
		_, _ = s.repo.Transition(g.ID, runningStatuses, nil, Update{Error: &msg, FailedJobID: &jobID})
		s.announce(s.reload(g))
		return
	}
	async := ModeAsync
	u := Update{Mode: &async}
	if kind == jobAutoAsync {
		u.Warnings = []string{"the replica stopped answering, so the primary no longer waits for it: the group is asynchronous now"}
	}
	if applied, _ := s.repo.Transition(g.ID, runningStatuses, nil, u); applied {
		s.announce(s.reload(g))
	}
}

func (s *Service) removalFinished(g *Group, jobID string, succeeded bool) {
	if g.Status != StatusRemoving {
		return
	}
	if !succeeded {
		s.failRemoval(g, jobID)
		return
	}
	done, err := s.repo.CountRemoval(g.ID)
	if err != nil {
		log.Printf("[ERROR] db replication: count removal of %s: %v", g.ID, err)
		return
	}
	if done < 2 { // the primary's cleanup and the replica's removal
		return
	}
	if err := s.repo.Delete(g.ID); err != nil {
		log.Printf("[ERROR] db replication: delete %s: %v", g.ID, err)
		return
	}
	s.announce(g)
}

// PollStatus asks both nodes of every set-up group for its replication status.
func (s *Service) PollStatus() {
	groups, err := s.repo.ListRunning()
	if err != nil {
		log.Printf("[ERROR] db replication: list groups: %v", err)
		return
	}
	for _, g := range groups {
		s.reconcileEndpoints(g)
		for _, side := range []struct{ node, container, role, kind string }{
			{g.ReplicaNodeID, g.ReplicaContainer, "replica", jobStatusReplica},
			{g.PrimaryNodeID, g.PrimaryContainer, "primary", jobStatusPrimary},
		} {
			params := map[string]any{"container": side.container, "group_id": g.ID, "role": side.role}
			// The primary's node brings the relay back on the same address if it was removed.
			if side.role == "primary" && deref(g.Relay) != "" && deref(g.PrimaryHost) != "" && deref(g.PrimaryPort) != "" {
				params["relay_listen_ip"], params["relay_port"] = *g.PrimaryHost, *g.PrimaryPort
			}
			if !s.dispatcher.IsNodeConnected(side.node) {
				// Unreachable counts as a bad check, without leaving a pending job behind.
				s.statusFinished(g, side.kind, false, "")
				g = s.reload(g)
				continue
			}
			if _, err := s.dispatch(g, side.node, cmdStatus, side.kind, params, nil); err != nil {
				log.Printf("[ERROR] db replication: status of %s: %v", g.ID, err)
			}
		}
	}
}

// FailStale fails the groups whose set-up or removal stopped reporting. A switch that stopped reporting
// leaves the group broken: its nodes may be halfway.
func (s *Service) FailStale() (int, error) {
	groups, err := s.repo.ListStale(s.now().Add(-removingStaleAfter))
	if err != nil {
		return 0, err
	}
	n := 0
	for _, g := range groups {
		if g.Status == StatusProvisioning && g.UpdatedAt.After(s.now().Add(-provisioningStaleAfter)) {
			continue
		}
		failed, msg := StatusFailed, errStale
		if g.Status == StatusSwitching {
			failed = StatusBroken
		}
		none := StepNone
		if applied, _ := s.repo.Transition(g.ID, []Status{g.Status}, nil, Update{Status: &failed, Step: &none, Error: &msg}); applied {
			n++
			s.announce(s.reload(g))
		}
	}
	return n, nil
}

// dispatch records a job for the group and sends it. Params named in secret are stored redacted with the
// job and only reach the agent.
func (s *Service) dispatch(g *Group, nodeID, command, kind string, params map[string]any, secret []string) (string, error) {
	return s.dispatchJob(g, "", nodeID, command, kind, params, secret, nil)
}

// dispatchJob is dispatch for a job that may belong to an access point; recorded runs once the job is
// recorded and before it is sent, so its result cannot arrive first.
func (s *Service) dispatchJob(g *Group, endpointID, nodeID, command, kind string, params map[string]any,
	secret []string, recorded func(jobID string) error) (string, error) {
	sent, _ := json.Marshal(params)
	stored := sent
	if len(secret) > 0 {
		copyParams := make(map[string]any, len(params))
		for k, v := range params {
			copyParams[k] = v
		}
		for _, k := range secret {
			copyParams[k] = redacted
		}
		stored, _ = json.Marshal(copyParams)
	}
	j, err := s.jobs.DispatchWithParams(nodeID, command, jobs.CommandTypeDefault, string(stored))
	if err != nil {
		return "", fmt.Errorf("create %s job: %w", command, err)
	}
	if err := s.repo.AddJob(j.ID, g.ID, endpointID, kind); err != nil {
		return "", fmt.Errorf("record %s job: %w", command, err)
	}
	if recorded != nil {
		if err := recorded(j.ID); err != nil {
			return "", fmt.Errorf("record %s job: %w", command, err)
		}
	}
	if err := s.dispatcher.DispatchJobWithParams(nodeID, j.ID, command, jobs.CommandTypeDefault, string(sent)); err != nil {
		log.Printf("[db-replication] node %s not connected, %s job %s stays pending: %v", nodeID, command, j.ID, err)
	}
	return j.ID, nil
}

func (s *Service) fail(g *Group, msg, jobID string) {
	failed, none := StatusFailed, StepNone
	u := Update{Status: &failed, Step: &none, Error: &msg}
	if jobID != "" {
		u.FailedJobID = &jobID
	}
	if applied, err := s.repo.Transition(g.ID, []Status{StatusProvisioning}, nil, u); err != nil {
		log.Printf("[ERROR] db replication: fail %s: %v", g.ID, err)
	} else if applied {
		s.announce(s.reload(g))
	}
}

// failAndClean fails a group whose primary was already prepared, and undoes that preparation.
func (s *Service) failAndClean(g *Group, msg, jobID string) {
	s.fail(g, msg, jobID)
	if s.dispatcher.IsNodeConnected(g.PrimaryNodeID) {
		_, _ = s.dispatch(g, g.PrimaryNodeID, cmdCleanup, jobCleanupPrimary,
			map[string]any{"container": g.PrimaryContainer, "group_id": g.ID}, nil)
	}
}

func (s *Service) failRemoval(g *Group, jobID string) {
	failed, msg := StatusFailed, errRemoval
	u := Update{Status: &failed, Error: &msg}
	if jobID != "" {
		u.FailedJobID = &jobID
	}
	if applied, _ := s.repo.Transition(g.ID, []Status{StatusRemoving}, nil, u); applied {
		s.announce(s.reload(g))
	}
}

func (s *Service) reload(g *Group) *Group {
	if fresh, err := s.repo.GetByID(g.ID); err == nil && fresh != nil {
		return fresh
	}
	return g
}

func (s *Service) announce(g *Group) {
	if s.publish == nil || g == nil {
		return
	}
	// The access points' nodes hear about the group too: a copy keeps the caller's group as it was.
	if g.Endpoints == nil {
		c := *g
		s.withEndpoints(&c)
		g = &c
	}
	s.publish(g)
}

// slotName mirrors the agent's replicationSlot.
func slotName(groupID string) string {
	return "autohost_" + strings.ReplaceAll(groupID, "-", "_")
}

func isRunning(st Status) bool {
	for _, r := range runningStatuses {
		if st == r {
			return true
		}
	}
	return false
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
