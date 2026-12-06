// SPDX-License-Identifier: MIT OR Apache-2.0

//go:build !unix && !windows

package index

// freeSpace is unknown on this system: merges do not wait for space.
func freeSpace(string) (int64, bool) { return 0, false }
