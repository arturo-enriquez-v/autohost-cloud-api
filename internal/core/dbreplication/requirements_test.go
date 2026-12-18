// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package dbreplication

import "testing"

func TestDisplayVersion(t *testing.T) {
	for in, want := range map[string]string{
		"16.16 (Debian 16.16-1.pgdg13+1)":   "16.16 (Debian 16.16-1.pgdg13+1)",
		"15.4":                              "15.4",
		"17.2 (Ubuntu 17.2-1.pgdg24.04+1)":  "17.2 (Ubuntu 17.2-1.pgdg24.04+1)",
		"16.1 <script>alert(1)</script>":    "16.1",
		"":                                  "",
		"no version here; DROP TABLE users": "",
	} {
		if got := displayVersion(in); got != want {
			t.Errorf("displayVersion(%q) = %q, want %q", in, got, want)
		}
	}
}
