// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package network

import (
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"
)

func (t *CloudflareTunnel) startInternalProxy() {
	rp := &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			upstream := t.ResolveUpstream(req.Host)
			if upstream == "" {
				req.URL.Scheme = "http"
				req.URL.Host = "127.0.0.1:9" // triggers ErrorHandler cleanly
				return
			}
			if !strings.HasPrefix(upstream, "http://") && !strings.HasPrefix(upstream, "https://") {
				upstream = "http://" + upstream
			}
			u, err := url.Parse(upstream)
			if err != nil {
				return
			}
			req.URL.Scheme = u.Scheme
			req.URL.Host = u.Host
			if req.Header.Get("X-Forwarded-Host") == "" {
				req.Header.Set("X-Forwarded-Host", req.Host)
			}
			if req.Header.Get("X-Forwarded-Proto") == "" {
				req.Header.Set("X-Forwarded-Proto", "https")
			}
		},
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			MaxIdleConns:          100,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		},
		FlushInterval: -1, // flush immediately for SSE, WebSockets, and video streams
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprintf(w, `<!DOCTYPE html><html><head><title>AutoHost Gateway — 502 Bad Gateway</title>
<style>body{background:#090d16;color:#e2e8f0;font-family:system-ui,sans-serif;display:flex;align-items:center;justify-content:center;height:100vh;margin:0}
.card{background:#111827;border:1px solid #1e293b;border-radius:12px;padding:32px;max-width:480px;text-align:center}
h1{font-size:20px;margin:0 0 12px;color:#38bdf8}p{color:#94a3b8;font-size:14px;line-height:1.5}code{background:#1e293b;padding:2px 6px;border-radius:4px;color:#f8fafc}</style></head>
<body><div class="card"><h1>AutoHost Cloud Gateway</h1><p>No se pudo conectar con el contenedor destino para <code>%s</code>.</p></div></body></html>`,
				htmlEscape(r.Host))
		},
	}
	srv := &http.Server{Addr: CloudflareProxyAddr, Handler: rp}
	go func() {
		log.Printf("[CLOUDFLARE-GATEWAY] Dynamic multi-node reverse proxy listening on http://%s", CloudflareProxyAddr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Printf("[WARN] internal reverse proxy server exited: %v", err)
		}
	}()
}

func htmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;").Replace(s)
}

// ─── cloudflared processes ───────────────────────────────────────────────────
