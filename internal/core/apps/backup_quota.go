// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 Arturo (AutoHost)

package apps

import (
	"errors"
	"io/fs"
	"path/filepath"
	"strings"
)

// ParentStorageBytes is the size of the backup copies kept on this server's disk for the given nodes
// (backupsDir/nodes/<nodeID>/...). It measures the files, so archives pruned by retention stop counting.
func ParentStorageBytes(backupsDir string, nodeIDs []string) (int64, error) {
	var total int64
	for _, id := range nodeIDs {
		if id == "" || id != filepath.Base(id) || strings.HasPrefix(id, ".") {
			continue
		}
		root := filepath.Join(backupsDir, "nodes", id)
		err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				return err
			}
			if d.Type().IsRegular() {
				if info, err := d.Info(); err == nil {
					total += info.Size()
				}
			}
			return nil
		})
		if err != nil {
			return 0, err
		}
	}
	return total, nil
}
