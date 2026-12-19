// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package dbreplication

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// replicaInspect is db.inspect of a replica the agent created: a standby on the group's network.
func replicaInspect() map[string]any {
	in := goodInspect()
	in["in_recovery"] = true
	in["networks"] = []string{"autohost-dbnet-x"}
	return in
}

func params(t *testing.T, j *sentJob) map[string]any {
	t.Helper()
	var p map[string]any
	if err := json.Unmarshal([]byte(j.sent), &p); err != nil {
		t.Fatalf("%s params %q: %v", j.command, j.sent, err)
	}
	return p
}

// switchRoles takes a streaming group through a whole switch; primary and replica are the nodes before it.
func (h *harness) switchRoles(id, primary, replica, replicaIP string) {
	t := h.t
	t.Helper()
	if _, err := h.svc.Switch("alice", id); err != nil {
		t.Fatalf("switch: %v", err)
	}
	if j := h.agents.last(t, cmdInspect); j.node != replica {
		t.Fatalf("check sent to %s", j.node)
	}
	h.report(cmdInspect, true, replicaInspect())
	if j := h.agents.last(t, cmdSwitchStop); j.node != primary {
		t.Fatalf("stop sent to %s", j.node)
	}
	h.report(cmdSwitchStop, true, map[string]any{"final_lsn": "0/3000200"})
	promote := h.agents.last(t, cmdSwitchPromote)
	if promote.node != replica || params(t, promote)["after_lsn"] != "0/3000200" {
		t.Fatalf("promote sent to %s with %s", promote.node, promote.sent)
	}
	h.report(cmdSwitchPromote, true, map[string]any{"promoted": true})
	prepare := h.agents.last(t, cmdPrepare)
	if pp := params(t, prepare); prepare.node != replica || pp["listen_ip"] != replicaIP {
		t.Fatalf("prepare sent to %s with %s", prepare.node, prepare.sent)
	}
	h.report(cmdPrepare, true, map[string]any{"host": replicaIP, "port": "32768", "slot": slotName(id), "relay": "autohost-dbrelay-x"})
	if g := h.group(id); g.Status != StatusSwitching || g.Step != StepFollowing || g.PrimaryNodeID != replica {
		t.Fatalf("after prepare: %s/%s, primary %s", g.Status, g.Step, g.PrimaryNodeID)
	}
	follow := h.agents.last(t, cmdSwitchFollow)
	if fp := params(t, follow); follow.node != primary || fp["primary_host"] != replicaIP || fp["primary_port"] != "32768" {
		t.Fatalf("follow sent to %s with %s", follow.node, follow.sent)
	}
	h.report(cmdSwitchFollow, true, map[string]any{"following": true})
}

func TestSwitch_SwapsTheRolesAndBack(t *testing.T) {
	h := newHarness(t)
	g := h.provision(ModeSync)
	password := params(t, h.agents.last(t, cmdCreate))["password"].(string)

	h.switchRoles(g.ID, primaryNode, replicaNode, replicaVPN)
	got := h.group(g.ID)
	if got.Status != StatusStreaming || got.Step != StepNone || !got.Switched ||
		got.PrimaryNodeID != replicaNode || got.PrimaryContainer != "postgres-replica" ||
		got.ReplicaNodeID != primaryNode || got.ReplicaContainer != "postgres" ||
		deref(got.PrimaryHost) != replicaVPN || deref(got.PrimaryPort) != "32768" {
		t.Fatalf("after the switch: %+v", got)
	}
	// The old primary gets the replication password; the jobs table does not.
	follow := h.agents.last(t, cmdSwitchFollow)
	if params(t, follow)["password"] != password || strings.Contains(follow.stored, password) {
		t.Fatalf("follow sent %s, stored %s", follow.sent, follow.stored)
	}
	prepare := h.agents.last(t, cmdPrepare)
	if !verifierMatches(t, params(t, prepare)["password_verifier"].(string), password) || params(t, prepare)["sync"] != true {
		t.Fatalf("prepare of the new primary: %s", prepare.sent)
	}

	// Deleting would remove the copy, which is the primary now.
	if _, err := h.svc.Delete("alice", g.ID, true); err != ErrSwitched {
		t.Fatalf("delete while switched: %v", err)
	}

	h.switchRoles(g.ID, replicaNode, primaryNode, primaryVPN)
	if got := h.group(g.ID); got.Status != StatusStreaming || got.Switched || got.PrimaryNodeID != primaryNode || got.PrimaryContainer != "postgres" {
		t.Fatalf("after switching back: %+v", got)
	}
	if _, err := h.svc.Delete("alice", g.ID, true); err != nil {
		t.Fatalf("delete after switching back: %v", err)
	}
}

