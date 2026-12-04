// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import "testing"

func TestParseMetaLog(t *testing.T) {
	for v, off := range map[string]bool{"": false, "on": false, "1": false, "off": true, "OFF": true, "0": true, "false": true} {
		if got, err := parseMetaLog(v); err != nil || got != off {
			t.Errorf("%q: %v %v, want off=%v", v, got, err, off)
		}
	}
	if _, err := parseMetaLog("sometimes"); err == nil {
		t.Error("an unknown value was accepted")
	}
}

func TestParseBitrotHash(t *testing.T) {
	for v, sha := range map[string]bool{"": false, "crc32c": false, "CRC32C": false, "sha256": true, " SHA256 ": true} {
		if got, err := parseBitrotHash(v); err != nil || got != sha {
			t.Errorf("%q: %v %v, want sha256=%v", v, got, err, sha)
		}
	}
	if _, err := parseBitrotHash("md5"); err == nil {
		t.Error("an unknown hash was accepted")
	}
}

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
