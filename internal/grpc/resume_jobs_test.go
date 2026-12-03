// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package grpcserver

import (
	"sort"
	"testing"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/core/jobs"
	pb "github.com/arturo/autohost-cloud-api/internal/grpc/nodepb"
)

// On reconnect, every pending job that never reached the agent is sent (it used to be only app installs),
// jobs whose result was lost with the previous connection fail instead of running twice, and jobs that
// waited over a day fail without running.
func TestResumePendingJobs(t *testing.T) {
	now := time.Now()
	ago := func(d time.Duration) *time.Time { t := now.Add(-d); return &t }
	pending := func(id string, ct jobs.CommandType, created time.Duration, dispatched *time.Time) *jobs.Job {
		return &jobs.Job{ID: id, NodeID: "node-a", CommandName: "cmd." + id, CommandType: ct, Status: jobs.StatusPending,
			CreatedAt: now.Add(-created), DispatchedAt: dispatched}
	}
	s, jr, _ := newJobResultServer(
		pending("never-sent", jobs.CommandTypeDefault, time.Hour, nil),
		pending("lost", jobs.CommandTypeDefault, time.Hour, ago(30*time.Minute)),
		pending("install-lost", jobs.CommandTypeInstallApp, time.Hour, ago(30*time.Minute)),
		pending("too-old", jobs.CommandTypeCustom, 25*time.Hour, nil),
		pending("this-connection", jobs.CommandTypeDefault, time.Minute, &now),
		&jobs.Job{ID: "other-node", NodeID: "node-b", Status: jobs.StatusPending, CreatedAt: now},
	)
	jr.dispatched = map[string]time.Time{}
	s.registry = newStreamRegistry()
	ns := &nodeStream{send: make(chan *pb.ServerMessage, 16)}
	s.registry.register("node-a", ns)

	s.resumePendingJobs("node-a", now)

	var sent []string
	for len(ns.send) > 0 {
		sent = append(sent, (<-ns.send).GetExecuteJob().GetJobId())
	}
	sort.Strings(sent)
	if want := []string{"install-lost", "never-sent"}; len(sent) != 2 || sent[0] != want[0] || sent[1] != want[1] {
		t.Fatalf("sent %v, want %v", sent, want)
	}
	for _, id := range sent {
		if _, ok := jr.dispatched[id]; !ok {
			t.Errorf("job %s sent but not marked as dispatched", id)
		}
	}
	for id, want := range map[string]jobs.JobStatus{"lost": jobs.StatusFailed, "too-old": jobs.StatusFailed} {
		if jr.updated[id] != want {
			t.Errorf("job %s status %q, want %q", id, jr.updated[id], want)
		}
	}
	for _, id := range []string{"never-sent", "install-lost", "this-connection", "other-node"} {
		if st, ok := jr.updated[id]; ok {
			t.Errorf("job %s was updated to %q", id, st)
		}
	}
}
