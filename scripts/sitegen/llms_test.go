// SPDX-License-Identifier: MIT OR Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlainMarkdown(t *testing.T) {
	link := func(u string) string {
		if strings.HasPrefix(u, "/assets/") {
			return "/base" + u
		}
		return "/base/ja" + u
	}
	cases := []struct{ name, src, want string }{
		{"site link", "See [Install](/install/).", "See [Install](https://e.org/base/ja/install/)."},
		{"anchor", "[x](/iam/#users)", "[x](https://e.org/base/ja/iam/#users)"},
		{"image", "![logo](/assets/a.svg)", "![logo](https://e.org/base/assets/a.svg)"},
		{"external", "[x](https://e.com/a) [y](#here) [z](//cdn/x)", "[x](https://e.com/a) [y](#here) [z](//cdn/x)"},
		{"heading id", "### 使い方 {#usage}\ntext", "### 使い方\ntext"},
		{"code untouched", "`a {#b}`", "`a {#b}`"},
	}
	for _, c := range cases {
		if got := plainMarkdown(c.src, "https://e.org", link); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestBuildWritesAgentFiles(t *testing.T) {
	out := t.TempDir()
	t.Chdir("../..") // the generator reads internal/version from the repository root
	s := &site{src: "site", docs: "docs", out: out, base: "/pinion/", origin: "https://paps-jp.github.io", repo: "https://github.com/paps-jp/pinion"}
	if err := s.build(); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"llms.txt", "llms-full.txt", "ja/llms.txt", "ja/llms-full.txt", "migration/index.md", "ja/migration/index.md"} {
		raw, err := readOut(out, f)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if !strings.Contains(raw, "Pinion") {
			t.Errorf("%s does not mention Pinion", f)
		}
	}
	idx, _ := readOut(out, "llms.txt")
	if !strings.Contains(idx, "https://paps-jp.github.io/pinion/migration/index.md") {
		t.Errorf("llms.txt does not link the migration page:\n%s", idx)
	}
	md, _ := readOut(out, "migration/index.md")
	if strings.Contains(md, "](/") {
		t.Error("migration/index.md keeps a site-relative link")
	}
	home, _ := readOut(out, "index.html")
	if !strings.Contains(home, `<script type="application/ld+json">{"@context":"https://schema.org"`) {
		t.Errorf("home page has no JSON-LD")
	}
}

func readOut(out, name string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(name)))
	return string(raw), err
}
