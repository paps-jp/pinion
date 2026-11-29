// SPDX-License-Identifier: MIT OR Apache-2.0

package overlay

import (
	"os"
	"testing"
	"time"
)

// SetRemoveDelayForTest shortens the delay before MinIO files of converted
// keys are removed; the returned function restores it.
func SetRemoveDelayForTest(d time.Duration) func() {
	old := removeDelay
	removeDelay = d
	return func() { removeDelay = old }
}

// The conversion tests must not pause because the test machine's disk is
// nearly full.
func TestMain(m *testing.M) {
	MinFreeRatio = 0
	os.Exit(m.Run())
}
