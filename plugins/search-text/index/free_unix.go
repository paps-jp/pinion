// SPDX-License-Identifier: MIT OR Apache-2.0

//go:build unix

package index

import "syscall"

// freeSpace returns the bytes free for the user on dir's file system.
func freeSpace(dir string) (int64, bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, false
	}
	return int64(st.Bavail) * int64(st.Bsize), true
}
