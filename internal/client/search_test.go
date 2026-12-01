// SPDX-License-Identifier: MIT OR Apache-2.0

package client

import "testing"

func TestMayHaveTextTerm(t *testing.T) {
	for q, want := range map[string]bool{
		"text:invoice":            true,
		"TEXT:invoice":            true,
		"text :invoice":           true,
		"key^a AND text  :  x":    true,
		"text=x":                  true,
		`(text:"a b")`:            true,
		"key^logs/ size>1GB":      false,
		"text":                    false, // a key containing "text"
		"meta.context=x":          true,  // a false positive: only means POST
		"tag.project=x modified<": false,
	} {
		if got := MayHaveTextTerm(q); got != want {
			t.Errorf("MayHaveTextTerm(%q) = %v, want %v", q, got, want)
		}
	}
}
