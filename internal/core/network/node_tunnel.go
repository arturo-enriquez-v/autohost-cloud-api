// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package network

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/arturo/autohost-cloud-api/internal/core/jobs"
)

// A node's Cloudflare Tunnel runs on the node: its agent logs in to the user's own Cloudflare account
// (cert.pem never leaves the node), creates a tunnel for the node and serves the routes the API stores here,
// each on 127.0.0.1:<port> of the node. The API only keeps the routes and the last status the agent reported,
// and talks to the agent with cloudflare.* jobs, whose output is that status.

// Agent commands of the node tunnel.
const (
	CmdNodeTunnelLogin      = "cloudflare.login"
	CmdNodeTunnelStatus     = "cloudflare.status"
	CmdNodeTunnelApply      = "cloudflare.apply"
	CmdNodeTunnelDisconnect = "cloudflare.disconnect"
)

const (
	// statusRefreshAfter is how old a status may be before a read asks the node for a new one, and how often
	// at most it asks.
	statusRefreshAfter = 10 * time.Second
	// maxNodeTunnelRoutes mirrors the agent's limit.
	maxNodeTunnelRoutes = 100
	// maxStatusBytes caps what is stored of a status (the agent sends at most 50 log lines).
	maxStatusBytes = 64 << 10
)

var (
	ErrNodeTunnelNodeOffline    = errors.New("the node is not connected")
	ErrNodeTunnelRouteNotFound  = errors.New("route not found")
	ErrNodeTunnelInvalidRoute   = errors.New("invalid route")
	ErrNodeTunnelTooManyRoutes  = fmt.Errorf("a node publishes at most %d hostnames", maxNodeTunnelRoutes)
	ErrNodeTunnelHostOutOfZone  = errors.New("hostname is not in the zone authorized on the node")
	ErrNodeTunnelReservedPort   = errors.New("port is reserved and cannot be published")
	nodeTunnelContainerNameRe   = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	errNodeTunnelDispatchFailed = errors.New("could not send the job to the node")
)

// nodeTunnelReservedPorts mirrors the agent's forbiddenUpstreamPorts (dispatcher/caddy_route.go): ports of
// services that must not be public. The agent refuses them too; if one list changes, change the other.
var nodeTunnelReservedPorts = map[int]string{
	2019: "Caddy Admin API", 22: "SSH", 2375: "Docker Daemon (Plaintext)", 2376: "Docker Daemon (TLS)",
	5432: "PostgreSQL", 6379: "Redis", 3306: "MySQL", 27017: "MongoDB", 2379: "etcd Client", 2380: "etcd Peer",
	10250: "Kubelet API", 9090: "gRPC / Prometheus", 8500: "Consul API",
}

