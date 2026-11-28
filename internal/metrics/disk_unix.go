// SPDX-License-Identifier: MIT OR Apache-2.0

//go:build !windows

package metrics

import "syscall"

// DiskUsage returns the total and available bytes of the file system that
// holds path.
func DiskUsage(path string) (total, free uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	bs := uint64(st.Bsize) //nolint:unconvert // int64 on Linux, uint32 on macOS
	return st.Blocks * bs, st.Bavail * bs, nil
}