func TestSwitch_OnlyFromStreaming(t *testing.T) {
	h := newHarness(t)
	g := h.provision(ModeAsync)
	if _, err := h.svc.Switch("bob", g.ID); err != ErrGroupNotFound {
		t.Fatalf("another user switched: %v", err)
	}
	h.agents.offline[replicaNode] = true
	if _, err := h.svc.Switch("alice", g.ID); err != ErrNodeOffline {
		t.Fatalf("switch with a node offline: %v", err)
	}
	h.agents.offline[replicaNode] = false
	if _, err := h.svc.Switch("alice", g.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Switch("alice", g.ID); err != ErrNotSwitchable {
		t.Fatalf("switched twice at once: %v", err)
	}
	for _, act := range []func() error{
		func() error { _, err := h.svc.Promote("alice", g.ID); return err },
		func() error { _, err := h.svc.Delete("alice", g.ID, false); return err },
	} {
		if err := act(); err == nil {
			t.Fatal("acted on a group while switching")
		}
	}
}

func TestSwitch_UnreachableReplicaChangesNothing(t *testing.T) {
	h := newHarness(t)
	g := h.provision(ModeAsync)
	if _, err := h.svc.Switch("alice", g.ID); err != nil {
		t.Fatal(err)
	}
	in := replicaInspect()
	in["networks"] = []string{"bridge"}
	h.report(cmdInspect, true, in)
	got := h.group(g.ID)
	if got.Status != StatusStreaming || got.Error == nil || !strings.Contains(*got.Error, "user-defined network") {
		t.Fatalf("got %s %v", got.Status, got.Error)
	}
	if slices.Contains(h.agents.commands(), cmdSwitchStop) {
		t.Fatal("the primary was stopped")
	}
}

func TestSwitch_ReplicaBehindStartsThePrimaryAgain(t *testing.T) {
	h := newHarness(t)
	g := h.provision(ModeAsync)
	if _, err := h.svc.Switch("alice", g.ID); err != nil {
		t.Fatal(err)
	}
	h.report(cmdInspect, true, replicaInspect())
	h.report(cmdSwitchStop, true, map[string]any{"final_lsn": "0/3000200"})
	h.report(cmdSwitchPromote, true, map[string]any{"promoted": false, "reason": "behind"})
	if j := h.agents.last(t, cmdSwitchRestart); j.node != primaryNode || params(t, j)["container"] != "postgres" {
		t.Fatalf("restart sent to %s with %s", j.node, j.sent)
	}
	got := h.group(g.ID)
	if got.Status != StatusStreaming || got.Switched || got.Error == nil || *got.Error != errSwitchCatchUp {
		t.Fatalf("got %s switched=%v %v", got.Status, got.Switched, got.Error)
	}
}

func TestSwitch_FailuresAfterThePrimaryStops(t *testing.T) {
	t.Run("bad stop output starts the primary again", func(t *testing.T) {
		h := newHarness(t)
		g := h.provision(ModeAsync)
		_, _ = h.svc.Switch("alice", g.ID)
		h.report(cmdInspect, true, replicaInspect())
		h.report(cmdSwitchStop, true, map[string]any{"final_lsn": "0/1'; DROP TABLE x"})
		if slices.Contains(h.agents.commands(), cmdSwitchPromote) {
			t.Fatal("promoted with a bad LSN")
		}
		h.agents.last(t, cmdSwitchRestart)
		if got := h.group(g.ID); got.Status != StatusStreaming {
			t.Fatalf("status %s", got.Status)
		}
	})
	t.Run("a failed promotion is not undone", func(t *testing.T) {
		h := newHarness(t)
		g := h.provision(ModeAsync)
		_, _ = h.svc.Switch("alice", g.ID)
		h.report(cmdInspect, true, replicaInspect())
		h.report(cmdSwitchStop, true, map[string]any{"final_lsn": "0/3000200"})
		h.report(cmdSwitchPromote, false, "")
		// The replica may be read-write: starting the old primary would make two.
		if slices.Contains(h.agents.commands(), cmdSwitchRestart) {
			t.Fatal("the old primary was started again")
		}
		if got := h.group(g.ID); got.Status != StatusBroken || deref(got.Error) != errSwitchPromote {
			t.Fatalf("got %s %v", got.Status, got.Error)
		}
	})
	t.Run("a sync primary whose old primary does not follow stops waiting", func(t *testing.T) {
		h := newHarness(t)
		g := h.provision(ModeSync)
		_, _ = h.svc.Switch("alice", g.ID)
		h.report(cmdInspect, true, replicaInspect())
		h.report(cmdSwitchStop, true, map[string]any{"final_lsn": "0/3000200"})
		h.report(cmdSwitchPromote, true, map[string]any{"promoted": true})
		h.report(cmdPrepare, true, map[string]any{"host": replicaVPN, "port": "32768", "slot": slotName(g.ID)})
		h.report(cmdSwitchFollow, false, "")
		got := h.group(g.ID)
		if got.Status != StatusBroken || !got.Switched || got.PrimaryNodeID != replicaNode {
			t.Fatalf("got %s switched=%v primary %s", got.Status, got.Switched, got.PrimaryNodeID)
		}
		if j := h.agents.last(t, cmdAsync); j.node != replicaNode {
			t.Fatalf("async sent to %s", j.node)
		}
	})
}
