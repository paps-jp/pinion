// SPDX-License-Identifier: MIT OR Apache-2.0

package extract

import (
	"archive/zip"
	"bytes"
	"errors"
	"strings"
	"testing"
)

func zipOf(t testing.TB, parts map[string]string) []byte {
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for name, s := range parts {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		f.Write([]byte(s))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

const core = `<?xml version="1.0"?><cp:coreProperties xmlns:cp="x" xmlns:dc="y"><dc:title>四半期報告</dc:title><dc:subject>売上の概要</dc:subject></cp:coreProperties>`

func docxBytes(t testing.TB) []byte {
	return zipOf(t, map[string]string{
		"docProps/core.xml": core,
		"word/document.xml": `<w:document xmlns:w="w"><w:body>
<w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr><w:r><w:t>第一章</w:t></w:r></w:p>
<w:p><w:r><w:t>本文の</w:t></w:r><w:r><w:t xml:space="preserve">請求書</w:t></w:r><w:r><w:tab/><w:t>です</w:t></w:r></w:p>
<w:tbl><w:tr><w:tc><w:p><w:r><w:t>表の中</w:t></w:r></w:p></w:tc></w:tr></w:tbl>
</w:body></w:document>`,
		"word/header1.xml": `<w:hdr xmlns:w="w"><w:p><w:r><w:t>社外秘</w:t></w:r></w:p></w:hdr>`,
	})
}

func TestDocx(t *testing.T) {
	ts, err := Extract("application/vnd.openxmlformats-officedocument.wordprocessingml.document", "a.docx", docxBytes(t))
	if err != nil {
		t.Fatal(err)
	}
	f := fields(ts)
	if f[Title] != "四半期報告|" || f[Description] != "売上の概要|" || f[Heading] != "第一章|" {
		t.Fatalf("fields: %q", f)
	}
	for _, w := range []string{"本文の請求書 です", "表の中", "社外秘"} {
		if !strings.Contains(f[Body], w) {
			t.Fatalf("body %q lacks %q", f[Body], w)
		}
	}
}

func TestXlsx(t *testing.T) {
	b := zipOf(t, map[string]string{
		"xl/workbook.xml":          `<workbook><sheets><sheet name="売上表" sheetId="1"/></sheets></workbook>`,
		"xl/sharedStrings.xml":     `<sst><si><t>請求先</t></si><si><r><t>株式会社</t></r><r><t>例</t></r></si></sst>`,
		"xl/worksheets/sheet1.xml": `<worksheet><sheetData><row><c t="inlineStr"><is><t>手入力の文字</t></is></c><c><v>42</v></c></row></sheetData></worksheet>`,
	})
	ts, err := Extract("", "book.xlsx", b)
	if err != nil {
		t.Fatal(err)
	}
	f := fields(ts)
	if f[Heading] != "売上表|" || !strings.Contains(f[Body], "請求先") || !strings.Contains(f[Body], "株式会社例") || !strings.Contains(f[Body], "手入力の文字") || strings.Contains(f[Body], "42") {
		t.Fatalf("fields: %q", f)
	}
}

func TestPptx(t *testing.T) {
	slide := func(title, text string) string {
		return `<p:sld xmlns:p="p" xmlns:a="a"><p:cSld><p:spTree>
<p:sp><p:nvSpPr><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr><p:txBody><a:p><a:r><a:t>` + title + `</a:t></a:r></a:p></p:txBody></p:sp>
<p:sp><p:nvSpPr><p:nvPr/></p:nvSpPr><p:txBody><a:p><a:r><a:t>` + text + `</a:t></a:r></a:p></p:txBody></p:sp>
</p:spTree></p:cSld></p:sld>`
	}
	b := zipOf(t, map[string]string{
		"ppt/slides/slide1.xml":           slide("はじめに", "検索の話"),
		"ppt/slides/slide10.xml":          slide("まとめ", "おわり"),
		"ppt/slides/slide2.xml":           slide("中身", "請求書の例"),
		"ppt/notesSlides/notesSlide1.xml": `<p:notes xmlns:p="p" xmlns:a="a"><p:sp><p:txBody><a:p><a:r><a:t>話す内容</a:t></a:r></a:p></p:txBody></p:sp></p:notes>`,
	})
	ts, err := Extract("application/vnd.openxmlformats-officedocument.presentationml.presentation", "deck.pptx", b)
	if err != nil {
		t.Fatal(err)
	}
	f := fields(ts)
	if f[Heading] != "はじめに|中身|まとめ|" || !strings.Contains(f[Body], "請求書の例") || !strings.Contains(f[Body], "話す内容") {
		t.Fatalf("fields: %q", f)
	}
}

func TestOfficeSkips(t *testing.T) {
	// An encrypted Office file is an OLE compound file.
	_, err := Extract("", "secret.docx", []byte("\xD0\xCF\x11\xE0\xA1\xB1\x1A\xE1 rest"))
	var se *SkipError
	if !errors.As(err, &se) || se.Reason != reasonEncrypted {
		t.Fatalf("encrypted: %v", err)
	}
	if _, err := Extract("", "broken.docx", []byte("PK\x03\x04 not really")); !errors.As(err, &se) || se.Reason != reasonDamaged {
		t.Fatalf("damaged: %v", err)
	}
	// A zip bomb: a part that inflates beyond the limit.
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	f, _ := w.Create("word/document.xml")
	zero := make([]byte, 1<<20)
	for i := 0; i < maxZipPart>>20+1; i++ {
		f.Write(zero)
	}
	w.Close()
	if _, err := Extract("", "bomb.docx", b.Bytes()); !errors.As(err, &se) || se.Reason != errTooBig.Reason {
		t.Fatalf("bomb: %v", err)
	}
	if k, _ := KindOf("application/octet-stream", "x.PPTX"); k != Pptx || !k.Isolated() {
		t.Fatalf("kind by extension: %v", k)
	}
}

func FuzzOffice(f *testing.F) {
	f.Add(docxBytes(f), "a.docx")
	f.Add(zipOf(f, map[string]string{"xl/sharedStrings.xml": `<sst><si><t>x</t></si></sst>`}), "b.xlsx")
	f.Add(zipOf(f, map[string]string{"ppt/slides/slide1.xml": `<p:sld><p:sp><a:t>y</a:t></p:sp></p:sld>`}), "c.pptx")
	f.Fuzz(func(t *testing.T, body []byte, key string) {
		ts, err := Extract("", key, body)
		if err == nil && len(ts) == 0 {
			t.Fatal("no text and no error")
		}
	})
}
