// SPDX-License-Identifier: MIT OR Apache-2.0

package oidc

import "time"

// SetClock replaces the clock of a provider (tests).
func SetClock(p *Provider, now func() time.Time) { p.now = now }
