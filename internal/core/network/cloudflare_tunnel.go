// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package network

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	defaultCFTunnelName = "autohost-gateway"
	// CloudflareProxyAddr is the local reverse proxy cloudflared forwards unmatched traffic to.
	CloudflareProxyAddr = "127.0.0.1:18080"
	maxTunnelLogLines   = 40
)

var (
	ErrCFRouteNotFound = errors.New("route not found")
	ErrCFDomainTaken   = errors.New("domain is already routed to a node you cannot manage")
	ErrCFInvalidDomain = errors.New("invalid domain")
	ErrCFPersist       = errors.New("could not persist tunnel state")
	cfHostnameRe       = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	cfSubdomainRe      = regexp.MustCompile(`^(?:@|[a-z0-9](?:[a-z0-9.-]{0,200}[a-z0-9])?)$`)
	cfLabelSanitizer   = regexp.MustCompile(`[^a-z0-9-]+`)
	cfAuthURLRe        = regexp.MustCompile(`https://dash\.cloudflare\.com/[^\s"']+`)
	tryCloudflareURLRe = regexp.MustCompile(`https://[a-zA-Z0-9-]+\.trycloudflare\.com`)
	uuidRe             = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
)

// IsValidHostname reports whether s is a DNS hostname accepted for tunnel routes and base domains.
func IsValidHostname(s string) bool { return cfHostnameRe.MatchString(s) }

// CloudflareRouteMirror keeps another view of tunnel routes in sync (the Caddy routes of the master node).
type CloudflareRouteMirror interface {
	Upsert(domain, upstream, userID string)
	Delete(domain string)
}

// CloudflareTunnelConfig wires the tunnel manager's dependencies.
type CloudflareTunnelConfig struct {
	Store GatewayStateStore
	// BaseDir holds config.yml, the downloaded binary and the cloudflared home (.cloudflared/ with cert.pem
	// and tunnel credentials).
	BaseDir string
	// LegacyStatePath is the old state.json, imported once into the store and then renamed.
	LegacyStatePath string
	Mirror          CloudflareRouteMirror
}

// CloudflareTunnelStatus is a snapshot of the tunnel for the API.
type CloudflareTunnelStatus struct {
	Installed      bool
	Authenticated  bool
	Running        bool
	LoginInProcess bool
	LoginURL       string
	LoginError     string
	State          CloudflareTunnelState // copy, including routes
	RecentLogs     []string
}

// CloudflareTunnel manages the master's Cloudflare Tunnel: persisted configuration and routes, the
// cloudflared login/run processes, config.yml, DNS records and the internal reverse proxy. HTTP handlers only
// authenticate/authorize callers.
type CloudflareTunnel struct {
	cfg        CloudflareTunnelConfig
	homeDir    string
	configPath string

	// mu guards the persisted state; mutations go through mutate (copy, persist, publish).
	mu    sync.RWMutex
	state *CloudflareTunnelState

	// procMu guards the cloudflared processes and their transient output.
	procMu       sync.Mutex
	loginCmd     *exec.Cmd
	loginURL     string
	loginErr     string
	loginRunning bool
	tunnelCmd    *exec.Cmd
	logs         []string
}

func NewCloudflareTunnel(cfg CloudflareTunnelConfig) *CloudflareTunnel {
	t := &CloudflareTunnel{
		cfg:        cfg,
		homeDir:    filepath.Join(cfg.BaseDir, ".cloudflared"),
		configPath: filepath.Join(cfg.BaseDir, "config.yml"),
		state:      &CloudflareTunnelState{TunnelName: defaultCFTunnelName, Mode: "managed", Routes: []*CloudflareTunnelRoute{}},
	}
	_ = os.MkdirAll(t.homeDir, 0700)
	t.load()
	return t
}

// Start launches the internal reverse proxy and, if a Cloudflare account is connected, resumes the tunnel.
func (t *CloudflareTunnel) Start() {
	t.startInternalProxy()
	go func() {
		time.Sleep(2 * time.Second)
		if !t.isCertPresent() {
			return
		}
		if t.BaseDomain() == "" {
			if detected := t.detectZoneFromCert(); detected != "" {
				_ = t.mutate(func(st *CloudflareTunnelState) error { st.BaseDomain = detected; return nil })
			}
		}
		if err := t.ensureTunnelAndRun(); err != nil {
			log.Printf("[WARN] cloudflared auto-resume failed: %v", err)
		}
	}()
}

// ─── State and persistence ───────────────────────────────────────────────────

func cloneCFState(st *CloudflareTunnelState) *CloudflareTunnelState {
	out := *st
	out.Routes = make([]*CloudflareTunnelRoute, 0, len(st.Routes))
	for _, r := range st.Routes {
		c := *r
		out.Routes = append(out.Routes, &c)
	}
	return &out
}

