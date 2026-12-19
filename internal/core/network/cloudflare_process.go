// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package network

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// StartLogin runs `cloudflared tunnel login` and returns the browser authorization URL (if captured within a
// few seconds). Completion is handled in the background: on success the zone is detected and the tunnel starts.
func (t *CloudflareTunnel) StartLogin() (string, error) {
	binPath, err := t.ensureBinary()
	if err != nil {
		return "", fmt.Errorf("could not prepare cloudflared: %w", err)
	}

	t.procMu.Lock()
	if t.loginCmd != nil && t.loginCmd.Process != nil {
		_ = t.loginCmd.Process.Kill()
	}
	_ = os.Remove(t.certPath()) // force a fresh login
	t.loginURL, t.loginErr, t.loginRunning = "", "", true
	t.procMu.Unlock()

	cmd := exec.Command(binPath, "tunnel", "login")
	cmd.Env = t.commandEnv()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", fmt.Errorf("failed to create stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return "", fmt.Errorf("failed to create stderr pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		t.procMu.Lock()
		t.loginRunning, t.loginErr = false, err.Error()
		t.procMu.Unlock()
		return "", fmt.Errorf("failed to start cloudflared login: %w", err)
	}
	t.procMu.Lock()
	t.loginCmd = cmd
	t.procMu.Unlock()

	urlFound := make(chan string, 1)
	scan := func(rc io.ReadCloser) {
		s := bufio.NewScanner(rc)
		for s.Scan() {
			line := s.Text()
			t.appendLog("[login] " + line)
			if match := cfAuthURLRe.FindString(line); match != "" {
				t.procMu.Lock()
				if t.loginURL == "" {
					t.loginURL = match
					select {
					case urlFound <- match:
					default:
					}
				}
				t.procMu.Unlock()
			}
		}
	}
	go scan(stdout)
	go scan(stderr)

	go func() {
		waitErr := cmd.Wait()
		t.procMu.Lock()
		t.loginRunning, t.loginCmd = false, nil
		t.procMu.Unlock()

		if t.isCertPresent() {
			t.appendLog("[login] Cloudflare cert.pem received successfully!")
			if detected := t.detectZoneFromCert(); detected != "" {
				_ = t.mutate(func(st *CloudflareTunnelState) error {
					st.BaseDomain, st.Mode = detected, "managed"
					return nil
				})
			}
			if err := t.ensureTunnelAndRun(); err != nil {
				t.procMu.Lock()
				t.loginErr = err.Error()
				t.procMu.Unlock()
				t.appendLog("[error] " + err.Error())
			}
		} else if waitErr != nil {
			t.procMu.Lock()
			t.loginErr = fmt.Sprintf("login exited before authorization completed: %v", waitErr)
			t.procMu.Unlock()
		}
	}()

	select {
	case u := <-urlFound:
		return u, nil
	case <-time.After(6 * time.Second):
		t.procMu.Lock()
		defer t.procMu.Unlock()
		return t.loginURL, nil
	}
}

// ensureTunnelAndRun creates (or reuses) the named tunnel, writes config.yml and starts `cloudflared tunnel run`.
func (t *CloudflareTunnel) ensureTunnelAndRun() error {
	binPath, err := t.ensureBinary()
	if err != nil {
		return err
	}
	st := t.snapshot()
	tunnelID, tunnelName := st.TunnelID, st.TunnelName
	if tunnelName == "" {
		tunnelName = defaultCFTunnelName
	}
	if tunnelID != "" {
		if _, err := os.Stat(filepath.Join(t.homeDir, tunnelID+".json")); err != nil {
			tunnelID = ""
		}
	}

	if tunnelID == "" {
		createName := tunnelName
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		out, err := t.runCloudflared(ctx, binPath, "tunnel", "create", createName)
		if err != nil && strings.Contains(strings.ToLower(out), "already exists") {
			createName = fmt.Sprintf("%s-%d", tunnelName, time.Now().Unix()%10000)
			out, err = t.runCloudflared(ctx, binPath, "tunnel", "create", createName)
		}
		if err != nil {
			return fmt.Errorf("create tunnel failed: %v (%s)", err, strings.TrimSpace(out))
		}
		if match := uuidRe.FindString(out); match != "" {
			tunnelID = match
		} else if entries, _ := os.ReadDir(t.homeDir); entries != nil {
			for _, e := range entries {
				if strings.HasSuffix(e.Name(), ".json") {
					tunnelID = strings.TrimSuffix(e.Name(), ".json")
					break
				}
			}
		}
		if tunnelID == "" {
			return fmt.Errorf("could not determine created tunnel UUID")
		}
		_ = t.mutate(func(st *CloudflareTunnelState) error {
			st.TunnelID, st.TunnelName, st.Mode = tunnelID, createName, "managed"
			return nil
		})
	}

	if err := t.writeConfig(); err != nil {
		return err
	}
	return t.restartTunnel()
}

