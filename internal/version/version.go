// SPDX-License-Identifier: MIT OR Apache-2.0

// Package version holds build information, set via -ldflags.
package version

// Set at build time: -ldflags "-X github.com/paps-jp/pinion/internal/version.Version=v0.2.0-alpha"
var (
	Version = "v0.2.0-alpha"
	Commit  = "unknown"
)
