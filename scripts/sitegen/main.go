// SPDX-License-Identifier: MIT OR Apache-2.0

// Command sitegen builds the documentation site (GitHub Pages) from
// site/: Markdown pages in English (site root) and Japanese (/ja/), the
// generated references in docs/reference, a search index per language, a
// sitemap, a 404 page and redirects from the old English URLs (/en/...).
// For AI agents it also writes a Markdown copy of each page (index.md next
// to index.html) and llms.txt / llms-full.txt per language. Files in
// site/static (for example a search engine's site verification file) are
// copied to the site root as they are. With -changed-since REV it prints
// the URLs of the pages that changed since REV, which the Pages workflow
// sends to search engines (IndexNow).
//
//	go run ./scripts/sitegen -out _site
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var langs = []string{"en", "ja"}

// defaultLang is served at the site root; the others under /<lang>/.
const defaultLang = "en"

func prefix(lang string) string {
	if lang == defaultLang {
		return ""
	}
	return lang + "/"
}

type navFile struct {
	Sections []struct {
		Title map[string]string `json:"title"`
		Pages []string          `json:"pages"`
	} `json:"sections"`
}

type navLink struct {
	Title  string
	URL    string
	Active bool
}

type navSection struct {
	Title string
	Links []navLink
}

type page struct {
	Lang, Slug, Title, Description, Section string
	Source                                  string // repository path, for "edit this page"
	Body                                    string
	Markdown                                string // body for index.md; "" for pages written in HTML
	Modified                                string // last commit date of the source (sitemap lastmod)
	Headings                                []heading
	Home                                    bool
	UsesVersion                             bool // the source shows {{version}}
}

type site struct {
	src, docs, out, base, repo, origin string
	version                            string // replaces {{version}} in the pages
	draft                              bool   // missing pages become placeholders
	nav                                navFile
	pages                              map[string]map[string]*page // lang → slug → page
	order                              []string                    // slugs in navigation order
	tmpl                               *template.Template
}

func main() {
	s := &site{}
	flag.StringVar(&s.src, "src", "site", "site sources")
	flag.StringVar(&s.docs, "docs", "docs", "repository docs (references)")
	flag.StringVar(&s.out, "out", "_site", "output directory")
	flag.StringVar(&s.base, "base", "/pinion/", "URL path of the site")
	flag.StringVar(&s.origin, "origin", "https://paps-jp.github.io", "site origin (sitemap)")
	flag.StringVar(&s.repo, "repo", "https://github.com/paps-jp/pinion", "repository URL")
	flag.BoolVar(&s.draft, "draft", false, "build with placeholders for missing pages")
	serve := flag.String("serve", "", "after building, serve the site on this address (preview)")
	since := flag.String("changed-since", "", "after building, print the URLs of the pages changed since this commit (IndexNow)")
	flag.Parse()
	if err := s.build(); err != nil {
		log.Fatal(err)
	}
	if *since != "" {
		urls := s.pageURLs(func(*page) bool { return true })
		if strings.Trim(*since, "0") == "" { // a new branch: GitHub sends no previous commit
			log.Printf("changed-since %s: no previous commit, listing every page", *since)
		} else if files, err := changedFiles(*since); err != nil {
			log.Printf("changed-since %s: %v; listing every page", *since, err)
		} else {
			urls = s.changedURLs(files)
		}
		for _, u := range urls {
			fmt.Println(u)
		}
	}
	if *serve != "" {
		mux := http.NewServeMux()
		mux.Handle(s.base, http.StripPrefix(strings.TrimSuffix(s.base, "/"), http.FileServer(http.Dir(s.out))))
		mux.Handle("/", http.RedirectHandler(s.base, http.StatusFound))
		log.Printf("serving %s on http://%s%s", s.out, *serve, s.base)
		log.Fatal(http.ListenAndServe(*serve, mux))
	}
}

