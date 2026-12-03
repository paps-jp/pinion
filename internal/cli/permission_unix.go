// SPDX-License-Identifier: MIT OR Apache-2.0

//go:build unix

package cli

import (
	"os"
	"path/filepath"
	"syscall"
)

// fileOwner returns the user ID that owns path, or of its nearest existing
// parent directory.
func fileOwner(path string) (int, bool) {
	for p := path; ; p = filepath.Dir(p) {
		if fi, err := os.Lstat(p); err == nil {
			if st, ok := fi.Sys().(*syscall.Stat_t); ok {
				return int(st.Uid), true
			}
			return 0, false
		}
		if parent := filepath.Dir(p); parent == p {
			return 0, false
		}
	}
}
