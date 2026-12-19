// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package dbreplication

import (
	"encoding/json"
	"log"
	"regexp"
)

// A switchover swaps a streaming group's primary and replica without copying the data again (agent:
// internal/dispatcher/db_replication_switchover.go). Steps, each started by the previous job's result:
//
//	checking   db.inspect on the replica: its node can publish it as a primary
//	stopping   db.switchover.stop on the primary: clean shutdown, returns the end of its WAL
//	promoting  db.switchover.promote on the replica, once it replayed up to there
//	preparing  db.replication.prepare on the promoted replica; then the roles are swapped in the group
//	following  db.switchover.follow on the old primary: it starts as the new primary's replica
//
// Until the replica is promoted, a failure puts everything back (the primary is started again) and the
// group keeps streaming. After that, it is left broken with an error: starting the old primary as it was
// would leave two read-write copies.

const (
	cmdSwitchStop    = "db.switchover.stop"
	cmdSwitchPromote = "db.switchover.promote"
	cmdSwitchFollow  = "db.switchover.follow"
	cmdSwitchRestart = "db.switchover.restart"
)

const (
	errSwitchCheck    = "could not check that the replica can take the primary's place"
	errSwitchStop     = "could not stop the primary cleanly: it is running again"
	errSwitchCatchUp  = "the replica did not catch up with the stopped primary: the primary was started again"
	errSwitchPromote  = "the switch stopped while promoting the replica: the primary is stopped and the replica may be read-write"
	errSwitchPrepare  = "the replica was promoted but could not be prepared as the primary: the old primary is stopped"
	errSwitchFollow   = "the roles were switched, but the old primary could not start as the replica"
	errSwitchSwap     = "the replica was promoted, but the group could not be updated: the old primary is stopped"
	errSwitchPassword = "the replica was promoted, but the replication password could not be read: the old primary is stopped"
)

var pgLSN = regexp.MustCompile(`^[0-9A-F]{1,8}/[0-9A-F]{1,8}$`)

// Switch starts swapping the group's primary and replica. Writes pause from when the primary stops until
// the replica is promoted, usually a few seconds; clients must then connect to the new primary.
func (s *Service) Switch(userID, id string) (*Group, error) {
	g, err := s.Get(userID, id)
	if err != nil {
		return nil, err
	}
	if g.Status != StatusStreaming {
		return nil, ErrNotSwitchable
	}
	if s.box == nil || !s.box.Configured() || g.PasswordSealed == nil {
		return nil, ErrEncryptionUnavailable
	}
	if _, _, err := s.vpnAddresses(g.PrimaryNodeID, g.ReplicaNodeID); err != nil {
		return nil, err
	}
	if !s.dispatcher.IsNodeConnected(g.PrimaryNodeID) || !s.dispatcher.IsNodeConnected(g.ReplicaNodeID) {
		return nil, ErrNodeOffline
	}
	switching, step := StatusSwitching, StepChecking
	ok, err := s.repo.Transition(g.ID, []Status{StatusStreaming}, nil, Update{Status: &switching, Step: &step, ClearError: true})
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNotSwitchable
	}
	g = s.reload(g)
	if _, err := s.dispatch(g, g.ReplicaNodeID, cmdInspect, jobSwitchCheck, map[string]any{"container": g.ReplicaContainer}, nil); err != nil {
		s.abortSwitch(g, StepChecking, errDispatch, "")
		return nil, err
	}
	s.announce(g)
	return g, nil
}

func (s *Service) handleSwitchResult(g *Group, kind, jobID string, succeeded bool, output string) {
	if kind == jobSwitchRestart {
		if !succeeded {
			log.Printf("[db-replication] group %s: the primary could not be started again (job %s)", g.ID, jobID)
		}
		return
	}
	step := map[string]string{
		jobSwitchCheck: StepChecking, jobSwitchStop: StepStopping, jobSwitchPromote: StepPromoting,
		jobSwitchPrepare: StepPreparing, jobSwitchFollow: StepFollowing,
	}[kind]
	if g.Status != StatusSwitching || g.Step != step {
		return
	}
	switch kind {
	case jobSwitchCheck:
		s.switchChecked(g, jobID, succeeded, output)
	case jobSwitchStop:
		s.switchStopped(g, jobID, succeeded, output)
	case jobSwitchPromote:
		s.switchPromoted(g, jobID, succeeded, output)
	case jobSwitchPrepare:
		s.switchPrepared(g, jobID, succeeded, output)
	case jobSwitchFollow:
		s.switchFollowed(g, jobID, succeeded)
	}
}

