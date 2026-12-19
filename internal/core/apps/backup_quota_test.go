// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package apps

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParentStorageBytes(t *testing.T) {
	dir := t.TempDir()
	write := func(rel string, size int) {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("nodes/a/db/1.tar.gz", 100)
	write("nodes/a/web/2.tar.gz", 50)
	write("nodes/b/db/1.tar.gz", 7)
	write("nodes/other/db/1.tar.gz", 1000)

	got, err := ParentStorageBytes(dir, []string{"a", "b", "missing", "../nodes/other", ".."})
	if err != nil || got != 157 {
		t.Fatalf("ParentStorageBytes = %d, %v; want 157", got, err)
	}
}
