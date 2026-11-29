// SPDX-License-Identifier: MIT OR Apache-2.0

package overlay

import "time"

// SetRemoveDelayForTest shortens the delay before MinIO files of converted
// keys are removed; the returned function restores it.
func SetRemoveDelayForTest(d time.Duration) func() {
	old := removeDelay
	removeDelay = d
	return func() { removeDelay = old }
}
