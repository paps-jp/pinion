// SPDX-License-Identifier: MIT OR Apache-2.0

package server

// SetInContainer makes the server believe it runs in a container, or not,
// until the returned function is called.
func SetInContainer(v bool) (restore func()) {
	old := inContainer
	inContainer = func() bool { return v }
	return func() { inContainer = old }
}
