// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package dbreplication

import (
	"encoding/json"
	"log"
	"net"
	"slices"
	"strings"
	"time"
)

// Agent commands of access points (autohost-agent internal/dispatcher/db_proxy.go).
const (
	cmdProxyApply  = "db.proxy.apply"
	cmdProxyRemove = "db.proxy.remove"
)

const (
	errEndpointApply = "the node could not apply the access point"
	maxEndpointNets  = 16
)

// endpointOpen are the statuses a group takes new access points in: set up, or being set up or switched.
var endpointOpen = []Status{StatusProvisioning, StatusStreaming, StatusLagging, StatusBroken, StatusSwitching, StatusPromoted}

// desiredTarget is where the group's access points forward: the primary, as the replica reaches it over
// the VPN. A promoted replica takes its place only if it is published; otherwise, and while there is no
// primary, they are paused. The API alone decides this: a proxy never picks a target itself.
func (s *Service) desiredTarget(g *Group) (host, port string, paused bool) {
	switch {
	case isRunning(g.Status) || g.Status == StatusSwitching:
		if deref(g.PrimaryHost) != "" && deref(g.PrimaryPort) != "" {
			return *g.PrimaryHost, *g.PrimaryPort, false
		}
	case g.Status == StatusPromoted && deref(g.ReplicaPort) != "":
		if n, err := s.nodes.GetByID(g.ReplicaNodeID); err == nil && n != nil && n.IPVPN != nil && strings.TrimSpace(*n.IPVPN) != "" {
			return strings.TrimSpace(*n.IPVPN), *g.ReplicaPort, false
		}
	}
	return "", "", true
}

// CreateEndpoint adds an access point to a group of the user. The caller must already have checked the
// user may deploy containers on the node.
func (s *Service) CreateEndpoint(userID, groupID string, req EndpointRequest) (*Endpoint, error) {
	g, err := s.Get(userID, groupID)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(endpointOpen, g.Status) {
		return nil, ErrGroupClosed
	}
	if req.Alias == "" {
		req.Alias = defaultAlias(g)
	}
	if !safeContainerName.MatchString(req.Alias) {
		return nil, ErrInvalidContainer
	}
	if err := s.checkEndpointSpec(req); err != nil {
		return nil, err
	}
	e, err := s.repo.CreateEndpoint(&Endpoint{
		GroupID: g.ID, NodeID: req.NodeID, Alias: req.Alias, Networks: req.Networks, PublishPort: optional(req.PublishPort),
	})
	if err != nil {
		return nil, err
	}
	s.applyEndpoint(g, e)
	s.announce(g)
	return s.reloadEndpoint(e), nil
}

// UpdateEndpoint changes the networks and published port of an access point.
func (s *Service) UpdateEndpoint(userID, groupID, endpointID string, req EndpointRequest) (*Endpoint, error) {
	g, e, err := s.GetEndpoint(userID, groupID, endpointID)
	if err != nil {
		return nil, err
	}
	req.NodeID = e.NodeID
	if err := s.checkEndpointSpec(req); err != nil {
		return nil, err
	}
	if err := s.repo.UpdateEndpointSpec(e.ID, req.Networks, optional(req.PublishPort)); err != nil {
		return nil, err
	}
	e = s.reloadEndpoint(e)
	s.applyEndpoint(g, e)
	s.announce(g)
	return s.reloadEndpoint(e), nil
}

// DeleteEndpoint removes an access point. The proxy is removed from its node when the node gets the job,
// now or when it reconnects.
func (s *Service) DeleteEndpoint(userID, groupID, endpointID string) error {
	g, e, err := s.GetEndpoint(userID, groupID, endpointID)
	if err != nil {
		return err
	}
	s.removeProxy(g, e)
	if err := s.repo.DeleteEndpoint(e.ID); err != nil {
		return err
	}
	s.announce(g)
	return nil
}

