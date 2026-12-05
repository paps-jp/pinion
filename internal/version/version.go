// SPDX-License-Identifier: MIT OR Apache-2.0

// Package version holds build information, set via -ldflags.
package version

// Set at build time: -ldflags "-X github.com/paps-jp/pinion/internal/version.Version=v1.0.0-rc.14"
var (
	Version = "v1.0.0-rc.14"
	Commit  = "unknown"
)
