// SPDX-License-Identifier: MIT OR Apache-2.0

package main

import (
	"os/exec"
	"path"
	"strings"
)

// changedFiles lists the repository files that differ between rev and HEAD.
func changedFiles(rev string) ([]string, error) {
	out, err := exec.Command("git", "diff", "-z", "--name-only", rev, "HEAD").Output()
	if err != nil {
		return nil, err
	}
	var files []string
	for _, f := range strings.Split(string(out), "\x00") {
		if f != "" {
			files = append(files, f)
		}
	}
	return files, nil
}

// pageURLs returns the absolute URL of every page that keep accepts, in
// sitemap order.
func (s *site) pageURLs(keep func(*page) bool) []string {
	var urls []string
	for _, lang := range langs {
		for _, slug := range s.order {
			if keep(s.pages[lang][slug]) {
				urls = append(urls, s.origin+s.url(lang, slug))
			}
		}
	}
	return urls
}

// changedURLs returns the URLs of the pages whose content the changed
// repository files may change, for search engines (IndexNow): a page's own
// source, the version for the pages that show it, and every page for the
// layout, the navigation or the generator. Assets, static files and other
// files change no page's content.
func (s *site) changedURLs(files []string) []string {
	all, version := false, false
	sources := map[string]bool{}
	for _, f := range files {
		switch {
		case f == path.Join(s.src, "layout.html"), f == path.Join(s.src, "nav.json"), strings.HasPrefix(f, "scripts/sitegen/"):
			all = true
		case strings.HasPrefix(f, "internal/version/"):
			version = true
		default:
			sources[f] = true
		}
	}
	return s.pageURLs(func(p *page) bool {
		return all || sources[p.Source] || version && p.UsesVersion
	})
}