func (s *Service) switchChecked(g *Group, jobID string, succeeded bool, output string) {
	var in inspectResult
	if !succeeded || json.Unmarshal([]byte(output), &in) != nil {
		s.abortSwitch(g, StepChecking, errSwitchCheck, jobID)
		return
	}
	_, replicaIP, err := s.vpnAddresses(g.PrimaryNodeID, g.ReplicaNodeID)
	if err != nil {
		s.abortSwitch(g, StepChecking, errNodeLost, "")
		return
	}
	if reason := switchBlocker(&in, replicaIP); reason != "" {
		s.abortSwitch(g, StepChecking, "the roles cannot be switched: "+reason, "")
		return
	}
	if !s.advanceSwitch(g, StepChecking, StepStopping) {
		return
	}
	if _, err := s.dispatch(g, g.PrimaryNodeID, cmdSwitchStop, jobSwitchStop,
		map[string]any{"container": g.PrimaryContainer, "group_id": g.ID}, nil); err != nil {
		s.abortSwitch(g, StepStopping, errDispatch, "")
	}
}

func (s *Service) switchStopped(g *Group, jobID string, succeeded bool, output string) {
	if !succeeded {
		// db.switchover.stop starts the primary again when it fails once stopped.
		s.abortSwitch(g, StepStopping, errSwitchStop, jobID)
		return
	}
	var out struct {
		FinalLSN string `json:"final_lsn"`
	}
	if json.Unmarshal([]byte(output), &out) != nil || !pgLSN.MatchString(out.FinalLSN) {
		s.restartPrimary(g)
		s.abortSwitch(g, StepStopping, errResult, jobID)
		return
	}
	if !s.advanceSwitch(g, StepStopping, StepPromoting) {
		return
	}
	if _, err := s.dispatch(g, g.ReplicaNodeID, cmdSwitchPromote, jobSwitchPromote,
		map[string]any{"container": g.ReplicaContainer, "group_id": g.ID, "after_lsn": out.FinalLSN}, nil); err != nil {
		s.restartPrimary(g)
		s.abortSwitch(g, StepPromoting, errDispatch, "")
	}
}

func (s *Service) switchPromoted(g *Group, jobID string, succeeded bool, output string) {
	if !succeeded {
		s.haltSwitch(g, StepPromoting, errSwitchPromote, jobID)
		return
	}
	var out struct {
		Promoted bool `json:"promoted"`
	}
	if json.Unmarshal([]byte(output), &out) != nil {
		s.haltSwitch(g, StepPromoting, errSwitchPromote, jobID)
		return
	}
	if !out.Promoted {
		s.restartPrimary(g)
		s.abortSwitch(g, StepPromoting, errSwitchCatchUp, jobID)
		return
	}
	if !s.advanceSwitch(g, StepPromoting, StepPreparing) {
		return
	}
	password, err := s.box.Open(deref(g.PasswordSealed), g.ID)
	if err != nil {
		log.Printf("[ERROR] db replication: open password of %s: %v", g.ID, err)
		s.haltSwitch(g, StepPreparing, errSwitchPassword, "")
		return
	}
	verifier, err := scramVerifier(password)
	if err != nil {
		log.Printf("[ERROR] db replication: verifier for %s: %v", g.ID, err)
		s.haltSwitch(g, StepPreparing, errSwitchPassword, "")
		return
	}
	primaryIP, replicaIP, err := s.vpnAddresses(g.PrimaryNodeID, g.ReplicaNodeID)
	if err != nil {
		s.haltSwitch(g, StepPreparing, errNodeLost, "")
		return
	}
	params := map[string]any{
		"container": g.ReplicaContainer, "group_id": g.ID, "password_verifier": verifier,
		"listen_ip": replicaIP, "replica_ip": primaryIP, "sync": g.Mode == ModeSync, "wal_keep_limit_mb": g.WalKeepLimitMB,
	}
	if _, err := s.dispatch(g, g.ReplicaNodeID, cmdPrepare, jobSwitchPrepare, params, []string{"password_verifier"}); err != nil {
		s.haltSwitch(g, StepPreparing, errDispatch, "")
	}
}

