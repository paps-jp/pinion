// SPDX-License-Identifier: MIT OR Apache-2.0

package main

import (
	"strings"
	"testing"
)

func TestRender(t *testing.T) {
	link := func(u string) string {
		if strings.HasPrefix(u, "/") {
			return "/base/en" + u
		}
		return u
	}
	cases := []struct{ name, src, want string }{
		{"heading", "## Hello `world`", `<h2 id="hello-world"><a class="anchor" href="#hello-world" aria-hidden="true">#</a>Hello <code>world</code></h2>`},
		{"explicit id", "### 使い方 {#usage}", `<h3 id="usage">`},
		{"paragraph cjk", "日本語の\n文章です。", "<p>日本語の文章です。</p>"},
		{"paragraph ascii", "two\nlines", "<p>two lines</p>"},
		{"link", "[Install](/install/) and [x](https://e.com)", `<a href="/base/en/install/">Install</a> and <a href="https://e.com" rel="noopener">x</a>`},
		{"code keeps markup", "`**not bold** <b>`", "<code>**not bold** &lt;b&gt;</code>"},
		{"bold", "a **b** c", "a <strong>b</strong> c"},
		{"fence", "```sh\necho <x> # note\n```", `<pre class="language-sh" data-lang="sh"><code>echo &lt;x&gt; <span class="c"># note</span></code></pre>`},
		{"fence quote hash", "```sh\necho '# no' # yes\n```", `echo &#39;# no&#39; <span class="c"># yes</span>`},
		{"list", "- a\n- b\n  - c\n- d", "<ul>\n<li>a</li>\n<li>b<ul>\n<li>c</li>\n</ul></li>\n<li>d</li>\n</ul>"},
		{"list code", "1. run\n\n   ```sh\n   x\n   ```\n2. done", "<li>run</p>"},
		{"ordered 2-space code", "1. compose\n\n  ```yaml\n  a:\n    b: 1\n  ```", "<code>a:\n  b: 1</code>"},
		{"table", "| A | B |\n|---|--:|\n| `a\\|b` | 2 |", `<td><code>a|b</code></td><td class="num">2</td>`},
		{"callout", "> [!WARNING]\n> Careful **now**.", `<div class="callout warning"><p>Careful <strong>now</strong>.</p>`},
		{"quote", "> plain", "<blockquote><p>plain</p>"},
		{"escape", "a < b & c", "<p>a &lt; b &amp; c</p>"},
	}
	for _, c := range cases {
		got := newRenderer(link).render(c.src)
		if c.name == "list code" {
			// A list item with a block keeps its paragraph and the code.
			if !strings.Contains(got, "<li><p>run</p>") || !strings.Contains(got, "<pre class=\"language-sh\"") {
				t.Errorf("%s: %q", c.name, got)
			}
			continue
		}
		if !strings.Contains(got, c.want) {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

func TestRenderHeadings(t *testing.T) {
	r := newRenderer(func(s string) string { return s })
	r.render("## A\n### B\n## A\n#### C")
	if len(r.headings) != 3 || r.headings[2].ID != "a-2" || r.headings[1].Level != 3 {
		t.Fatalf("headings %+v", r.headings)
	}
}

func TestFrontMatter(t *testing.T) {
	fm, body := frontMatter("---\ntitle: T: x\ndescription: D\n---\nbody\n")
	if fm["title"] != "T: x" || fm["description"] != "D" || body != "body\n" {
		t.Fatalf("%v %q", fm, body)
	}
}