func (t *CloudflareTunnel) load() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.cfg.Store == nil {
		log.Printf("[WARN] cloudflared: no state store configured; tunnel routes will not persist")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	st, err := t.cfg.Store.LoadCloudflareTunnelState(ctx)
	if err != nil {
		log.Printf("[ERROR] cloudflared: load state from database: %v", err)
		return
	}
	if st.TunnelID == "" && st.BaseDomain == "" && len(st.Routes) == 0 {
		if imported := t.importLegacyState(ctx); imported != nil {
			st = imported
		}
	}
	if st.TunnelName == "" {
		st.TunnelName = defaultCFTunnelName
	}
	if st.Mode == "" {
		st.Mode = "managed"
	}
	if st.Routes == nil {
		st.Routes = []*CloudflareTunnelRoute{}
	}
	t.state = st
}

func (t *CloudflareTunnel) importLegacyState(ctx context.Context) *CloudflareTunnelState {
	if t.cfg.LegacyStatePath == "" {
		return nil
	}
	data, err := os.ReadFile(t.cfg.LegacyStatePath)
	if err != nil {
		return nil
	}
	var legacy CloudflareTunnelState
	if err := json.Unmarshal(data, &legacy); err != nil {
		log.Printf("[WARN] cloudflared: cannot parse legacy %s: %v", t.cfg.LegacyStatePath, err)
		return nil
	}
	if err := t.cfg.Store.SaveCloudflareTunnelState(ctx, &legacy); err != nil {
		log.Printf("[ERROR] cloudflared: import legacy state into database: %v", err)
		return nil
	}
	reloaded, err := t.cfg.Store.LoadCloudflareTunnelState(ctx)
	if err != nil {
		reloaded = &legacy
	}
	if err := os.Rename(t.cfg.LegacyStatePath, t.cfg.LegacyStatePath+".migrated"); err != nil {
		log.Printf("[WARN] cloudflared: imported legacy state but could not rename %s: %v", t.cfg.LegacyStatePath, err)
	}
	log.Printf("[INFO] cloudflared: imported tunnel state with %d route(s) from legacy %s", len(reloaded.Routes), t.cfg.LegacyStatePath)
	return reloaded
}

// mutate applies fn to a copy of the state, persists it, and publishes it only if the save succeeded.
func (t *CloudflareTunnel) mutate(fn func(st *CloudflareTunnelState) error) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	next := cloneCFState(t.state)
	if err := fn(next); err != nil {
		return err
	}
	if t.cfg.Store == nil {
		return fmt.Errorf("%w: no state store configured", ErrCFPersist)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := t.cfg.Store.SaveCloudflareTunnelState(ctx, next); err != nil {
		log.Printf("[ERROR] cloudflared: persist state: %v", err)
		return fmt.Errorf("%w: %v", ErrCFPersist, err)
	}
	t.state = next
	return nil
}

func (t *CloudflareTunnel) snapshot() *CloudflareTunnelState {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return cloneCFState(t.state)
}

// BaseDomain returns the configured base domain.
func (t *CloudflareTunnel) BaseDomain() string {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.state.BaseDomain
}

// Route returns a copy of the route for domain.
func (t *CloudflareTunnel) Route(domain string) (*CloudflareTunnelRoute, bool) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	for _, rt := range t.state.Routes {
		if strings.EqualFold(rt.Domain, domain) {
			c := *rt
			return &c, true
		}
	}
	return nil, false
}

func (t *CloudflareTunnel) appendLog(line string) {
	line = strings.TrimSpace(line)
	if line == "" {
		return
	}
	t.procMu.Lock()
	defer t.procMu.Unlock()
	t.logs = append(t.logs, line)
	if len(t.logs) > maxTunnelLogLines {
		t.logs = t.logs[len(t.logs)-maxTunnelLogLines:]
	}
}

// Status returns a snapshot of the tunnel.
func (t *CloudflareTunnel) Status() CloudflareTunnelStatus {
	_, binErr := exec.LookPath("cloudflared")
	if binErr != nil {
		_, binErr = os.Stat(filepath.Join(t.cfg.BaseDir, "bin", "cloudflared"))
	}
	st := t.snapshot()
	t.procMu.Lock()
	defer t.procMu.Unlock()
	return CloudflareTunnelStatus{
		Installed:      binErr == nil,
		Authenticated:  t.isCertPresent(),
		Running:        t.tunnelCmd != nil && t.tunnelCmd.Process != nil,
		LoginInProcess: t.loginRunning,
		LoginURL:       t.loginURL,
		LoginError:     t.loginErr,
		State:          *st,
		RecentLogs:     append([]string{}, t.logs...),
	}
}

// ─── Configuration ───────────────────────────────────────────────────────────

// SetBaseDomain validates and stores the platform-wide base domain, then reloads the tunnel if connected.
func (t *CloudflareTunnel) SetBaseDomain(raw string) (string, error) {
	clean := strings.ToLower(strings.TrimSpace(raw))
	clean = strings.TrimPrefix(clean, "https://")
	clean = strings.TrimPrefix(clean, "http://")
	clean = strings.TrimSuffix(clean, "/")
	if clean != "" && !IsValidHostname(clean) {
		return "", fmt.Errorf("%w: base_domain", ErrCFInvalidDomain)
	}
	if err := t.mutate(func(st *CloudflareTunnelState) error { st.BaseDomain = clean; return nil }); err != nil {
		return "", err
	}
	if t.isCertPresent() {
		_ = t.ensureTunnelAndRun()
	}
	return clean, nil
}