func (s *Service) switchPrepared(g *Group, jobID string, succeeded bool, output string) {
	if !succeeded {
		s.haltSwitch(g, StepPreparing, errSwitchPrepare, jobID)
		return
	}
	_, replicaIP, err := s.vpnAddresses(g.PrimaryNodeID, g.ReplicaNodeID)
	var out prepareOutput
	if err != nil || json.Unmarshal([]byte(output), &out) != nil || out.Host != replicaIP ||
		!safePort.MatchString(out.Port) || out.Slot != slotName(g.ID) {
		s.haltSwitch(g, StepPreparing, errResult, jobID)
		return
	}
	relay := out.Relay
	if !safeContainerName.MatchString(relay) {
		relay = ""
	}
	// The copy the group created is published on its node's VPN address when asked: it is the replica's
	// address again when it goes back to being the replica.
	replicaPort := ""
	if g.Switched && g.PublishReplica && deref(g.Relay) == "" {
		replicaPort = deref(g.PrimaryPort)
	}
	step := StepFollowing
	applied, err := s.repo.Transition(g.ID, []Status{StatusSwitching}, []string{StepPreparing}, Update{
		SwapRoles: true, Step: &step, PrimaryHost: &out.Host, PrimaryPort: &out.Port, Relay: &relay, ReplicaPort: &replicaPort,
	})
	if err != nil {
		log.Printf("[ERROR] db replication: swap the roles of %s: %v", g.ID, err)
		s.haltSwitch(g, StepPreparing, errSwitchSwap, "")
		return
	}
	if !applied {
		return
	}
	g = s.reload(g)
	// The access points follow the new primary before the old one starts as its replica.
	s.applyEndpoints(g)
	s.announce(g)
	password, err := s.box.Open(deref(g.PasswordSealed), g.ID)
	if err != nil {
		log.Printf("[ERROR] db replication: open password of %s: %v", g.ID, err)
		s.followFailed(g, errSwitchPassword, "")
		return
	}
	params := map[string]any{
		"container": g.ReplicaContainer, "group_id": g.ID,
		"primary_host": out.Host, "primary_port": out.Port, "password": password,
	}
	if _, err := s.dispatch(g, g.ReplicaNodeID, cmdSwitchFollow, jobSwitchFollow, params, []string{"password"}); err != nil {
		s.followFailed(g, errDispatch, "")
	}
}

func (s *Service) switchFollowed(g *Group, jobID string, succeeded bool) {
	if !succeeded {
		s.followFailed(g, errSwitchFollow, jobID)
		return
	}
	streaming, none, zero := StatusStreaming, StepNone, 0
	if applied, _ := s.repo.Transition(g.ID, []Status{StatusSwitching}, []string{StepFollowing},
		Update{Status: &streaming, Step: &none, FailedChecks: &zero, ClearError: true}); applied {
		s.announce(s.reload(g))
	}
}

// advanceSwitch moves a switching group from one step to the next, and reports whether this call did.
func (s *Service) advanceSwitch(g *Group, from, to string) bool {
	applied, err := s.repo.Transition(g.ID, []Status{StatusSwitching}, []string{from}, Update{Step: &to})
	if err != nil {
		log.Printf("[ERROR] db replication: switch %s to %s: %v", g.ID, to, err)
	}
	if err != nil || !applied {
		return false
	}
	s.announce(s.reload(g))
	return true
}

// abortSwitch ends a switch that changed nothing lasting: the group keeps streaming as it was.
func (s *Service) abortSwitch(g *Group, step, msg, jobID string) {
	s.endSwitch(g, step, StatusStreaming, msg, jobID)
}

// haltSwitch ends a switch that went too far to be undone.
func (s *Service) haltSwitch(g *Group, step, msg, jobID string) {
	s.endSwitch(g, step, StatusBroken, msg, jobID)
}

func (s *Service) endSwitch(g *Group, step string, status Status, msg, jobID string) {
	none := StepNone
	u := Update{Status: &status, Step: &none, Error: &msg}
	if jobID != "" {
		u.FailedJobID = &jobID
	}
	if applied, err := s.repo.Transition(g.ID, []Status{StatusSwitching}, []string{step}, u); err != nil {
		log.Printf("[ERROR] db replication: end the switch of %s: %v", g.ID, err)
	} else if applied {
		s.announce(s.reload(g))
	}
}

// followFailed leaves the group broken with the roles switched. A synchronous primary would wait for the
// replica that did not come: it stops waiting.
func (s *Service) followFailed(g *Group, msg, jobID string) {
	s.haltSwitch(g, StepFollowing, msg, jobID)
	if g.Mode == ModeSync && s.dispatcher.IsNodeConnected(g.PrimaryNodeID) {
		if _, err := s.dispatch(g, g.PrimaryNodeID, cmdAsync, jobAutoAsync,
			map[string]any{"container": g.PrimaryContainer, "group_id": g.ID}, nil); err != nil {
			log.Printf("[ERROR] db replication: switch %s to async: %v", g.ID, err)
		}
	}
}

// restartPrimary starts again the primary the switch stopped, while the replica was not promoted.
func (s *Service) restartPrimary(g *Group) {
	if _, err := s.dispatch(g, g.PrimaryNodeID, cmdSwitchRestart, jobSwitchRestart,
		map[string]any{"container": g.PrimaryContainer, "group_id": g.ID}, nil); err != nil {
		log.Printf("[ERROR] db replication: start the primary of %s again: %v", g.ID, err)
	}
}
