// SPDX-License-Identifier: MIT OR Apache-2.0

//go:build !linux

package disk

import "errors"

// syncFSSupported reports whether syncFS is available: elsewhere each file
// is synced on its own.
const syncFSSupported = false

func syncFS(string) error { return errors.New("syncfs is only available on Linux") }
