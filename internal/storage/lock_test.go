// SPDX-License-Identifier: MIT OR Apache-2.0

package storage

import (
	"testing"
	"time"
)

func TestCheckRetentionChange(t *testing.T) {
	now := time.Now()
	gov := &Retention{Mode: LockGovernance, Until: now.Add(time.Hour)}
	comp := &Retention{Mode: LockCompliance, Until: now.Add(time.Hour)}
	later := func(r *Retention, mode string) *Retention {
		return &Retention{Mode: mode, Until: r.Until.Add(time.Hour)}
	}
	for name, c := range map[string]struct {
		cur, next *Retention
		bypass    bool
		ok        bool
	}{
		"extend governance":                 {gov, later(gov, LockGovernance), false, true},
		"extend compliance":                 {comp, later(comp, LockCompliance), false, true},
		"shorten governance":                {gov, &Retention{Mode: LockGovernance, Until: now.Add(time.Minute)}, false, false},
		"shorten governance with bypass":    {gov, &Retention{Mode: LockGovernance, Until: now.Add(time.Minute)}, true, true},
		"governance to compliance":          {gov, later(gov, LockCompliance), false, false},
		"governance to compliance + bypass": {gov, later(gov, LockCompliance), true, true},
		"compliance to governance":          {comp, later(comp, LockGovernance), true, false},
		"remove compliance":                 {comp, nil, true, false},
		"expired retention":                 {&Retention{Mode: LockCompliance, Until: now.Add(-time.Second)}, nil, false, true},
	} {
		err := CheckRetentionChange(c.cur, c.next, c.bypass, now)
		if (err == nil) != c.ok {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}
