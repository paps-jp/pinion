// SPDX-License-Identifier: MIT OR Apache-2.0

//go:build linux

package disk

import (
	"os"
	"syscall"
)

// syncFSSupported reports whether syncFS is available.
const syncFSSupported = true

// syncFS writes every dirty file, rename and directory of the file system
// that holds dir to disk (syncfs(2)).
func syncFS(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	for {
		_, _, errno := syscall.Syscall(sysSyncfs, f.Fd(), 0, 0)
		if errno == syscall.EINTR {
			continue
		}
		if errno != 0 {
			return &os.SyscallError{Syscall: "syncfs", Err: errno}
		}
		return nil
	}
}
