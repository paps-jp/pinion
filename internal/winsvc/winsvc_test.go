// SPDX-License-Identifier: MIT OR Apache-2.0

//go:build windows

package winsvc

import (
	"errors"
	"testing"
)

// Reading a service needs no administrator; a missing one is told apart.
func TestStatus(t *testing.T) {
	if _, err := Status("pinion-test-no-such-service"); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("missing service: %v", err)
	}
	info, err := Status("EventLog") // present on every Windows
	if err != nil {
		t.Fatal(err)
	}
	if info.State != "running" || info.PID == 0 || info.Command == "" || info.Manual {
		t.Errorf("EventLog: %+v", info)
	}
}

// Run outside the service manager says so at once.
func TestRunOutsideManager(t *testing.T) {
	err := Run("pinion-test", nil)
	if !errors.Is(err, ErrNotAService) {
		t.Fatalf("Run: %v", err)
	}
}
