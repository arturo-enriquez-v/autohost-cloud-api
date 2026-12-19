// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

// Package experimental says which experimental features this server offers. They are off unless the
// EXPERIMENTAL_FEATURES variable names them ("clusters,..." or "all"); while off, their routes answer 404,
// the panel hides them and MCP does not offer them.
package experimental

import (
	"os"
	"strings"
)

// Clusters covers Docker Swarm clusters and database clusters (replication and access points).
const Clusters = "clusters"

// Feature is an experimental feature and the API paths it owns.
type Feature struct {
	Key      string
	Prefixes []string
}

// Features lists every experimental feature.
var Features = []Feature{
	{Key: Clusters, Prefixes: []string{"/v1/clusters", "/v1/db-replication"}},
}

// Enabled reports whether the server offers the feature. The variable is read on every call, so a
// change takes effect on restart without caching surprises in tests.
func Enabled(key string) bool {
	for _, k := range strings.Split(os.Getenv("EXPERIMENTAL_FEATURES"), ",") {
		k = strings.ToLower(strings.TrimSpace(k))
		if k == "all" || k == key {
			return true
		}
	}
	return false
}

// Status maps every experimental feature to whether it is enabled.
func Status() map[string]bool {
	out := make(map[string]bool, len(Features))
	for _, f := range Features {
		out[f.Key] = Enabled(f.Key)
	}
	return out
}

// DisabledFor returns the feature owning path when it is off, or "" when the path is not experimental or
// its feature is on.
func DisabledFor(path string) string {
	for _, f := range Features {
		for _, p := range f.Prefixes {
			if (path == p || strings.HasPrefix(path, p+"/")) && !Enabled(f.Key) {
				return f.Key
			}
		}
	}
	return ""
}
