// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import "testing"

func TestParseInlineMax(t *testing.T) {
	for v, want := range map[string]int64{"": 0, "0": -1, "off": -1, "OFF": -1, "4096": 4096, "16KiB": 16 << 10, "1MiB": 1 << 20} {
		if got, err := parseInlineMax(v); err != nil || got != want {
			t.Errorf("%q: %d %v, want %d", v, got, err, want)
		}
	}
	for _, v := range []string{"-1", "2MiB", "lots", "0.5"} {
		if _, err := parseInlineMax(v); err == nil {
			t.Errorf("%q accepted", v)
		}
	}
}
