// SPDX-License-Identifier: MIT OR Apache-2.0

package extract

import (
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// pdf builds a PDF from numbered objects (no cross-reference table: the
// reader finds objects by scanning, as it does for damaged files).
func pdf(trailer string, objs ...string) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n%\xe2\xe3\xcf\xd3\n")
	for i, o := range objs {
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	b.WriteString("trailer\n" + trailer + "\n%%EOF\n")
	return b.Bytes()
}

func stream(dict, data string) string {
	return fmt.Sprintf("<< %s /Length %d >>\nstream\n%s\nendstream", dict, len(data), data)
}

func deflated(dict, data string) string {
	var b bytes.Buffer
	w := zlib.NewWriter(&b)
	w.Write([]byte(data))
	w.Close()
	return fmt.Sprintf("<< %s /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream", dict, b.Len(), b.String())
}

func hexUTF16(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r > 0xFFFF {
			r1, r2 := 0xD800+((r-0x10000)>>10), 0xDC00+((r-0x10000)&0x3FF)
			fmt.Fprintf(&b, "%04X%04X", r1, r2)
			continue
		}
		fmt.Fprintf(&b, "%04X", r)
	}
	return b.String()
}

// cidOf finds the CID of a character in an Adobe collection.
func cidOf(t *testing.T, ordering string, r rune) uint32 {
	for c, u := range cidTable(ordering) {
		if u == r {
			return c
		}
	}
	t.Fatalf("%c is not in %s", r, ordering)
	return 0
}

func pdfBody(t *testing.T, b []byte) map[Field]string {
	t.Helper()
	ts, err := Extract("application/pdf", "x.pdf", b)
	if err != nil {
		t.Fatal(err)
	}
	return fields(ts)
}

func TestPDFSimple(t *testing.T) {
	b := pdf("<< /Root 1 0 R /Info 6 0 R >>",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 /Resources << /Font << /F1 5 0 R >> >> >>",
		"<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>",
		deflated("", "BT /F1 12 Tf 72 700 Td (Invoice) Tj ( total) Tj 0 -14 Td [(Caf) 233 (\\351)] TJ T* [(two) -400 (words)] TJ ET"),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>",
		"<< /Title (Quarterly \\(Q3\\) report) /Subject <FEFF8ACB6C4266F8> >>")
	f := pdfBody(t, b)
	if f[Title] != "Quarterly (Q3) report|" || f[Description] != "請求書|" {
		t.Fatalf("info: %q", f)
	}
	if !strings.Contains(f[Body], "Invoice total\nCafé\ntwo words") {
		t.Fatalf("body: %q", f[Body])
	}
}

func TestPDFFonts(t *testing.T) {
	// A composite font with a ToUnicode map (codes 1, 2, 3).
	toUni := "/CIDInit /ProcSet findresource begin 12 dict begin begincmap 1 begincodespacerange <0000> <FFFF> endcodespacerange " +
		"2 beginbfchar <0001> <" + hexUTF16("請") + "> <0002> <" + hexUTF16("求") + "> endbfchar " +
		"1 beginbfrange <0003> <0004> <" + hexUTF16("書") + "> endbfrange endcmap"
	// A composite font without ToUnicode: CIDs of the Japan1 collection.
	j := fmt.Sprintf("%04X%04X%04X", cidOf(t, "Japan1", '見'), cidOf(t, "Japan1", '積'), cidOf(t, "Japan1", '書'))
	b := pdf("<< /Root 1 0 R >>",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /Contents [4 0 R 8 0 R] /Resources << /Font << /A 5 0 R /B 6 0 R /C 7 0 R >> /XObject << /X1 9 0 R >> >> >>",
		stream("", "BT /A 10 Tf <000100020003> Tj ET BT /B 10 Tf <"+j+"> Tj ET"),
		"<< /Type /Font /Subtype /Type0 /BaseFont /X /Encoding /Identity-H /ToUnicode 10 0 R /DescendantFonts [] >>",
		"<< /Type /Font /Subtype /Type0 /BaseFont /Y /Encoding /Identity-H /DescendantFonts [11 0 R] >>",
		"<< /Type /Font /Subtype /Type0 /BaseFont /Z /Encoding /UniJIS-UCS2-H /DescendantFonts [] >>",
		stream("", "BT /C 10 Tf <"+hexUTF16("東京都")+"> Tj ET /X1 Do"),
		stream("/Type /XObject /Subtype /Form /Resources << /Font << /F 12 0 R >> >>", "BT /F 9 Tf (in a form) Tj ET"),
		stream("", toUni),
		"<< /Type /Font /Subtype /CIDFontType0 /CIDSystemInfo << /Registry (Adobe) /Ordering (Japan1) /Supplement 7 >> >>",
		"<< /Type /Font /Subtype /TrueType /Encoding << /Differences [65 /uni8ACB /eacute] >> >>")
	f := pdfBody(t, b)
	for _, w := range []string{"請求書", "見積書", "東京都", "in a form"} {
		if !strings.Contains(f[Body], w) {
			t.Fatalf("body %q lacks %q", f[Body], w)
		}
	}
}