func (t *CloudflareTunnel) runCloudflared(ctx context.Context, binPath string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, binPath, args...)
	cmd.Env = t.commandEnv()
	out, err := cmd.CombinedOutput()
	t.appendLog("[" + strings.Join(args[:min(2, len(args))], "-") + "] " + string(out))
	return string(out), err
}

// BuildCloudflaredConfig renders config.yml. Every route is re-validated (state may come from older versions
// or be edited in the database): rows with an invalid hostname or upstream are skipped, since the values are
// written into YAML that cloudflared parses.
func BuildCloudflaredConfig(tunnelID, credFile string, routes []*CloudflareTunnelRoute, fallbackAddr string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "tunnel: %s\n", tunnelID)
	fmt.Fprintf(&sb, "credentials-file: %s\n", credFile)
	sb.WriteString("ingress:\n")
	for _, rt := range routes {
		host, port, err := net.SplitHostPort(rt.Upstream)
		portNum, perr := strconv.Atoi(port)
		if !IsValidHostname(rt.Domain) || err != nil || net.ParseIP(host) == nil || perr != nil || portNum <= 0 || portNum > 65535 {
			log.Printf("[WARN] cloudflared config: skipping invalid route %q -> %q", rt.Domain, rt.Upstream)
			continue
		}
		fmt.Fprintf(&sb, "  - hostname: %s\n", rt.Domain)
		fmt.Fprintf(&sb, "    service: http://%s\n", net.JoinHostPort(host, strconv.Itoa(portNum)))
		sb.WriteString("    originRequest:\n")
		sb.WriteString("      noTLSVerify: true\n")
	}
	// Catch-all forwards to the internal dynamic reverse proxy.
	fmt.Fprintf(&sb, "  - service: http://%s\n", fallbackAddr)
	return sb.String()
}

func (t *CloudflareTunnel) writeConfig() error {
	st := t.snapshot()
	if st.TunnelID == "" || !uuidRe.MatchString(st.TunnelID) {
		return nil
	}
	credFile := filepath.Join(t.homeDir, st.TunnelID+".json")
	return os.WriteFile(t.configPath, []byte(BuildCloudflaredConfig(st.TunnelID, credFile, st.Routes, CloudflareProxyAddr)), 0600)
}

// startProcess starts cmd as the tunnel process (replacing any previous one), streaming its output to the
// tunnel log through onLine.
func (t *CloudflareTunnel) startProcess(cmd *exec.Cmd, onLine func(string)) error {
	stdout, _ := cmd.StdoutPipe()
	stderr, _ := cmd.StderrPipe()

	t.procMu.Lock()
	if t.tunnelCmd != nil && t.tunnelCmd.Process != nil {
		_ = t.tunnelCmd.Process.Kill()
		t.tunnelCmd = nil
	}
	t.procMu.Unlock()

	if err := cmd.Start(); err != nil {
		return err
	}
	t.procMu.Lock()
	t.tunnelCmd = cmd
	t.procMu.Unlock()

	scan := func(rc io.ReadCloser) {
		if rc == nil {
			return
		}
		s := bufio.NewScanner(rc)
		for s.Scan() {
			onLine(s.Text())
		}
	}
	go scan(stdout)
	go scan(stderr)
	go func() {
		_ = cmd.Wait()
		t.procMu.Lock()
		if t.tunnelCmd == cmd {
			t.tunnelCmd = nil
		}
		t.procMu.Unlock()
	}()
	return nil
}