func (s *site) build() error {
	raw, err := os.ReadFile(filepath.Join(s.src, "nav.json"))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &s.nav); err != nil {
		return fmt.Errorf("nav.json: %w", err)
	}
	vsrc, err := os.ReadFile(filepath.Join("internal", "version", "version.go"))
	if err != nil {
		return err
	}
	m := regexp.MustCompile(`Version = "([^"]+)"`).FindSubmatch(vsrc)
	if m == nil {
		return errors.New("internal/version/version.go: no Version")
	}
	s.version = string(m[1])
	s.order = []string{"index"}
	for _, sec := range s.nav.Sections {
		s.order = append(s.order, sec.Pages...)
	}
	tsrc, err := os.ReadFile(filepath.Join(s.src, "layout.html"))
	if err != nil {
		return err
	}
	s.tmpl, err = template.New("layout").Parse(string(tsrc))
	if err != nil {
		return err
	}
	s.pages = map[string]map[string]*page{}
	for _, lang := range langs {
		s.pages[lang] = map[string]*page{}
		for _, slug := range s.order {
			p, err := s.load(lang, slug)
			if err != nil {
				return err
			}
			s.pages[lang][slug] = p
		}
	}
	if err := os.RemoveAll(s.out); err != nil {
		return err
	}
	if err := copyDir(filepath.Join(s.src, "assets"), filepath.Join(s.out, "assets")); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(s.src, "static")); err == nil {
		if err := copyDir(filepath.Join(s.src, "static"), s.out); err != nil {
			return err
		}
	}
	for _, lang := range langs {
		var index []map[string]any
		for k, slug := range s.order {
			p := s.pages[lang][slug]
			if err := s.write(p, k); err != nil {
				return fmt.Errorf("%s/%s: %w", lang, slug, err)
			}
			hs := [][2]string{}
			for _, h := range p.Headings {
				hs = append(hs, [2]string{h.ID, h.Text})
			}
			text := strings.Join(strings.Fields(stripTags(p.Body)), " ")
			if r := []rune(text); len(r) > 4000 {
				text = string(r[:4000])
			}
			index = append(index, map[string]any{"u": s.url(lang, slug), "t": p.Title, "s": p.Section, "h": hs, "x": text})
		}
		raw, _ := json.Marshal(index)
		if err := writeFile(filepath.Join(s.out, prefix(lang), "search.json"), raw); err != nil {
			return err
		}
		if err := s.writeLLMs(lang); err != nil {
			return err
		}
	}
	if err := s.writeNotFound(); err != nil {
		return err
	}
	if err := s.writeOldEnglish(); err != nil {
		return err
	}
	var sm strings.Builder
	sm.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n" + `<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">` + "\n")
	for _, lang := range langs {
		for _, slug := range s.order {
			lastmod := ""
			if d := s.pages[lang][slug].Modified; d != "" {
				lastmod = "<lastmod>" + d + "</lastmod>"
			}
			fmt.Fprintf(&sm, "<url><loc>%s%s</loc>%s</url>\n", s.origin, s.url(lang, slug), lastmod)
		}
	}
	sm.WriteString("</urlset>\n")
	if err := writeFile(filepath.Join(s.out, "sitemap.xml"), []byte(sm.String())); err != nil {
		return err
	}
	robots := fmt.Sprintf("User-agent: *\nAllow: /\nSitemap: %s%ssitemap.xml\n", s.origin, s.base)
	if err := writeFile(filepath.Join(s.out, "robots.txt"), []byte(robots)); err != nil {
		return err
	}
	return writeFile(filepath.Join(s.out, ".nojekyll"), nil)
}

func (s *site) url(lang, slug string) string {
	if slug == "index" {
		return s.base + prefix(lang)
	}
	return s.base + prefix(lang) + slug + "/"
}

var reLocal = regexp.MustCompile(`(href|src)="/([^/"][^"]*)?"`)

// linker rewrites site-absolute links ("/install/", "/assets/x.png") to
// the site base and the page's language.
func (s *site) linker(lang string) func(string) string {
	return func(u string) string {
		if !strings.HasPrefix(u, "/") || strings.HasPrefix(u, "//") {
			return u
		}
		if strings.HasPrefix(u, "/assets/") {
			return s.base + u[1:]
		}
		return s.base + prefix(lang) + u[1:]
	}
}

// frontMatter splits "---\nkey: value\n---\n" from the body.
func frontMatter(raw string) (map[string]string, string) {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	fm := map[string]string{}
	if !strings.HasPrefix(raw, "---\n") {
		return fm, raw
	}
	end := strings.Index(raw[4:], "\n---\n")
	if end < 0 {
		return fm, raw
	}
	for _, l := range strings.Split(raw[4:4+end], "\n") {
		if k, v, ok := strings.Cut(l, ":"); ok {
			fm[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return fm, raw[4+end+5:]
}

func (s *site) load(lang, slug string) (*page, error) {
	p := &page{Lang: lang, Slug: slug, Home: slug == "index"}
	for _, sec := range s.nav.Sections {
		for _, sl := range sec.Pages {
			if sl == slug {
				p.Section = sec.Title[lang]
			}
		}
	}
	var raw []byte
	var err error
	isHTML := false
	for _, cand := range []struct {
		path string
		html bool
	}{
		{filepath.Join(s.src, "content", lang, slug+".md"), false},
		{filepath.Join(s.src, "content", lang, slug+".html"), true},
		{filepath.Join(s.docs, slug+".md"), false}, // generated references (English)
	} {
		raw, err = os.ReadFile(cand.path)
		if err == nil {
			p.Source = filepath.ToSlash(cand.path)
			isHTML = cand.html
			break
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	if err != nil {
		if !s.draft {
			return nil, fmt.Errorf("page %s/%s: no source", lang, slug)
		}
		raw, p.Source = []byte("# "+slug+"\n\n(draft)\n"), "site/nav.json"
	} else {
		p.Modified = lastChange(p.Source)
	}
	p.UsesVersion = bytes.Contains(raw, []byte("{{version}}"))
	fm, body := frontMatter(strings.ReplaceAll(string(raw), "{{version}}", s.version))
	p.Title, p.Description = fm["title"], fm["description"]
	// A leading "# Title" becomes the page title.
	if t := strings.TrimLeft(body, "\n"); strings.HasPrefix(t, "# ") {
		line, rest, _ := strings.Cut(t, "\n")
		if p.Title == "" {
			p.Title = strings.TrimSpace(strings.TrimPrefix(line, "# "))
		}
		body = rest
	}
	if strings.HasPrefix(p.Source, filepath.ToSlash(s.docs)+"/") && lang == "ja" {
		body = "> [!NOTE]\n> このページはソースコードから自動で生成した英語のリファレンスです。\n\n" + body
	}
	link := s.linker(lang)
	if isHTML {
		p.Body = reLocal.ReplaceAllStringFunc(body, func(m string) string {
			sub := reLocal.FindStringSubmatch(m)
			return fmt.Sprintf(`%s="%s"`, sub[1], link("/"+sub[2]))
		})
	} else {
		r := newRenderer(link)
		p.Body = r.render(body)
		p.Headings = r.headings
		p.Markdown = plainMarkdown(body, s.origin, link)
	}
	if p.Title == "" {
		return nil, fmt.Errorf("page %s/%s: no title", lang, slug)
	}
	return p, nil
}

var ui = map[string]map[string]string{
	"ja": {"docs": "ドキュメント", "search": "ドキュメントを検索", "onPage": "このページ", "edit": "このページを GitHub で編集",
		"prev": "前へ", "next": "次へ", "menu": "メニュー", "lang": "English", "langCode": "en", "home": "ホーム",
		"operatedBy": "運営：特定非営利活動法人ぱっぷす", "license": "ライセンス：MIT OR Apache-2.0",
		"trademark": "MinIO は MinIO, Inc. の商標です。Pinion は MinIO, Inc. とは関係のない独立したプロジェクトです。",
		"noResults": "見つかりませんでした", "skip": "本文へ移動", "copy": "コピー", "copied": "コピーしました", "releases": "リリース"},
	"en": {"docs": "Docs", "search": "Search the docs", "onPage": "On this page", "edit": "Edit this page on GitHub",
		"prev": "Previous", "next": "Next", "menu": "Menu", "lang": "日本語", "langCode": "ja", "home": "Home",
		"operatedBy": "Operated by PAPS (NPO)", "license": "License: MIT OR Apache-2.0",
		"trademark": "MinIO is a trademark of MinIO, Inc. Pinion is an independent project, not affiliated with MinIO, Inc.",
		"noResults": "No results", "skip": "Skip to content", "copy": "Copy", "copied": "Copied", "releases": "Releases"},
}

func (s *site) write(p *page, k int) error {
	lang := p.Lang
	var nav []navSection
	for _, sec := range s.nav.Sections {
		ns := navSection{Title: sec.Title[lang]}
		for _, slug := range sec.Pages {
			ns.Links = append(ns.Links, navLink{Title: s.pages[lang][slug].Title, URL: s.url(lang, slug), Active: slug == p.Slug})
		}
		nav = append(nav, ns)
	}
	var prev, next *navLink
	if k > 0 {
		q := s.pages[lang][s.order[k-1]]
		prev = &navLink{Title: q.Title, URL: s.url(lang, q.Slug)}
	}
	if k+1 < len(s.order) {
		q := s.pages[lang][s.order[k+1]]
		next = &navLink{Title: q.Title, URL: s.url(lang, q.Slug)}
	}
	other := "en"
	if lang == "en" {
		other = "ja"
	}
	data := map[string]any{
		"Page": p, "Body": template.HTML(p.Body), "Nav": nav, "Prev": prev, "Next": next,
		"UI": ui[lang], "Base": s.base, "Repo": s.repo, "Origin": s.origin,
		"URL": s.url(lang, p.Slug), "OtherURL": s.url(other, p.Slug), "OtherLang": other,
		"JaURL": s.url("ja", p.Slug), "EnURL": s.url("en", p.Slug),
		"Home": s.base + prefix(lang), "SearchIndex": s.base + prefix(lang) + "search.json",
		"Edit": s.repo + "/edit/main/" + p.Source, "Year": "2026",
		"MarkdownURL": s.mdURL(p), "LLMs": s.base + prefix(lang) + "llms.txt",
	}
	if p.Home {
		data["LD"] = s.jsonLD(p)
	}
	var buf bytes.Buffer
	if err := s.tmpl.Execute(&buf, data); err != nil {
		return err
	}
	path := filepath.Join(s.out, prefix(lang), "index.html")
	if p.Slug != "index" {
		path = filepath.Join(s.out, prefix(lang), filepath.FromSlash(p.Slug), "index.html")
	}
	return writeFile(path, buf.Bytes())
}

func (s *site) writeNotFound() error {
	p := &page{Lang: "en", Slug: "404", Title: "Page not found / ページが見つかりません", Source: "site/nav.json",
		Body: `<p>The page you are looking for does not exist. Go back to the <a href="` + s.base + `">home page</a> or use the search above.</p>` +
			`<p lang="ja">お探しのページは見つかりませんでした。<a href="` + s.base + `ja/">ホーム</a>へ戻るか、上の検索をお使いください。</p>`}
	var nav []navSection
	for _, sec := range s.nav.Sections {
		ns := navSection{Title: sec.Title["en"]}
		for _, slug := range sec.Pages {
			ns.Links = append(ns.Links, navLink{Title: s.pages["en"][slug].Title, URL: s.url("en", slug)})
		}
		nav = append(nav, ns)
	}
	data := map[string]any{"Page": p, "Body": template.HTML(p.Body), "Nav": nav, "UI": ui["en"], "Base": s.base, "Repo": s.repo,
		"Origin": s.origin, "URL": s.base + "404.html", "OtherURL": s.base + "ja/", "OtherLang": "ja", "JaURL": s.base + "ja/", "EnURL": s.base,
		"Home": s.base, "SearchIndex": s.base + "search.json", "Edit": s.repo, "Year": "2026"}
	var buf bytes.Buffer
	if err := s.tmpl.Execute(&buf, data); err != nil {
		return err
	}
	return writeFile(filepath.Join(s.out, "404.html"), buf.Bytes())
}

// oldEnglish is where the English pages were before they moved to the
// site root; it is kept as redirects so that old links keep working.
const oldEnglish = "en/"

// writeOldEnglish writes a redirect page at each old English URL.
func (s *site) writeOldEnglish() error {
	for _, slug := range s.order {
		to := s.origin + s.url("en", slug)
		path := filepath.Join(s.out, oldEnglish, "index.html")
		if slug != "index" {
			path = filepath.Join(s.out, oldEnglish, filepath.FromSlash(slug), "index.html")
		}
		h := template.HTMLEscapeString(to)
		page := `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Moved</title>` +
			`<link rel="canonical" href="` + h + `"><meta name="robots" content="noindex">` +
			`<meta http-equiv="refresh" content="0; url=` + h + `">` +
			`<script>location.replace(` + strconvQuote(to) + ` + location.hash)</script></head>` +
			`<body><p>This page has moved to <a href="` + h + `">` + h + `</a>.</p></body></html>` + "\n"
		if err := writeFile(path, []byte(page)); err != nil {
			return err
		}
	}
	return nil
}

// strconvQuote quotes s as a JavaScript string literal.
func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func writeFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func copyDir(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return writeFile(filepath.Join(dst, rel), raw)
	})
}
