// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package dbreplication

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// applies returns the db.proxy.apply jobs sent to a node, in order.
func (h *harness) applies(node string) []*sentJob {
	var out []*sentJob
	for _, j := range h.agents.jobs {
		if j.command == cmdProxyApply && j.node == node {
			out = append(out, j)
		}
	}
	return out
}

func (h *harness) lastApply(node string) map[string]any {
	h.t.Helper()
	a := h.applies(node)
	if len(a) == 0 {
		h.t.Fatalf("no apply sent to %s; sent %v", node, h.agents.commands())
	}
	return params(h.t, a[len(a)-1])
}

func (h *harness) endpoint(g *Group) *Endpoint {
	h.t.Helper()
	e, err := h.svc.CreateEndpoint("alice", g.ID, EndpointRequest{NodeID: appNode, Networks: []string{"app-net"}})
	if err != nil {
		h.t.Fatalf("create access point: %v", err)
	}
	return e
}

func TestEndpoint_FollowsThePrimaryThroughASwitch(t *testing.T) {
	h := newHarness(t)
	g := h.provision(ModeAsync)
	e := h.endpoint(g)
	if e.Alias != "postgres-proxy" || e.Status != EndpointApplying {
		t.Fatalf("access point %+v", e)
	}
	p := h.lastApply(appNode)
	if p["target_host"] != primaryVPN || p["target_port"] != "5432" || p["paused"] != false || p["alias"] != "postgres-proxy" ||
		p["group_id"] != g.ID || p["publish_ip"] != nil {
		t.Fatalf("apply %v", p)
	}
	h.reportJob(h.applies(appNode)[0], true, map[string]any{"target": primaryVPN + ":5432", "paused": false})
	got, _ := h.repo.GetEndpoint(e.ID)
	if got.Status != EndpointReady || deref(got.Target) != primaryVPN+":5432" {
		t.Fatalf("after apply: %+v", got)
	}

	h.switchRoles(g.ID, primaryNode, replicaNode, replicaVPN)
	if p := h.lastApply(appNode); p["target_host"] != replicaVPN || p["target_port"] != "32768" {
		t.Fatalf("after the switch the proxy goes to %v:%v", p["target_host"], p["target_port"])
	}
	// The proxies follow the new primary before the old one starts as its replica.
	cmds := h.agents.commands()
	follow := slices.Index(cmds, cmdSwitchFollow)
	if follow < 1 || cmds[follow-1] != cmdProxyApply {
		t.Fatalf("order of jobs: %v", cmds)
	}
	// The alias stays the original container's.
	if p := h.lastApply(appNode); p["alias"] != "postgres-proxy" {
		t.Fatalf("alias after the switch %v", p["alias"])
	}

	h.switchRoles(g.ID, replicaNode, primaryNode, primaryVPN)
	if p := h.lastApply(appNode); p["target_host"] != primaryVPN || p["target_port"] != "32768" {
		t.Fatalf("after switching back the proxy goes to %v:%v", p["target_host"], p["target_port"])
	}
}

func TestEndpoint_OnlyTheLastApplyCounts(t *testing.T) {
	h := newHarness(t)
	g := h.provision(ModeAsync)
	e := h.endpoint(g)
	if _, err := h.svc.UpdateEndpoint("alice", g.ID, e.ID, EndpointRequest{Networks: []string{"app-net", "other"}}); err != nil {
		t.Fatal(err)
	}
	a := h.applies(appNode)
	if len(a) != 2 {
		t.Fatalf("%d applies", len(a))
	}
	h.reportJob(a[0], false, "")
	if got, _ := h.repo.GetEndpoint(e.ID); got.Status != EndpointApplying {
		t.Fatalf("an older apply changed the access point: %+v", got)
	}
	h.reportJob(a[1], true, map[string]any{"target": primaryVPN + ":5432"})
	if got, _ := h.repo.GetEndpoint(e.ID); got.Status != EndpointReady || len(got.Networks) != 2 {
		t.Fatalf("after the last apply: %+v", got)
	}
	// A failure is kept with its job.
	_, _ = h.svc.UpdateEndpoint("alice", g.ID, e.ID, EndpointRequest{Networks: []string{"app-net"}})
	h.reportJob(h.applies(appNode)[2], false, "")
	if got, _ := h.repo.GetEndpoint(e.ID); got.Status != EndpointFailed || deref(got.Error) != errEndpointApply || got.FailedJobID == nil {
		t.Fatalf("after a failed apply: %+v", got)
	}
}