// NodeTunnelRoute is a hostname the node's tunnel publishes.
type NodeTunnelRoute struct {
	NodeID   string `json:"-"`
	Hostname string `json:"hostname"`
	Port     int    `json:"port"`
	// ContainerName is the container the user picked for the port (informational).
	ContainerName string    `json:"container_name"`
	CreatedBy     string    `json:"-"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// NodeTunnelState is what the API keeps of the agent's reports.
type NodeTunnelState struct {
	NodeID      string
	Status      json.RawMessage
	LastError   string
	ReportedAt  *time.Time
	RequestedAt *time.Time
}

// NodeTunnelRepository stores node tunnels and their routes.
type NodeTunnelRepository interface {
	// GetState returns nil, nil when the node never reported a tunnel status.
	GetState(nodeID string) (*NodeTunnelState, error)
	SaveReport(nodeID string, status json.RawMessage, lastError string, at time.Time) error
	// MarkRequested records a status request at `at` unless one was recorded after `since`; it reports
	// whether it did, so concurrent readers send one request.
	MarkRequested(nodeID string, at, since time.Time) (bool, error)
	ListRoutes(nodeID string) ([]*NodeTunnelRoute, error)
	UpsertRoute(r *NodeTunnelRoute) error
	DeleteRoute(nodeID, hostname string) error
	DeleteRoutes(nodeID string) error
}

// NodeTunnelJobs creates and sends jobs (jobs.JobService and the gRPC server).
type NodeTunnelJobs interface {
	DispatchWithParams(nodeID, commandName string, commandType jobs.CommandType, params string) (*jobs.Job, error)
}

// NodeTunnelDispatcher sends jobs to connected agents.
type NodeTunnelDispatcher interface {
	DispatchJobWithParams(nodeID, jobID, commandName string, commandType jobs.CommandType, params string) error
	IsNodeConnected(nodeID string) bool
}

// AgentTunnelRoute is a route as the agent reports it.
type AgentTunnelRoute struct {
	Hostname      string `json:"hostname"`
	Port          int    `json:"port"`
	DNSConfigured bool   `json:"dns_configured"`
	DNSMessage    string `json:"dns_message,omitempty"`
}

// AgentTunnelStatus is the agent's report (autohost-agent internal/adapters/cloudflared.Status).
type AgentTunnelStatus struct {
	Installed       bool               `json:"installed"`
	Authenticated   bool               `json:"authenticated"`
	Zone            string             `json:"zone,omitempty"`
	TunnelID        string             `json:"tunnel_id,omitempty"`
	TunnelName      string             `json:"tunnel_name,omitempty"`
	Running         bool               `json:"running"`
	Connections     int                `json:"connections"`
	LoginInProgress bool               `json:"login_in_progress"`
	LoginURL        string             `json:"login_url,omitempty"`
	Error           string             `json:"error,omitempty"`
	Routes          []AgentTunnelRoute `json:"routes"`
	Logs            []string           `json:"logs"`
}

// NodeTunnelRouteView is a stored route with what the node reported about it.
type NodeTunnelRouteView struct {
	NodeTunnelRoute
	// Applied is true when the node serves the hostname on this port.
	Applied       bool   `json:"applied"`
	DNSConfigured bool   `json:"dns_configured"`
	DNSMessage    string `json:"dns_message"`
}

// NodeTunnelView is a node's tunnel for the API.
type NodeTunnelView struct {
	NodeID string `json:"node_id"`
	// NodeConnected is whether the node's agent is connected: every change needs it.
	NodeConnected   bool                  `json:"node_connected"`
	ReportedAt      *time.Time            `json:"reported_at"`
	Installed       bool                  `json:"installed"`
	Authenticated   bool                  `json:"authenticated"`
	Zone            string                `json:"zone"`
	TunnelID        string                `json:"tunnel_id"`
	TunnelName      string                `json:"tunnel_name"`
	Running         bool                  `json:"running"`
	Connections     int                   `json:"connections"`
	LoginInProgress bool                  `json:"login_in_progress"`
	LoginURL        string                `json:"login_url"`
	Error           string                `json:"error"`
	Routes          []NodeTunnelRouteView `json:"routes"`
	Logs            []string              `json:"logs"`
}

// NodeTunnelService manages the Cloudflare Tunnels that run on nodes.
type NodeTunnelService struct {
	repo       NodeTunnelRepository
	jobs       NodeTunnelJobs
	dispatcher NodeTunnelDispatcher
	publish    func(nodeID string)
	now        func() time.Time
}

func NewNodeTunnelService(repo NodeTunnelRepository, jobSvc NodeTunnelJobs, disp NodeTunnelDispatcher) *NodeTunnelService {
	return &NodeTunnelService{repo: repo, jobs: jobSvc, dispatcher: disp, now: time.Now}
}

// SetPublisher sets the function that announces a node's changed tunnel.
func (s *NodeTunnelService) SetPublisher(fn func(nodeID string)) { s.publish = fn }

// Get returns the node's tunnel. When the stored status is old and the node is connected, it also asks the
// node for a fresh one, which arrives later (see HandleJobResult).
func (s *NodeTunnelService) Get(nodeID string) (*NodeTunnelView, error) {
	view, st, err := s.view(nodeID)
	if err != nil {
		return nil, err
	}
	if view.NodeConnected && (st == nil || st.ReportedAt == nil || s.now().Sub(*st.ReportedAt) > statusRefreshAfter) {
		now := s.now()
		if ok, err := s.repo.MarkRequested(nodeID, now, now.Add(-statusRefreshAfter)); err != nil {
			log.Printf("[ERROR] node tunnel %s: record status request: %v", nodeID, err)
		} else if ok {
			if err := s.send(nodeID, CmdNodeTunnelStatus, nil); err != nil {
				log.Printf("[WARN] node tunnel %s: ask for status: %v", nodeID, err)
			}
		}
	}
	return view, nil
}

func (s *NodeTunnelService) view(nodeID string) (*NodeTunnelView, *NodeTunnelState, error) {
	st, err := s.repo.GetState(nodeID)
	if err != nil {
		return nil, nil, err
	}
	routes, err := s.repo.ListRoutes(nodeID)
	if err != nil {
		return nil, nil, err
	}
	view := &NodeTunnelView{NodeID: nodeID, NodeConnected: s.dispatcher.IsNodeConnected(nodeID), Logs: []string{}}
	reported := map[string]AgentTunnelRoute{}
	if st != nil {
		view.ReportedAt = st.ReportedAt
		var as AgentTunnelStatus
		if len(st.Status) > 0 {
			if err := json.Unmarshal(st.Status, &as); err != nil {
				log.Printf("[WARN] node tunnel %s: unreadable stored status: %v", nodeID, err)
			}
		}
		view.Installed, view.Authenticated, view.Zone = as.Installed, as.Authenticated, as.Zone
		view.TunnelID, view.TunnelName = as.TunnelID, as.TunnelName
		view.Running, view.Connections = as.Running, as.Connections
		view.LoginInProgress, view.LoginURL = as.LoginInProgress, as.LoginURL
		view.Error = st.LastError
		if view.Error == "" {
			view.Error = as.Error
		}
		if as.Logs != nil {
			view.Logs = as.Logs
		}
		for _, r := range as.Routes {
			reported[r.Hostname] = r
		}
	}
	view.Routes = make([]NodeTunnelRouteView, 0, len(routes))
	for _, r := range routes {
		rv := NodeTunnelRouteView{NodeTunnelRoute: *r}
		if got, ok := reported[r.Hostname]; ok && got.Port == r.Port {
			rv.Applied, rv.DNSConfigured, rv.DNSMessage = true, got.DNSConfigured, got.DNSMessage
		}
		view.Routes = append(view.Routes, rv)
	}
	return view, st, nil
}

// StartLogin asks the node to start `cloudflared tunnel login`; the link arrives with its status.
func (s *NodeTunnelService) StartLogin(nodeID string) (*NodeTunnelView, error) {
	if err := s.sendConnected(nodeID, CmdNodeTunnelLogin, nil); err != nil {
		return nil, err
	}
	view, _, err := s.view(nodeID)
	return view, err
}

// Disconnect asks the node to remove its tunnel and Cloudflare login, and forgets the node's routes.
func (s *NodeTunnelService) Disconnect(nodeID string) (*NodeTunnelView, error) {
	if !s.dispatcher.IsNodeConnected(nodeID) {
		return nil, ErrNodeTunnelNodeOffline
	}
	if err := s.repo.DeleteRoutes(nodeID); err != nil {
		return nil, err
	}
	if err := s.send(nodeID, CmdNodeTunnelDisconnect, nil); err != nil {
		return nil, err
	}
	view, _, err := s.view(nodeID)
	return view, err
}

// NodeTunnelRouteInput is a route to add or change.
type NodeTunnelRouteInput struct {
	Hostname      string
	Port          int
	ContainerName string
	UserID        string
}

// NormalizeNodeTunnelHostname lowercases and trims a hostname (and a pasted scheme or trailing slash).
func NormalizeNodeTunnelHostname(raw string) string {
	h := strings.ToLower(strings.TrimSpace(raw))
	h = strings.TrimPrefix(h, "https://")
	h = strings.TrimPrefix(h, "http://")
	return strings.TrimSuffix(h, "/")
}

// UpsertRoute stores a route and sends the node its whole route list.
func (s *NodeTunnelService) UpsertRoute(nodeID string, in NodeTunnelRouteInput) (*NodeTunnelView, error) {
	host := NormalizeNodeTunnelHostname(in.Hostname)
	if !IsValidHostname(host) || len(host) > 253 {
		return nil, fmt.Errorf("%w: invalid hostname", ErrNodeTunnelInvalidRoute)
	}
	if in.Port < 1 || in.Port > 65535 {
		return nil, fmt.Errorf("%w: port must be between 1 and 65535", ErrNodeTunnelInvalidRoute)
	}
	if name, reserved := nodeTunnelReservedPorts[in.Port]; reserved {
		return nil, fmt.Errorf("%w (%d, %s)", ErrNodeTunnelReservedPort, in.Port, name)
	}
	container := strings.TrimSpace(in.ContainerName)
	if container != "" && !nodeTunnelContainerNameRe.MatchString(container) {
		return nil, fmt.Errorf("%w: invalid container_name", ErrNodeTunnelInvalidRoute)
	}
	if !s.dispatcher.IsNodeConnected(nodeID) {
		return nil, ErrNodeTunnelNodeOffline
	}
	current, st, err := s.view(nodeID)
	if err != nil {
		return nil, err
	}
	if st != nil && current.Zone != "" && host != current.Zone && !strings.HasSuffix(host, "."+current.Zone) {
		return nil, fmt.Errorf("%w (%s)", ErrNodeTunnelHostOutOfZone, current.Zone)
	}
	exists := false
	for _, r := range current.Routes {
		if r.Hostname == host {
			exists = true
		}
	}
	if !exists && len(current.Routes) >= maxNodeTunnelRoutes {
		return nil, ErrNodeTunnelTooManyRoutes
	}
	if err := s.repo.UpsertRoute(&NodeTunnelRoute{NodeID: nodeID, Hostname: host, Port: in.Port, ContainerName: container, CreatedBy: in.UserID}); err != nil {
		return nil, err
	}
	if err := s.sendRoutes(nodeID); err != nil {
		return nil, err
	}
	view, _, err := s.view(nodeID)
	return view, err
}

// DeleteRoute removes a route and sends the node its remaining routes.
func (s *NodeTunnelService) DeleteRoute(nodeID, hostname string) (*NodeTunnelView, error) {
	if !s.dispatcher.IsNodeConnected(nodeID) {
		return nil, ErrNodeTunnelNodeOffline
	}
	if err := s.repo.DeleteRoute(nodeID, NormalizeNodeTunnelHostname(hostname)); err != nil {
		return nil, err
	}
	if err := s.sendRoutes(nodeID); err != nil {
		return nil, err
	}
	view, _, err := s.view(nodeID)
	return view, err
}

type applyRoute struct {
	Hostname string `json:"hostname"`
	Port     int    `json:"port"`
}

func (s *NodeTunnelService) sendRoutes(nodeID string) error {
	routes, err := s.repo.ListRoutes(nodeID)
	if err != nil {
		return err
	}
	list := make([]applyRoute, 0, len(routes))
	for _, r := range routes {
		list = append(list, applyRoute{Hostname: r.Hostname, Port: r.Port})
	}
	return s.send(nodeID, CmdNodeTunnelApply, map[string]any{"routes": list})
}

func (s *NodeTunnelService) sendConnected(nodeID, command string, params map[string]any) error {
	if !s.dispatcher.IsNodeConnected(nodeID) {
		return ErrNodeTunnelNodeOffline
	}
	return s.send(nodeID, command, params)
}

// send records a job and hands it to the node. A job that could not be handed over stays pending and is
// sent when the node reconnects.
func (s *NodeTunnelService) send(nodeID, command string, params map[string]any) error {
	raw := ""
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return err
		}
		raw = string(b)
	}
	j, err := s.jobs.DispatchWithParams(nodeID, command, jobs.CommandTypeDefault, raw)
	if err != nil {
		log.Printf("[ERROR] node tunnel %s: create %s job: %v", nodeID, command, err)
		return errNodeTunnelDispatchFailed
	}
	if err := s.dispatcher.DispatchJobWithParams(nodeID, j.ID, command, jobs.CommandTypeDefault, raw); err != nil {
		log.Printf("[WARN] node tunnel %s: %s job %s stays pending: %v", nodeID, command, j.ID, err)
	}
	return nil
}

// IsNodeTunnelCommand reports whether a job belongs to a node tunnel.
func IsNodeTunnelCommand(name string) bool {
	switch name {
	case CmdNodeTunnelLogin, CmdNodeTunnelStatus, CmdNodeTunnelApply, CmdNodeTunnelDisconnect:
		return true
	}
	return false
}

// HandleJobResult stores the status a node tunnel job reported. After a status report, a node that is logged
// in but serves other routes than the stored ones (it lost its state, or a login finished after the routes
// changed) is sent the stored routes again.
func (s *NodeTunnelService) HandleJobResult(job *jobs.Job, succeeded bool, output string) {
	if job == nil || !IsNodeTunnelCommand(job.CommandName) {
		return
	}
	lastError := ""
	if !succeeded {
		lastError = strings.TrimSpace(job.Error)
		if lastError == "" {
			lastError = job.CommandName + " failed on the node"
		}
	}
	var as AgentTunnelStatus
	raw := json.RawMessage(strings.TrimSpace(output))
	if len(raw) == 0 || len(raw) > maxStatusBytes || json.Unmarshal(raw, &as) != nil {
		// A failed command may answer without a status; keep the last one.
		st, err := s.repo.GetState(job.NodeID)
		if err != nil {
			log.Printf("[ERROR] node tunnel %s: load state: %v", job.NodeID, err)
			return
		}
		raw = nil
		if st != nil {
			raw = st.Status
		}
		if len(raw) == 0 {
			raw = json.RawMessage(`{}`)
		}
		if succeeded {
			log.Printf("[WARN] node tunnel %s: %s answered without a readable status", job.NodeID, job.CommandName)
		}
	}
	if err := s.repo.SaveReport(job.NodeID, raw, lastError, s.now()); err != nil {
		log.Printf("[ERROR] node tunnel %s: save status: %v", job.NodeID, err)
		return
	}
	if s.publish != nil {
		s.publish(job.NodeID)
	}
	if job.CommandName == CmdNodeTunnelStatus && succeeded && as.Authenticated {
		s.reconcile(job.NodeID, as.Routes)
	}
}

func (s *NodeTunnelService) reconcile(nodeID string, reported []AgentTunnelRoute) {
	routes, err := s.repo.ListRoutes(nodeID)
	if err != nil {
		log.Printf("[ERROR] node tunnel %s: list routes: %v", nodeID, err)
		return
	}
	want := make([]string, 0, len(routes))
	for _, r := range routes {
		want = append(want, fmt.Sprintf("%s:%d", r.Hostname, r.Port))
	}
	got := make([]string, 0, len(reported))
	for _, r := range reported {
		got = append(got, fmt.Sprintf("%s:%d", r.Hostname, r.Port))
	}
	sort.Strings(want)
	sort.Strings(got)
	if strings.Join(want, ",") == strings.Join(got, ",") {
		return
	}
	log.Printf("[node-tunnel] node %s serves other routes than the stored ones; sending them again", nodeID)
	if err := s.sendRoutes(nodeID); err != nil {
		log.Printf("[WARN] node tunnel %s: resend routes: %v", nodeID, err)
	}
}
