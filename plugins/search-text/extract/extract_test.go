// SPDX-License-Identifier: MIT OR Apache-2.0

package extract

import (
	"errors"
	"strings"
	"testing"
)

func fields(ts []Text) map[Field]string {
	out := map[Field]string{}
	for _, t := range ts {
		out[t.Field] += strings.TrimSpace(t.S) + "|"
	}
	return out
}

func TestHTML(t *testing.T) {
	doc := `<!DOCTYPE html><html><head><title>請求書 &amp; 見積</title>
<meta name="description" content="月末の&quot;請求&quot;">
<style>.x{color:red}</style><script>var secret = "hidden";</script></head>
<body><h1>見出し</h1><p>本文<b>です</b></p><!-- comment --><img src=a.png alt='写真'><p>next</p></body></html>`
	ts, err := Extract("text/html; charset=utf-8", "a.html", []byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	f := fields(ts)
	if f[Title] != "請求書 & 見積|" || f[Heading] != "見出し|" || f[Description] != `月末の"請求"|` || f[Alt] != "写真|" {
		t.Fatalf("fields: %q", f)
	}
	if !strings.Contains(f[Body], "本文です") || !strings.Contains(f[Body], "next") || strings.Contains(f[Body], "hidden") || strings.Contains(f[Body], "color") || strings.Contains(f[Body], "comment") {
		t.Fatalf("body: %q", f[Body])
	}
}

func TestMarkdown(t *testing.T) {
	doc := "---\ntitle: \"表題\"\ndescription: 説明\n---\n# 見出し 1 #\n本文 ![図の説明](x.png) です\n#tag は本文\n"
	ts, err := Extract("", "notes.md", []byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	f := fields(ts)
	if f[Title] != "表題|" || f[Description] != "説明|" || f[Heading] != "見出し 1|" || f[Alt] != "図の説明|" {
		t.Fatalf("fields: %q", f)
	}
	if !strings.Contains(f[Body], "本文") || !strings.Contains(f[Body], "#tag") {
		t.Fatalf("body: %q", f[Body])
	}
}

func TestJSON(t *testing.T) {
	doc := `{"title": "表題", "items": [{"name": "名前"}, "本文の文字"], "n": 3}
{"description": "二つ目"}`
	ts, err := Extract("application/x-ndjson", "a.jsonl", []byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	f := fields(ts)
	if !strings.Contains(f[Title], "表題") || !strings.Contains(f[Title], "名前") || f[Description] != "二つ目|" || !strings.Contains(f[Body], "本文の文字") {
		t.Fatalf("fields: %q", f)
	}
	// Not JSON after all: indexed as text.
	ts, err = Extract("application/json", "x.json", []byte("{broken 請求"))
	if err != nil || !strings.Contains(fields(ts)[Body], "請求") {
		t.Fatalf("broken JSON: %v %v", ts, err)
	}
}

func TestSkip(t *testing.T) {
	for _, c := range []struct {
		ct, key, body, reason string
	}{
		{"image/png", "a.png", "\x89PNG", ReasonUnsupported},
		{"", "a.bin", "abc", ReasonUnsupported},
		{"text/plain", "a.txt", "ab\x00cd", ReasonBinary},
		{"text/plain; charset=shift_jis", "a.txt", "abc", ReasonCharset},
		{"text/html", "a.html", "<p> </p>", ReasonEmpty},
	} {
		_, err := Extract(c.ct, c.key, []byte(c.body))
		var se *SkipError
		if !errors.As(err, &se) || se.Reason != c.reason {
			t.Errorf("%s %s: %v, want %s", c.ct, c.key, err, c.reason)
		}
	}
	if k, _ := KindOf("text/plain", "README.md"); k != Markdown {
		t.Errorf("text/plain .md: %v", k)
	}
}

func FuzzExtract(f *testing.F) {
	f.Add("text/html", "<title>a<b</title><img alt='x>y'><script>")
	f.Add("text/markdown", "---\ntitle: x\n# h\n![a](b")
	f.Add("application/json", `{"title":["a",{"name":1}]}`)
	f.Add("text/plain", "\xff\xfe請求")
	f.Fuzz(func(t *testing.T, ct, body string) {
		ts, err := Extract(ct, "k", []byte(body))
		if err == nil && len(ts) == 0 {
			t.Fatal("no text and no error")
		}
	})
}
