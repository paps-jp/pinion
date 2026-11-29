// SPDX-License-Identifier: MIT OR Apache-2.0

package main

import (
	"fmt"
	"html"
	"regexp"
	"strings"
	"unicode"
)

// A small Markdown renderer for the documentation site: headings (with
// ids), paragraphs, nested lists, fenced code, tables, block quotes with
// GitHub-style callouts ("> [!NOTE]"), rules, raw HTML blocks, and inline
// code, links, images and bold text.

// heading is an h2 or h3 of a page (for the table of contents).
type heading struct {
	Level int
	ID    string
	Text  string
}

type renderer struct {
	link     func(string) string // rewrites link targets
	headings []heading
	ids      map[string]int
}

func newRenderer(link func(string) string) *renderer {
	return &renderer{link: link, ids: map[string]int{}}
}

var (
	reHeading = regexp.MustCompile(`^(#{1,4})\s+(.*?)(?:\s+\{#([\w-]+)\})?\s*$`)
	reList    = regexp.MustCompile(`^(\s*)([-*]|\d+\.)\s+(.*)$`)
	reTableHR = regexp.MustCompile(`^\s*\|?\s*:?-+:?\s*(\|\s*:?-+:?\s*)*\|?\s*$`)
	reFence   = regexp.MustCompile("^(\\s*)(```+)\\s*([\\w+-]*)")
	reCallout = regexp.MustCompile(`^\[!(NOTE|TIP|WARNING|IMPORTANT|CAUTION)\]\s*$`)
)

func indentOf(s string) int {
	n := 0
	for _, c := range s {
		switch c {
		case ' ':
			n++
		case '\t':
			n += 4
		default:
			return n
		}
	}
	return n
}

func blank(s string) bool { return strings.TrimSpace(s) == "" }

// dedent removes up to n leading spaces from every line.
func dedent(lines []string, n int) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		k := 0
		for k < len(l) && k < n && l[k] == ' ' {
			k++
		}
		out[i] = l[k:]
	}
	return out
}

func (r *renderer) render(src string) string {
	return r.blocks(strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n"))
}

func (r *renderer) blocks(lines []string) string {
	var b strings.Builder
	for i := 0; i < len(lines); {
		l := lines[i]
		switch {
		case blank(l):
			i++
		case reFence.MatchString(l):
			m := reFence.FindStringSubmatch(l)
			ind, fence, lang := len(m[1]), m[2], m[3]
			var code []string
			i++
			for i < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[i]), fence) {
				code = append(code, lines[i])
				i++
			}
			i++ // closing fence
			code = dedent(code, ind)
			cls := ""
			if lang != "" {
				cls = fmt.Sprintf(` class="language-%s" data-lang="%s"`, lang, lang)
			}
			fmt.Fprintf(&b, "<pre%s><code>%s</code></pre>\n", cls, codeHTML(lang, code))
		case reHeading.MatchString(l) && strings.HasPrefix(strings.TrimSpace(l), "#"):
			m := reHeading.FindStringSubmatch(strings.TrimSpace(l))
			level := len(m[1])
			text := m[2]
			id := m[3]
			if id == "" {
				id = slugify(plain(text))
			}
			id = r.uniqueID(id)
			inner := r.inline(text)
			if level == 2 || level == 3 {
				r.headings = append(r.headings, heading{Level: level, ID: id, Text: plain(text)})
			}
			if level == 1 {
				fmt.Fprintf(&b, "<h1>%s</h1>\n", inner)
			} else {
				fmt.Fprintf(&b, `<h%d id="%s"><a class="anchor" href="#%s" aria-hidden="true">#</a>%s</h%d>`+"\n", level, id, id, inner, level)
			}
			i++
		case strings.TrimSpace(l) == "---" || strings.TrimSpace(l) == "***":
			b.WriteString("<hr>\n")
			i++
		case strings.HasPrefix(strings.TrimSpace(l), ">"):
			var q []string
			for i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), ">") {
				s := strings.TrimPrefix(strings.TrimSpace(lines[i]), ">")
				q = append(q, strings.TrimPrefix(s, " "))
				i++
			}
			if len(q) > 0 && reCallout.MatchString(q[0]) {
				kind := strings.ToLower(reCallout.FindStringSubmatch(q[0])[1])
				fmt.Fprintf(&b, "<div class=\"callout %s\">%s</div>\n", kind, r.blocks(q[1:]))
			} else {
				fmt.Fprintf(&b, "<blockquote>%s</blockquote>\n", r.blocks(q))
			}
		case strings.HasPrefix(strings.TrimSpace(l), "|") && i+1 < len(lines) && reTableHR.MatchString(lines[i+1]):
			head := splitRow(l)
			aligns := splitRow(lines[i+1])
			i += 2
			b.WriteString("<div class=\"table\"><table>\n<thead><tr>")
			for k, c := range head {
				fmt.Fprintf(&b, "<th%s>%s</th>", align(aligns, k), r.inline(c))
			}
			b.WriteString("</tr></thead>\n<tbody>\n")
			for i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), "|") {
				b.WriteString("<tr>")
				for k, c := range splitRow(lines[i]) {
					fmt.Fprintf(&b, "<td%s>%s</td>", align(aligns, k), r.inline(c))
				}
				b.WriteString("</tr>\n")
				i++
			}
			b.WriteString("</tbody></table></div>\n")
		case reList.MatchString(l):
			i = r.list(&b, lines, i)
		case strings.HasPrefix(strings.TrimSpace(l), "<") && !strings.HasPrefix(strings.TrimSpace(l), "<http"):
			for i < len(lines) && !blank(lines[i]) {
				b.WriteString(lines[i])
				b.WriteString("\n")
				i++
			}
		default:
			var p []string
			for i < len(lines) && !blank(lines[i]) && !startsBlock(lines, i) {
				p = append(p, strings.TrimSpace(lines[i]))
				i++
			}
			fmt.Fprintf(&b, "<p>%s</p>\n", r.inline(joinLines(p)))
		}
	}
	return b.String()
}

