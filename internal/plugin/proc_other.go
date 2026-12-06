// SPDX-License-Identifier: MIT OR Apache-2.0

//go:build !linux && !windows

package plugin

import "os/exec"

// startProcess starts a plugin process. Here (macOS and the BSDs) nothing in
// the standard library ends it with the server: a server that is killed
// leaves it running, while a server that stops closes it.
func startProcess(cmd *exec.Cmd) error { return cmd.Start() }
