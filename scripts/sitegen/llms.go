// SPDX-License-Identifier: MIT OR Apache-2.0

package main

// Files for search engines and AI agents: a Markdown copy of every page
// (<page>/index.md), llms.txt and llms-full.txt per language
// (https://llmstxt.org), the JSON-LD description of the home page and the
// last change date of each page for the sitemap.

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	reMDLink    = regexp.MustCompile(`(\]\()(/[^)\s]*)`)
	reHeadingID = regexp.MustCompile(`(?m)^(#{1,6} .*?)\s*\{#[^}]+\}\s*$`)
)

// plainMarkdown makes a page body readable outside the site: site-absolute
// links become full URLs and "{#id}" heading suffixes are dropped.
func plainMarkdown(body, origin string, link func(string) string) string {
	body = reHeadingID.ReplaceAllString(body, "$1")
	return reMDLink.ReplaceAllStringFunc(body, func(m string) string {
		sub := reMDLink.FindStringSubmatch(m)
		if strings.HasPrefix(sub[2], "//") {
			return m
		}
		return sub[1] + origin + link(sub[2])
	})
}

// mdURL is the URL of a page's Markdown copy, or "" for pages written in
// HTML.
func (s *site) mdURL(p *page) string {
	if p.Markdown == "" {
		return ""
	}
	return s.url(p.Lang, p.Slug) + "index.md"
}

// pageMarkdown is the Markdown copy of a page, with its title, summary and
// canonical URL on top.
func (s *site) pageMarkdown(p *page) string {
	var b strings.Builder
	b.WriteString("# " + p.Title + "\n\n")
	if p.Description != "" {
		b.WriteString("> " + p.Description + "\n\n")
	}
	b.WriteString("Source: " + s.origin + s.url(p.Lang, p.Slug) + "\n\n")
	b.WriteString(strings.TrimSpace(p.Markdown) + "\n")
	return b.String()
}

// agentFacts returns the "key facts" part of docs/llms.txt: everything
// between the summary line and the first "## " section. It keeps the
// site's llms.txt in step with the one in the repository.
func (s *site) agentFacts() string {
	raw, err := os.ReadFile(filepath.Join(s.docs, "llms.txt"))
	if err != nil {
		return ""
	}
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	text, _, _ = strings.Cut(text, "\n## ")
	var keep []string
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(l, "# ") || strings.HasPrefix(l, "> ") {
			continue
		}
		keep = append(keep, l)
	}
	return strings.TrimSpace(strings.Join(keep, "\n"))
}

// llmsHeader is the top of llms.txt and llms-full.txt.
func (s *site) llmsHeader(lang string) string {
	home := s.pages[lang]["index"]
	var b strings.Builder
	b.WriteString("# Pinion\n\n> " + home.Description + "\n\n")
	if f := s.agentFacts(); f != "" {
		b.WriteString(f + "\n\n")
	}
	return b.String()
}

// writeLLMs writes the Markdown copies of the pages and llms.txt and
// llms-full.txt for one language.
func (s *site) writeLLMs(lang string) error {
	other := "ja"
	if lang == "ja" {
		other = "en"
	}
	idx := s.llmsHeader(lang)
	full := s.llmsHeader(lang)
	var b strings.Builder
	b.WriteString(idx)
	for _, sec := range s.nav.Sections {
		b.WriteString("## " + sec.Title[lang] + "\n\n")
		for _, slug := range sec.Pages {
			p := s.pages[lang][slug]
			u := s.origin + s.url(lang, slug)
			if m := s.mdURL(p); m != "" {
				u = s.origin + m
			}
			b.WriteString("- [" + p.Title + "](" + u + ")")
			if p.Description != "" {
				b.WriteString(": " + p.Description)
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	b.WriteString("## Optional\n\n")
	b.WriteString("- [Full text of every page](" + s.origin + s.base + prefix(lang) + "llms-full.txt)\n")
	b.WriteString("- [" + ui[lang]["lang"] + "](" + s.origin + s.base + prefix(other) + "llms.txt)\n")
	b.WriteString("- [Source code and releases](" + s.repo + ")\n")
	if err := writeFile(filepath.Join(s.out, prefix(lang), "llms.txt"), []byte(b.String())); err != nil {
		return err
	}
	for _, slug := range s.order {
		p := s.pages[lang][slug]
		if p.Markdown == "" {
			continue
		}
		md := s.pageMarkdown(p)
		if err := writeFile(filepath.Join(s.out, filepath.FromSlash(strings.TrimPrefix(s.mdURL(p), s.base))), []byte(md)); err != nil {
			return err
		}
		full += "---\n\n" + md + "\n"
	}
	return writeFile(filepath.Join(s.out, prefix(lang), "llms-full.txt"), []byte(full))
}

// jsonLD describes Pinion for search engines (schema.org), on the home
// pages.
func (s *site) jsonLD(p *page) map[string]any {
	return map[string]any{
		"@context":               "https://schema.org",
		"@type":                  "SoftwareApplication",
		"name":                   "Pinion",
		"description":            p.Description,
		"url":                    s.origin + s.url(p.Lang, p.Slug),
		"inLanguage":             p.Lang,
		"applicationCategory":    "DeveloperApplication",
		"applicationSubCategory": "S3-compatible object storage",
		"operatingSystem":        "Linux, macOS, Windows",
		"softwareVersion":        s.version,
		"license":                []string{"https://opensource.org/licenses/MIT", "https://www.apache.org/licenses/LICENSE-2.0"},
		"downloadUrl":            s.repo + "/releases",
		"sameAs":                 []string{s.repo},
		"isAccessibleForFree":    true,
		"offers":                 map[string]any{"@type": "Offer", "price": "0", "priceCurrency": "USD"},
		"publisher":              map[string]any{"@type": "Organization", "name": "PAPS", "url": "https://www.paps.jp"},
	}
}

// lastChange is the date (YYYY-MM-DD) of the last commit that touched
// path, or "" when git cannot tell (no repository, shallow clone of an
// untouched file).
func lastChange(path string) string {
	out, err := exec.Command("git", "log", "-1", "--format=%cs", "--", path).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