// GetEndpoint returns an access point of a group of the user.
func (s *Service) GetEndpoint(userID, groupID, endpointID string) (*Group, *Endpoint, error) {
	g, err := s.Get(userID, groupID)
	if err != nil {
		return nil, nil, err
	}
	e, err := s.repo.GetEndpoint(endpointID)
	if err != nil {
		return nil, nil, err
	}
	if e.GroupID != g.ID {
		return nil, nil, ErrEndpointNotFound
	}
	return g, e, nil
}

func (s *Service) checkEndpointSpec(req EndpointRequest) error {
	if len(req.Networks) > maxEndpointNets {
		return ErrInvalidNetworks
	}
	for i, n := range req.Networks {
		if !safeContainerName.MatchString(n) || n == "bridge" || n == "host" || n == "none" ||
			strings.HasPrefix(n, "autohost-dbnet-") || slices.Contains(req.Networks[:i], n) {
			return ErrInvalidNetworks
		}
	}
	if req.PublishPort != "" && !safePort.MatchString(req.PublishPort) {
		return ErrInvalidPublishPort
	}
	if req.PublishPort != "" {
		if p := parsePort(req.PublishPort); p < 1 || p > 65535 {
			return ErrInvalidPublishPort
		}
	}
	if len(req.Networks) == 0 && req.PublishPort == "" {
		return ErrEndpointNoListener
	}
	n, err := s.nodes.GetByID(req.NodeID)
	if err != nil || n == nil {
		return ErrNodeOffline
	}
	if req.PublishPort != "" && (n.IPVPN == nil || strings.TrimSpace(*n.IPVPN) == "") {
		return ErrNodeWithoutVPN
	}
	if !s.dispatcher.IsNodeConnected(req.NodeID) {
		return ErrNodeOffline
	}
	return nil
}

// applyEndpoint sends an access point's whole desired state to its node.
func (s *Service) applyEndpoint(g *Group, e *Endpoint) {
	host, port, paused := s.desiredTarget(g)
	params := map[string]any{"group_id": g.ID, "alias": e.Alias, "networks": nonNil(e.Networks), "paused": paused}
	if host != "" {
		params["target_host"], params["target_port"] = host, port
	}
	if deref(e.PublishPort) != "" {
		n, err := s.nodes.GetByID(e.NodeID)
		if err != nil || n == nil || n.IPVPN == nil || strings.TrimSpace(*n.IPVPN) == "" {
			log.Printf("[db-replication] access point %s: its node has no VPN address to publish on", e.ID)
			return
		}
		params["publish_ip"], params["publish_port"] = strings.TrimSpace(*n.IPVPN), *e.PublishPort
	}
	if _, err := s.dispatchJob(g, e.ID, e.NodeID, cmdProxyApply, jobEndpointApply, params, nil,
		func(jobID string) error { return s.repo.EndpointApplying(e.ID, jobID) }); err != nil {
		log.Printf("[ERROR] db replication: apply access point %s: %v", e.ID, err)
	}
}

// applyEndpoints sends the desired state to every access point of the group, after its target changed.
// A node that is offline gets it when it reconnects.
func (s *Service) applyEndpoints(g *Group) {
	eps, err := s.repo.ListEndpoints(g.ID)
	if err != nil {
		log.Printf("[ERROR] db replication: list access points of %s: %v", g.ID, err)
		return
	}
	for _, e := range eps {
		s.applyEndpoint(g, e)
	}
}

// endpointApplyPatience is how long the poll waits for an apply before it sends another one.
const endpointApplyPatience = 10 * time.Minute

// reconcileEndpoints applies again the access points of connected nodes: the apply changes nothing when
// the proxy is as it should be, and brings back one that was removed or missed a change. An access point
// still waiting for its last apply is left alone for a while, so a busy node does not pile them up.
func (s *Service) reconcileEndpoints(g *Group) {
	eps, err := s.repo.ListEndpoints(g.ID)
	if err != nil {
		log.Printf("[ERROR] db replication: list access points of %s: %v", g.ID, err)
		return
	}
	for _, e := range eps {
		if e.Status == EndpointApplying && e.UpdatedAt.After(s.now().Add(-endpointApplyPatience)) {
			continue
		}
		if s.dispatcher.IsNodeConnected(e.NodeID) {
			s.applyEndpoint(g, e)
		}
	}
}

