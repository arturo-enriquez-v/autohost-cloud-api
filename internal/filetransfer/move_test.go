// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package filetransfer

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// Moving to another filesystem (a disk mounted inside the shared folder) copies and removes the source.
func TestMoveFileAcrossDevices(t *testing.T) {
	other, err := os.MkdirTemp("/dev/shm", "autohost-move-")
	if err != nil {
		t.Skip("no /dev/shm to move across devices")
	}
	defer os.RemoveAll(other)
	tmp := t.TempDir()
	var a, b syscall.Stat_t
	if syscall.Stat(tmp, &a) != nil || syscall.Stat(other, &b) != nil || a.Dev == b.Dev {
		t.Skip("/dev/shm is on the same device as the temp dir")
	}

	src, dst := filepath.Join(tmp, "src"), filepath.Join(other, "dst")
	if err := os.MkdirAll(filepath.Join(src, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "sub", "a.txt"), []byte("hello"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("sub/a.txt", filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}

	if err := moveFile(src, dst); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dst, "sub", "a.txt")); err != nil || string(b) != "hello" {
		t.Fatalf("sub/a.txt = %q, %v", b, err)
	}
	if info, err := os.Stat(filepath.Join(dst, "sub", "a.txt")); err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("mode not kept: %v %v", info.Mode().Perm(), err)
	}
	if link, err := os.Readlink(filepath.Join(dst, "link")); err != nil || link != "sub/a.txt" {
		t.Fatalf("link = %q, %v", link, err)
	}
	if _, err := os.Lstat(src); !os.IsNotExist(err) {
		t.Fatalf("source still exists: %v", err)
	}
}