func (t *CloudflareTunnel) restartTunnel() error {
	binPath, err := t.ensureBinary()
	if err != nil {
		return err
	}
	tunnelID := t.snapshot().TunnelID
	if tunnelID == "" {
		return fmt.Errorf("missing tunnel ID")
	}
	cmd := exec.Command(binPath, "tunnel", "--config", t.configPath, "run", tunnelID)
	cmd.Env = t.commandEnv()
	if err := t.startProcess(cmd, t.appendLog); err != nil {
		return fmt.Errorf("start cloudflared tunnel run: %w", err)
	}
	return nil
}

// StartQuickTunnel starts a zero-account *.trycloudflare.com tunnel to the internal proxy and returns its URL
// (if printed within a few seconds).
func (t *CloudflareTunnel) StartQuickTunnel() (string, error) {
	binPath, err := t.ensureBinary()
	if err != nil {
		return "", fmt.Errorf("could not prepare cloudflared: %w", err)
	}
	_ = t.mutate(func(st *CloudflareTunnelState) error {
		st.Mode, st.QuickTunnelURL = "quick", ""
		return nil
	})

	found := make(chan string, 1)
	var once sync.Once
	cmd := exec.Command(binPath, "tunnel", "--url", "http://"+CloudflareProxyAddr)
	cmd.Env = t.commandEnv()
	err = t.startProcess(cmd, func(line string) {
		t.appendLog("[quick] " + line)
		if match := tryCloudflareURLRe.FindString(line); match != "" {
			once.Do(func() {
				_ = t.mutate(func(st *CloudflareTunnelState) error { st.QuickTunnelURL = match; return nil })
				found <- match
			})
		}
	})
	if err != nil {
		return "", fmt.Errorf("failed to start quick tunnel: %w", err)
	}

	select {
	case u := <-found:
		return u, nil
	case <-time.After(8 * time.Second):
		return t.snapshot().QuickTunnelURL, nil
	}
}

// Disconnect stops login and tunnel processes and removes the Cloudflare account certificate.
func (t *CloudflareTunnel) Disconnect() error {
	t.procMu.Lock()
	if t.loginCmd != nil && t.loginCmd.Process != nil {
		_ = t.loginCmd.Process.Kill()
		t.loginCmd = nil
	}
	if t.tunnelCmd != nil && t.tunnelCmd.Process != nil {
		_ = t.tunnelCmd.Process.Kill()
		t.tunnelCmd = nil
	}
	t.loginRunning, t.loginURL = false, ""
	t.procMu.Unlock()

	_ = os.Remove(t.certPath())
	return t.mutate(func(st *CloudflareTunnelState) error { st.QuickTunnelURL = ""; return nil })
}

// detectZoneFromCert decodes the ARGO TUNNEL TOKEN in cert.pem and asks Cloudflare's API for the zone name.
func (t *CloudflareTunnel) detectZoneFromCert() string {
	raw, err := os.ReadFile(t.certPath())
	if err != nil {
		return ""
	}
	client := &http.Client{Timeout: 8 * time.Second}
	rest := raw
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			return ""
		}
		var token struct {
			ZoneID   string `json:"zoneID"`
			APIToken string `json:"apiToken"`
		}
		if err := json.Unmarshal(block.Bytes, &token); err != nil {
			if decoded, err2 := base64.StdEncoding.DecodeString(string(block.Bytes)); err2 == nil {
				_ = json.Unmarshal(decoded, &token)
			}
		}
		if token.ZoneID == "" || token.APIToken == "" {
			continue
		}
		if name := fetchZoneName(client, token.ZoneID, token.APIToken); name != "" {
			log.Printf("[CLOUDFLARE-GATEWAY] Auto-detected Cloudflare zone domain: %s", name)
			return name
		}
	}
}

func fetchZoneName(client *http.Client, zoneID, apiToken string) string {
	req, err := http.NewRequest(http.MethodGet, "https://api.cloudflare.com/client/v4/zones/"+url.PathEscape(zoneID), nil)
	if err != nil {
		return ""
	}
	req.Header.Set("Authorization", "Bearer "+apiToken)
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var zone struct {
		Result struct {
			Name string `json:"name"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&zone); err != nil {
		return ""
	}
	name := strings.ToLower(strings.TrimSpace(zone.Result.Name))
	if !IsValidHostname(name) {
		return ""
	}
	return name
}