// hashComments are the code languages whose "# ..." comments are dimmed.
var hashComments = map[string]bool{"sh": true, "bash": true, "shell": true, "console": true, "yaml": true, "yml": true,
	"powershell": true, "ps1": true, "dockerfile": true, "toml": true, "python": true, "py": true, "ini": true}

// codeHTML escapes a code block and dims shell-style comments.
func codeHTML(lang string, lines []string) string {
	if !hashComments[strings.ToLower(lang)] {
		return html.EscapeString(strings.Join(lines, "\n"))
	}
	out := make([]string, len(lines))
	for k, l := range lines {
		if c := commentStart(l); c >= 0 {
			out[k] = html.EscapeString(l[:c]) + `<span class="c">` + html.EscapeString(l[c:]) + `</span>`
		} else {
			out[k] = html.EscapeString(l)
		}
	}
	return strings.Join(out, "\n")
}

// commentStart finds a "#" that starts a comment: at the start of the line
// or after a blank, outside quotes.
func commentStart(l string) int {
	var quote byte
	for i := 0; i < len(l); i++ {
		c := l[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '#' && (i == 0 || l[i-1] == ' ' || l[i-1] == '\t'):
			return i
		}
	}
	return -1
}

// startsBlock reports whether line i starts a block other than a paragraph.
func startsBlock(lines []string, i int) bool {
	l := strings.TrimSpace(lines[i])
	return strings.HasPrefix(l, "#") && reHeading.MatchString(l) ||
		reFence.MatchString(lines[i]) || reList.MatchString(lines[i]) || strings.HasPrefix(l, ">") ||
		strings.HasPrefix(l, "|") && i+1 < len(lines) && reTableHR.MatchString(lines[i+1])
}

// joinLines joins the lines of a paragraph: without a space between two
// CJK characters, with one otherwise.
func joinLines(p []string) string {
	var b strings.Builder
	for k, s := range p {
		if k > 0 {
			prev := []rune(p[k-1])
			cur := []rune(s)
			if len(prev) > 0 && len(cur) > 0 && wide(prev[len(prev)-1]) && wide(cur[0]) {
				// no space
			} else {
				b.WriteByte(' ')
			}
		}
		b.WriteString(s)
	}
	return b.String()
}

func wide(c rune) bool {
	return unicode.In(c, unicode.Han, unicode.Hiragana, unicode.Katakana) || c >= 0x3000 && c <= 0x303f || c >= 0xff00 && c <= 0xffef
}

func (r *renderer) list(b *strings.Builder, lines []string, i int) int {
	m := reList.FindStringSubmatch(lines[i])
	base := len(m[1])
	ordered := m[2] != "-" && m[2] != "*"
	tag := "ul"
	if ordered {
		tag = "ol"
	}
	fmt.Fprintf(b, "<%s>\n", tag)
	for i < len(lines) {
		m := reList.FindStringSubmatch(lines[i])
		if m == nil || len(m[1]) != base {
			break
		}
		contentIndent := len(m[1]) + len(m[2]) + 1
		item := []string{m[3]}
		i++
		for i < len(lines) {
			l := lines[i]
			if blank(l) {
				// A blank line continues the item when the next line is indented.
				if i+1 < len(lines) && !blank(lines[i+1]) && indentOf(lines[i+1]) > base {
					item = append(item, "")
					i++
					continue
				}
				break
			}
			if indentOf(l) > base {
				item = append(item, l)
				i++
				continue
			}
			if reList.MatchString(l) || startsBlock(lines, i) {
				break
			}
			item = append(item, l) // lazy continuation
			i++
		}
		// The item's blocks are indented like its text ("1. " = 3 spaces) or,
		// commonly, by just 2: use the smaller indent of the following lines.
		d := contentIndent
		for _, l := range item[1:] {
			if !blank(l) {
				if n := indentOf(l); n > base && n < d {
					d = n
				}
			}
		}
		inner := r.blocks(append([]string{item[0]}, dedent(item[1:], d)...))
		// A tight item (no blank line inside) shows its text without <p>.
		loose := false
		for _, l := range item[1:] {
			loose = loose || blank(l)
		}
		if !loose && strings.HasPrefix(inner, "<p>") {
			if end := strings.Index(inner, "</p>\n"); end >= 0 {
				inner = inner[3:end] + inner[end+5:]
			}
		}
		fmt.Fprintf(b, "<li>%s</li>\n", strings.TrimSuffix(inner, "\n"))
		for i < len(lines) && blank(lines[i]) {
			if i+1 < len(lines) && reList.MatchString(lines[i+1]) && len(reList.FindStringSubmatch(lines[i+1])[1]) == base {
				i++
				continue
			}
			break
		}
	}
	fmt.Fprintf(b, "</%s>\n", tag)
	return i
}

