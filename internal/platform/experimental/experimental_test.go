// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package experimental

import "testing"

func TestEnabled(t *testing.T) {
	cases := []struct {
		env  string
		want bool
	}{
		{"", false},
		{"clusters", true},
		{" Clusters , other", true},
		{"all", true},
		{"clusterss", false},
		{"other", false},
	}
	for _, c := range cases {
		t.Setenv("EXPERIMENTAL_FEATURES", c.env)
		if got := Enabled(Clusters); got != c.want {
			t.Errorf("EXPERIMENTAL_FEATURES=%q: Enabled = %v, want %v", c.env, got, c.want)
		}
	}
}

func TestDisabledFor(t *testing.T) {
	t.Setenv("EXPERIMENTAL_FEATURES", "")
	for path, want := range map[string]string{
		"/v1/clusters":                      Clusters,
		"/v1/clusters/abc/nodes":            Clusters,
		"/v1/db-replication/groups":         Clusters,
		"/v1/clusters-other":                "",
		"/v1/nodes":                         "",
		"/v1/nodes/{nodeId}/db-replication": "",
	} {
		if got := DisabledFor(path); got != want {
			t.Errorf("DisabledFor(%q) = %q, want %q", path, got, want)
		}
	}
	t.Setenv("EXPERIMENTAL_FEATURES", "clusters")
	if got := DisabledFor("/v1/db-replication/groups"); got != "" {
		t.Errorf("enabled feature still disabled: %q", got)
	}
}
