// SPDX-License-Identifier: MIT OR Apache-2.0

//go:build !windows

package cli

import "errors"

func runServiceOS(*App, string, serviceOpts, []string) error {
	return errors.New("pinion service registers a Windows service; on Linux, run the server under systemd (see \"Run as a systemd service on Linux\" in the install guide)")
}