func splitRow(l string) []string {
	l = strings.TrimSpace(l)
	l = strings.TrimPrefix(l, "|")
	l = strings.TrimSuffix(l, "|")
	var cells []string
	var cur strings.Builder
	inCode := false
	for k := 0; k < len(l); k++ {
		c := l[k]
		switch {
		case c == '\\' && k+1 < len(l) && l[k+1] == '|':
			cur.WriteByte('|')
			k++
		case c == '`':
			inCode = !inCode
			cur.WriteByte(c)
		case c == '|' && !inCode:
			cells = append(cells, strings.TrimSpace(cur.String()))
			cur.Reset()
		default:
			cur.WriteByte(c)
		}
	}
	return append(cells, strings.TrimSpace(cur.String()))
}

func align(aligns []string, k int) string {
	if k >= len(aligns) {
		return ""
	}
	a := strings.TrimSpace(aligns[k])
	switch {
	case strings.HasPrefix(a, ":") && strings.HasSuffix(a, ":"):
		return ` class="c"`
	case strings.HasSuffix(a, ":"):
		return ` class="num"`
	}
	return ""
}

var (
	reCode  = regexp.MustCompile("`+")
	reImage = regexp.MustCompile(`!\[([^\]]*)\]\(([^)\s]+)\)`)
	reLink  = regexp.MustCompile(`\[([^\]]+)\]\(([^)\s]+)\)`)
	reBold  = regexp.MustCompile(`\*\*(.+?)\*\*`)
	reTag   = regexp.MustCompile(`<[^>]+>`)
)

// inline renders inline Markdown. Code spans are taken out first so that
// nothing inside them is interpreted.
func (r *renderer) inline(s string) string {
	var spans []string
	var b strings.Builder
	for {
		loc := reCode.FindStringIndex(s)
		if loc == nil {
			b.WriteString(s)
			break
		}
		ticks := s[loc[0]:loc[1]]
		end := strings.Index(s[loc[1]:], ticks)
		if end < 0 {
			b.WriteString(s)
			break
		}
		b.WriteString(s[:loc[0]])
		code := strings.TrimSpace(s[loc[1] : loc[1]+end])
		fmt.Fprintf(&b, "\x00%d\x00", len(spans))
		spans = append(spans, "<code>"+html.EscapeString(code)+"</code>")
		s = s[loc[1]+end+len(ticks):]
	}
	out := html.EscapeString(b.String())
	out = reImage.ReplaceAllStringFunc(out, func(m string) string {
		p := reImage.FindStringSubmatch(m)
		return fmt.Sprintf(`<img src="%s" alt="%s" loading="lazy">`, r.link(html.UnescapeString(p[2])), p[1])
	})
	out = reLink.ReplaceAllStringFunc(out, func(m string) string {
		p := reLink.FindStringSubmatch(m)
		href := r.link(html.UnescapeString(p[2]))
		ext := ""
		if strings.HasPrefix(href, "http") {
			ext = ` rel="noopener"`
		}
		return fmt.Sprintf(`<a href="%s"%s>%s</a>`, html.EscapeString(href), ext, p[1])
	})
	out = reBold.ReplaceAllString(out, "<strong>$1</strong>")
	for k, sp := range spans {
		out = strings.ReplaceAll(out, fmt.Sprintf("\x00%d\x00", k), sp)
	}
	return out
}

// plain strips the Markdown of a heading for ids and the table of contents.
func plain(s string) string {
	s = strings.ReplaceAll(s, "`", "")
	s = reLink.ReplaceAllString(s, "$1")
	s = reBold.ReplaceAllString(s, "$1")
	return strings.TrimSpace(s)
}

func stripTags(s string) string { return html.UnescapeString(reTag.ReplaceAllString(s, " ")) }

func slugify(s string) string {
	var b strings.Builder
	dash := false
	for _, c := range strings.ToLower(s) {
		if unicode.IsLetter(c) || unicode.IsDigit(c) {
			b.WriteRune(c)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func (r *renderer) uniqueID(id string) string {
	if id == "" {
		id = "section"
	}
	n := r.ids[id]
	r.ids[id] = n + 1
	if n == 0 {
		return id
	}
	return fmt.Sprintf("%s-%d", id, n+1)
}