func TestEndpoint_Validation(t *testing.T) {
	h := newHarness(t)
	g := h.provision(ModeAsync)
	tooMany := make([]string, 17)
	for i := range tooMany {
		tooMany[i] = "net" + strings.Repeat("x", i+1)
	}
	cases := []struct {
		name string
		user string
		req  EndpointRequest
		want error
	}{
		{"another user's group", "bob", EndpointRequest{NodeID: appNode, Networks: []string{"a"}}, ErrGroupNotFound},
		{"default bridge", "alice", EndpointRequest{NodeID: appNode, Networks: []string{"bridge"}}, ErrInvalidNetworks},
		{"host network", "alice", EndpointRequest{NodeID: appNode, Networks: []string{"host"}}, ErrInvalidNetworks},
		{"cluster network", "alice", EndpointRequest{NodeID: appNode, Networks: []string{"autohost-dbnet-x"}}, ErrInvalidNetworks},
		{"network as an option", "alice", EndpointRequest{NodeID: appNode, Networks: []string{"--x"}}, ErrInvalidNetworks},
		{"repeated network", "alice", EndpointRequest{NodeID: appNode, Networks: []string{"a", "a"}}, ErrInvalidNetworks},
		{"too many networks", "alice", EndpointRequest{NodeID: appNode, Networks: tooMany}, ErrInvalidNetworks},
		{"bad port", "alice", EndpointRequest{NodeID: appNode, PublishPort: "70000"}, ErrInvalidPublishPort},
		{"port range", "alice", EndpointRequest{NodeID: appNode, PublishPort: "1-2"}, ErrInvalidPublishPort},
		{"nowhere to listen", "alice", EndpointRequest{NodeID: appNode}, ErrEndpointNoListener},
		{"bad alias", "alice", EndpointRequest{NodeID: appNode, Alias: "a b", Networks: []string{"a"}}, ErrInvalidContainer},
		{"unknown node", "alice", EndpointRequest{NodeID: "44444444-4444-4444-8444-444444444444", Networks: []string{"a"}}, ErrNodeOffline},
	}
	for _, c := range cases {
		if _, err := h.svc.CreateEndpoint(c.user, g.ID, c.req); err != c.want {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
	h.agents.offline[appNode] = true
	if _, err := h.svc.CreateEndpoint("alice", g.ID, EndpointRequest{NodeID: appNode, Networks: []string{"a"}}); err != ErrNodeOffline {
		t.Errorf("offline node: %v", err)
	}
	h.agents.offline[appNode] = false
	if len(h.applies(appNode)) > 0 {
		t.Fatal("a rejected access point was applied")
	}

	e := h.endpoint(g)
	if _, err := h.svc.CreateEndpoint("alice", g.ID, EndpointRequest{NodeID: appNode, Networks: []string{"b"}}); err != ErrEndpointExists {
		t.Errorf("second access point on the node: %v", err)
	}
	other := h.provisionContainer("other")
	if _, _, err := h.svc.GetEndpoint("alice", other.ID, e.ID); err != ErrEndpointNotFound {
		t.Errorf("access point through another group: %v", err)
	}
	if err := h.svc.DeleteEndpoint("bob", g.ID, e.ID); err != ErrGroupNotFound {
		t.Errorf("another user deleted it: %v", err)
	}
}

func TestEndpoint_PublishedOnTheNodesVPNAddress(t *testing.T) {
	h := newHarness(t)
	g := h.provision(ModeAsync)
	if _, err := h.svc.CreateEndpoint("alice", g.ID, EndpointRequest{NodeID: primaryNode, PublishPort: "5432"}); err != nil {
		t.Fatal(err)
	}
	p := h.lastApply(primaryNode)
	if p["publish_ip"] != primaryVPN || p["publish_port"] != "5432" || len(p["networks"].([]any)) != 0 {
		t.Fatalf("apply %v", p)
	}
}

func TestEndpoint_PromotedGroup(t *testing.T) {
	t.Run("an unpublished replica leaves the proxies paused", func(t *testing.T) {
		h := newHarness(t)
		g := h.provision(ModeAsync)
		h.endpoint(g)
		_, _ = h.svc.Promote("alice", g.ID)
		h.report(cmdPromote, true, `{}`)
		if p := h.lastApply(appNode); p["paused"] != true || p["target_host"] != nil {
			t.Fatalf("apply after promote %v", p)
		}
	})
	t.Run("a published replica takes the primary's place", func(t *testing.T) {
		h := newHarness(t)
		g := h.provision(ModeAsync)
		port := "32770"
		h.repo.groups[g.ID].ReplicaPort = &port
		h.endpoint(g)
		_, _ = h.svc.Promote("alice", g.ID)
		h.report(cmdPromote, true, `{}`)
		if p := h.lastApply(appNode); p["paused"] != false || p["target_host"] != replicaVPN || p["target_port"] != "32770" {
			t.Fatalf("apply after promote %v", p)
		}
	})
}

func TestEndpoint_RemovedWithTheGroup(t *testing.T) {
	h := newHarness(t)
	g := h.provision(ModeAsync)
	h.endpoint(g)
	if _, err := h.svc.Delete("alice", g.ID, false); err != nil {
		t.Fatal(err)
	}
	if j := h.agents.last(t, cmdProxyRemove); j.node != appNode || params(t, j)["group_id"] != g.ID {
		t.Fatalf("remove sent to %s with %s", j.node, j.sent)
	}
}

func TestEndpoint_PollReappliesOnConnectedNodes(t *testing.T) {
	h := newHarness(t)
	h.endpoint(h.provision(ModeAsync))
	ready := map[string]any{"target": primaryVPN + ":5432", "paused": false}
	h.reportJob(h.applies(appNode)[0], true, ready)
	before := len(h.applies(appNode))
	h.svc.PollStatus()
	if len(h.applies(appNode)) != before+1 {
		t.Fatal("the poll did not apply the access point again")
	}
	// The node has not answered yet: the next poll does not pile up another apply...
	h.svc.PollStatus()
	if len(h.applies(appNode)) != before+1 {
		t.Fatal("the poll sent an apply while the last one was pending")
	}
	// ...until the node has had long enough.
	h.svc.now = func() time.Time { return time.Now().Add(endpointApplyPatience + time.Minute) }
	h.svc.PollStatus()
	if len(h.applies(appNode)) != before+2 {
		t.Fatal("the poll gave up on an apply that never came back")
	}
	h.reportJob(h.applies(appNode)[before+1], true, ready)
	h.agents.offline[appNode] = true
	h.svc.PollStatus()
	if len(h.applies(appNode)) != before+2 {
		t.Fatal("the poll queued an apply for an offline node")
	}
}

func TestEndpoint_AnnouncedToItsNode(t *testing.T) {
	h := newHarness(t)
	g := h.provision(ModeAsync)
	e := h.endpoint(g)
	var nodes [][]string
	h.svc.SetPublisher(func(g *Group) { nodes = append(nodes, g.NodeIDs()) })
	h.reportJob(h.applies(appNode)[0], true, map[string]any{"target": primaryVPN + ":5432", "paused": false})
	if len(nodes) != 1 || !slices.Equal(nodes[0], []string{primaryNode, replicaNode, appNode}) {
		t.Fatalf("announced to %v", nodes)
	}
	if got, _ := h.repo.GetEndpoint(e.ID); got.Status != EndpointReady {
		t.Fatalf("access point %+v", got)
	}
}

func TestGroupNodeIDs_OncePerNode(t *testing.T) {
	g := &Group{PrimaryNodeID: "a", ReplicaNodeID: "b", Endpoints: []*Endpoint{{NodeID: "b"}, {NodeID: "c"}, {NodeID: "c"}}}
	if got := g.NodeIDs(); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Fatalf("NodeIDs = %v", got)
	}
}