// removeEndpoints removes the proxies of every access point of a group that is going away; the rows go
// with the group.
func (s *Service) removeEndpoints(g *Group) {
	eps, err := s.repo.ListEndpoints(g.ID)
	if err != nil {
		log.Printf("[ERROR] db replication: list access points of %s: %v", g.ID, err)
		return
	}
	for _, e := range eps {
		s.removeProxy(g, e)
	}
}

func (s *Service) removeProxy(g *Group, e *Endpoint) {
	if _, err := s.dispatchJob(g, "", e.NodeID, cmdProxyRemove, jobEndpointRemove,
		map[string]any{"group_id": g.ID}, nil, nil); err != nil {
		log.Printf("[ERROR] db replication: remove access point %s: %v", e.ID, err)
	}
}

func (s *Service) endpointJobFinished(g *Group, ref JobRef, jobID string, succeeded bool, output string) {
	if ref.Kind == jobEndpointRemove {
		if !succeeded {
			log.Printf("[db-replication] group %s: a proxy could not be removed (job %s)", g.ID, jobID)
		}
		return
	}
	var out struct {
		Target string `json:"target"`
		Paused bool   `json:"paused"`
	}
	var applied bool
	var err error
	if succeeded && json.Unmarshal([]byte(output), &out) == nil {
		applied, err = s.repo.EndpointApplied(ref.EndpointID, jobID, optional(validTarget(out.Target)), out.Paused)
	} else {
		applied, err = s.repo.EndpointFailed(ref.EndpointID, jobID, errEndpointApply)
	}
	if err != nil {
		log.Printf("[ERROR] db replication: record access point %s: %v", ref.EndpointID, err)
	}
	if applied {
		s.announce(g)
	}
}

// defaultAlias names the proxy after the user's original container, which stays the same when the roles
// are switched.
func defaultAlias(g *Group) string {
	base := g.PrimaryContainer
	if g.Switched {
		base = g.ReplicaContainer
	}
	if len(base) > 122 {
		base = base[:122]
	}
	return base + "-proxy"
}

// validTarget keeps a "host:port" the agent reported, or "" for anything else.
func validTarget(t string) string {
	host, port, err := net.SplitHostPort(t)
	if err != nil || net.ParseIP(host) == nil || !safePort.MatchString(port) {
		return ""
	}
	return t
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func parsePort(p string) int {
	n := 0
	for _, c := range p {
		n = n*10 + int(c-'0')
		if n > 65535 {
			return n
		}
	}
	return n
}

func (s *Service) reloadEndpoint(e *Endpoint) *Endpoint {
	if fresh, err := s.repo.GetEndpoint(e.ID); err == nil && fresh != nil {
		return fresh
	}
	return e
}

// NodeIDs lists the nodes with a container of the group, once each: the primary, the replica and the
// access points' nodes.
func (g *Group) NodeIDs() []string {
	ids := []string{g.PrimaryNodeID}
	if g.ReplicaNodeID != g.PrimaryNodeID {
		ids = append(ids, g.ReplicaNodeID)
	}
	for _, e := range g.Endpoints {
		if !slices.Contains(ids, e.NodeID) {
			ids = append(ids, e.NodeID)
		}
	}
	return ids
}

// withEndpoints fills the access points of groups.
func (s *Service) withEndpoints(groups ...*Group) {
	for _, g := range groups {
		eps, err := s.repo.ListEndpoints(g.ID)
		if err != nil {
			log.Printf("[ERROR] db replication: list access points of %s: %v", g.ID, err)
			eps = []*Endpoint{}
		}
		g.Endpoints = eps
	}
}
