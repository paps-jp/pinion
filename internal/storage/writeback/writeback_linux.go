// SPDX-License-Identifier: MIT OR Apache-2.0

//go:build linux

package writeback

import (
	"os"
	"syscall"
)

// syncFileRangeWrite is SYNC_FILE_RANGE_WRITE: start the write-back of the
// dirty pages in the range without waiting for it.
const syncFileRangeWrite = 2

func start(f *os.File, off, n int64) {
	rc, err := f.SyscallConn()
	if err != nil {
		return
	}
	_ = rc.Control(func(fd uintptr) {
		_ = syscall.SyncFileRange(int(fd), off, n, syncFileRangeWrite)
	})
}
