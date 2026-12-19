// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package network

import (
	"context"
	"fmt"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// ResolveRouteDomain computes the full hostname of a route from an explicit domain, or subdomain + base
// (defaulting to the configured base domain), falling back to "<label>.local" for quick tunnels. It returns
// the full domain and the normalized subdomain and base.
func (t *CloudflareTunnel) ResolveRouteDomain(subdomain, baseDomain, domain, nodeHostname string, port int) (string, string, string, error) {
	sub := strings.ToLower(strings.TrimSpace(subdomain))
	base := strings.ToLower(strings.TrimSpace(baseDomain))
	if base == "" {
		base = t.BaseDomain()
	}
	full := strings.ToLower(strings.TrimSpace(domain))
	if full == "" && base != "" {
		if sub == "" || sub == "@" {
			full = base
		} else {
			full = sub + "." + base
		}
	}
	if full == "" {
		if sub != "" && sub != "@" {
			full = sub + ".local"
		} else {
			label := strings.Trim(cfLabelSanitizer.ReplaceAllString(strings.ToLower(nodeHostname), "-"), "-")
			if label == "" {
				label = "node"
			}
			full = fmt.Sprintf("%s-%d.local", label, port)
		}
	}
	// The domain ends up in cloudflared's YAML config and in `cloudflared tunnel route dns --overwrite-dns`.
	if sub != "" && !cfSubdomainRe.MatchString(sub) {
		return "", "", "", fmt.Errorf("%w: subdomain", ErrCFInvalidDomain)
	}
	if base != "" && !IsValidHostname(base) {
		return "", "", "", fmt.Errorf("%w: base_domain", ErrCFInvalidDomain)
	}
	if !IsValidHostname(full) {
		return "", "", "", ErrCFInvalidDomain
	}
	return full, sub, base, nil
}

// CloudflareRouteInput describes a route; Domain must come from ResolveRouteDomain and TargetIP must be an IP.
type CloudflareRouteInput struct {
	Domain         string
	Subdomain      string
	BaseDomain     string
	TargetNodeID   string
	TargetNodeName string
	TargetIP       string
	Port           int
	ContainerID    string
	ContainerName  string
	ContainerImage string
	UserID         string
}

// UpsertRoute stores the route (and the base domain, if given), mirrors it to Caddy and, when a Cloudflare
// account is connected, creates the DNS record and reloads cloudflared. An existing route for the same domain
// is only replaced when allowReplace is true (the caller verified it may manage it); otherwise
// ErrCFDomainTaken is returned.
func (t *CloudflareTunnel) UpsertRoute(in CloudflareRouteInput, allowReplace bool) (*CloudflareTunnelRoute, error) {
	if !IsValidHostname(in.Domain) {
		return nil, ErrCFInvalidDomain
	}
	if net.ParseIP(in.TargetIP) == nil || in.Port <= 0 || in.Port > 65535 {
		return nil, fmt.Errorf("invalid target address")
	}
	now := time.Now().UTC()
	route := CloudflareTunnelRoute{
		Domain: in.Domain, Subdomain: in.Subdomain, BaseDomain: in.BaseDomain,
		TargetNodeID: in.TargetNodeID, TargetNodeName: in.TargetNodeName, TargetIP: in.TargetIP, Port: in.Port,
		Upstream:    net.JoinHostPort(in.TargetIP, strconv.Itoa(in.Port)),
		ContainerID: strings.TrimSpace(in.ContainerID), ContainerName: strings.TrimSpace(in.ContainerName),
		ContainerImage: strings.TrimSpace(in.ContainerImage), CreatedAt: now, UpdatedAt: now,
	}

	var tunnelID string
	err := t.mutate(func(st *CloudflareTunnelState) error {
		if in.BaseDomain != "" {
			st.BaseDomain = in.BaseDomain
		}
		tunnelID = st.TunnelID
		for i, existing := range st.Routes {
			if strings.EqualFold(existing.Domain, route.Domain) {
				if !allowReplace {
					return ErrCFDomainTaken
				}
				route.CreatedAt = existing.CreatedAt
				c := route
				st.Routes[i] = &c
				return nil
			}
		}
		c := route
		st.Routes = append(st.Routes, &c)
		return nil
	})
	if err != nil {
		return nil, err
	}

	if t.cfg.Mirror != nil {
		t.cfg.Mirror.Upsert(route.Domain, route.Upstream, in.UserID)
	}

	if t.isCertPresent() {
		if tunnelID == "" {
			_ = t.ensureTunnelAndRun()
			t.mu.RLock()
			tunnelID = t.state.TunnelID
			t.mu.RUnlock()
		}
		if tunnelID != "" && !strings.HasSuffix(route.Domain, ".local") {
			if configured, msg, ok := t.routeDNS(tunnelID, route.Domain); ok {
				route.DNSConfigured, route.DNSMessage = configured, msg
				_ = t.mutate(func(st *CloudflareTunnelState) error {
					for _, rt := range st.Routes {
						if strings.EqualFold(rt.Domain, route.Domain) {
							rt.DNSConfigured, rt.DNSMessage = configured, msg
						}
					}
					return nil
				})
			}
		}
		_ = t.writeConfig()
		_ = t.restartTunnel()
	}
	return &route, nil
}

// routeDNS points domain at the tunnel (overwriting an existing record). ok is false if cloudflared is missing.
func (t *CloudflareTunnel) routeDNS(tunnelID, domain string) (configured bool, message string, ok bool) {
	binPath, err := t.ensureBinary()
	if err != nil {
		return false, "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binPath, "tunnel", "route", "dns", "--overwrite-dns", tunnelID, domain)
	cmd.Env = t.commandEnv()
	out, dnsErr := cmd.CombinedOutput()
	msg := strings.TrimSpace(string(out))
	t.appendLog("[dns] " + msg)
	return dnsErr == nil, msg, true
}

// DeleteRoute removes a route, its Caddy mirror, and reloads cloudflared.
func (t *CloudflareTunnel) DeleteRoute(domain string) error {
	err := t.mutate(func(st *CloudflareTunnelState) error {
		for i, rt := range st.Routes {
			if strings.EqualFold(rt.Domain, domain) {
				st.Routes = append(st.Routes[:i], st.Routes[i+1:]...)
				return nil
			}
		}
		return ErrCFRouteNotFound
	})
	if err != nil {
		return err
	}
	if t.cfg.Mirror != nil {
		t.cfg.Mirror.Delete(domain)
	}
	if t.isCertPresent() {
		_ = t.writeConfig()
		_ = t.restartTunnel()
	}
	return nil
}

// ─── Reverse proxy ───────────────────────────────────────────────────────────

// ResolveUpstream returns the upstream for a request Host: an exact domain route, or for *.trycloudflare.com
// quick tunnels the most recently added route.
func (t *CloudflareTunnel) ResolveUpstream(host string) string {
	clean := strings.ToLower(strings.TrimSpace(host))
	if idx := strings.IndexByte(clean, ':'); idx != -1 {
		clean = clean[:idx]
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	for _, rt := range t.state.Routes {
		if strings.EqualFold(rt.Domain, clean) {
			return rt.Upstream
		}
	}
	if strings.HasSuffix(clean, ".trycloudflare.com") && len(t.state.Routes) > 0 {
		return t.state.Routes[len(t.state.Routes)-1].Upstream
	}
	return ""
}
