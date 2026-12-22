// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

// Package servertunnel says whether the API runs its own Cloudflare Tunnel: one cloudflared on the API host,
// with the admin's Cloudflare account, publishing containers of any node through the host. It suits a
// self-hosted install where the admin owns every node; nodes can instead run their own tunnel with their
// user's account (/v1/nodes/{nodeId}/cloudflare-tunnel). It is off unless CLOUDFLARE_SERVER_TUNNEL_ENABLED
// is true; while off, /v1/cloudflare-tunnel answers 404, cloudflared and its proxy do not start, the panel
// hides it and MCP does not offer it.
package servertunnel

import (
	"os"
	"strconv"
	"strings"
)

// EnvKey turns the server's tunnel on.
const EnvKey = "CLOUDFLARE_SERVER_TUNNEL_ENABLED"

// PathPrefix is where its routes live.
const PathPrefix = "/v1/cloudflare-tunnel"

// Enabled reports whether the server's tunnel is on. The variable is read on every call, like
// EXPERIMENTAL_FEATURES.
func Enabled() bool {
	on, err := strconv.ParseBool(strings.TrimSpace(os.Getenv(EnvKey)))
	return err == nil && on
}

// Owns reports whether path is one of the server tunnel's routes.
func Owns(path string) bool {
	return path == PathPrefix || strings.HasPrefix(path, PathPrefix+"/")
}
