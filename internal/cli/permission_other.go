// SPDX-License-Identifier: MIT OR Apache-2.0

//go:build !unix

package cli

// fileOwner is not available without Unix user IDs.
func fileOwner(string) (int, bool) { return 0, false }