// Objects inside an object stream, and Differences.
func TestPDFObjectStream(t *testing.T) {
	inner := "<< /Type /Font /Subtype /Type1 /Encoding << /BaseEncoding /WinAnsiEncoding /Differences [65 /uni8ACB /uni6C42 /eacute] >> >> " +
		"<< /Type /Pages /Kids [3 0 R] /Count 1 /Resources << /Font << /F1 6 0 R >> >> >>"
	header := "6 0 2 " + fmt.Sprint(strings.Index(inner, "<< /Type /Pages")) + " "
	b := pdf("<< /Root 1 0 R >>",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"null",
		"<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>",
		stream("", "BT /F1 10 Tf (ABC) Tj ET"),
		deflated(fmt.Sprintf("/Type /ObjStm /N 2 /First %d", len(header)), header+inner))
	// Object 2 is defined in the stream, but "null" above shadows it:
	// rename so that the stream's object 2 is used.
	b = bytes.Replace(b, []byte("2 0 obj\nnull"), []byte("99 0 obj\nnull"), 1)
	f := pdfBody(t, b)
	if !strings.Contains(f[Body], "請求é") {
		t.Fatalf("body: %q", f[Body])
	}
}

func TestPDFSkips(t *testing.T) {
	var se *SkipError
	enc := pdf("<< /Root 1 0 R /Encrypt 2 0 R >>", "<< /Type /Catalog >>", "<< /Filter /Standard /V 2 >>")
	if _, err := Extract("application/pdf", "e.pdf", enc); !errors.As(err, &se) || se.Reason != reasonEncrypted {
		t.Fatalf("encrypted: %v", err)
	}
	if _, err := Extract("", "n.pdf", []byte("not a pdf")); !errors.As(err, &se) || se.Reason != reasonDamaged {
		t.Fatalf("damaged: %v", err)
	}
	// Text only in a font that cannot be decoded (a CMap without a
	// ToUnicode map).
	nofont := pdf("<< /Root 1 0 R >>",
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Contents 4 0 R /Resources << /Font << /F 5 0 R >> >> >>",
		stream("", "BT /F 10 Tf <8140> Tj ET"),
		"<< /Type /Font /Subtype /Type0 /Encoding /90ms-RKSJ-H /DescendantFonts [] >>")
	if _, err := Extract("application/pdf", "f.pdf", nofont); !errors.As(err, &se) || se.Reason != ReasonNoFont {
		t.Fatalf("font: %v", err)
	}
	// A page without text.
	blank := pdf("<< /Root 1 0 R >>", "<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] >>",
		"<< /Type /Page /Contents 4 0 R >>", stream("", "0 0 m 10 10 l S"))
	if _, err := Extract("application/pdf", "b.pdf", blank); !errors.As(err, &se) || se.Reason != ReasonEmpty {
		t.Fatalf("blank: %v", err)
	}
}

func TestCIDTables(t *testing.T) {
	for ord, want := range map[string]rune{"Japan1": '請', "GB1": '请', "CNS1": '請', "Korea1": '한'} {
		tb := cidTable(ord)
		if len(tb) < 10000 {
			t.Fatalf("%s: %d entries", ord, len(tb))
		}
		if cidOf(t, ord, want) == 0 {
			t.Fatalf("%s: no CID for %c", ord, want)
		}
	}
	if cidTable("Nope") != nil {
		t.Fatal("unknown collection")
	}
}

func FuzzPDF(f *testing.F) {
	f.Add(pdf("<< /Root 1 0 R >>", "<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] >>",
		"<< /Type /Page /Contents 4 0 R /Resources << /Font << /F 5 0 R >> >> >>",
		deflated("", "BT /F 1 Tf [(a) -300 (b)] TJ (x) ' ET"),
		"<< /Subtype /Type0 /Encoding /Identity-H /ToUnicode 6 0 R >>",
		stream("", "1 begincodespacerange <00> <FF> endcodespacerange 1 beginbfrange <00> <05> [<0041> <0042>] endbfrange")))
	f.Add([]byte("%PDF-1.4\n1 0 obj << /Kids [1 0 R] >> endobj trailer << /Root 1 0 R >>"))
	f.Fuzz(func(t *testing.T, b []byte) {
		ts, err := Extract("application/pdf", "f.pdf", b)
		if err == nil && len(ts) == 0 {
			t.Fatal("no text and no error")
		}
	})
}
