// SPDX-License-Identifier: MIT OR Apache-2.0

package main

import (
	"slices"
	"testing"
)

func TestChangedURLs(t *testing.T) {
	s := &site{src: "site", base: "/pinion/", origin: "https://e.org", order: []string{"index", "install", "reference/cli"}}
	s.pages = map[string]map[string]*page{}
	for _, lang := range langs {
		s.pages[lang] = map[string]*page{
			"index":         {Source: "site/content/" + lang + "/index.html"},
			"install":       {Source: "site/content/" + lang + "/install.md", UsesVersion: true},
			"reference/cli": {Source: "docs/reference/cli.md"},
		}
	}
	all := []string{
		"https://e.org/pinion/", "https://e.org/pinion/install/", "https://e.org/pinion/reference/cli/",
		"https://e.org/pinion/ja/", "https://e.org/pinion/ja/install/", "https://e.org/pinion/ja/reference/cli/",
	}
	cases := []struct {
		name  string
		files []string
		want  []string
	}{
		{"page", []string{"site/content/ja/install.md"}, []string{"https://e.org/pinion/ja/install/"}},
		{"reference in both languages", []string{"docs/reference/cli.md"}, []string{"https://e.org/pinion/reference/cli/", "https://e.org/pinion/ja/reference/cli/"}},
		{"version", []string{"internal/version/version.go"}, []string{"https://e.org/pinion/install/", "https://e.org/pinion/ja/install/"}},
		{"layout", []string{"site/layout.html"}, all},
		{"navigation", []string{"site/nav.json"}, all},
		{"generator", []string{"scripts/sitegen/md.go"}, all},
		{"no page", []string{"site/assets/style.css", "site/static/google1.html", "internal/s3/api.go", "docs/llms.txt"}, nil},
	}
	for _, c := range cases {
		if got := s.changedURLs(c.files); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
