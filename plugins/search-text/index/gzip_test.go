// SPDX-License-Identifier: MIT OR Apache-2.0

package index

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/paps-jp/pinion/plugins/search-text/extract"
)

// A bundle compressed with gzip, a member a line as a crawler may write
// it, is indexed, found, checked and cut into snippets as the same bundle
// uncompressed; one damaged is skipped.
func TestGzipBundle(t *testing.T) {
	s := newStore(t, t.TempDir(), &clock{t: time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)})
	defer s.Close()
	b, err := s.Bucket("bk", true)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for i := 0; i < 20; i++ {
		lines = append(lines, fmt.Sprintf(`{"url":"u%d","site":"s%d","at":%d,"title":"便り %d","text":%q,"lang":"ja"}`+"\n",
			i, i%3, 1764900000+i, i, []string{"今月の請求書です", "請求書類の書き方", "関係のない文"}[i%3]))
	}
	var z bytes.Buffer
	for _, l := range lines {
		w := gzip.NewWriter(&z)
		w.Write([]byte(l))
		w.Close()
	}
	damaged := append([]byte(nil), z.Bytes()[:z.Len()-3]...)
	bd := pages
	bd.Match = "crawl/*"
	items := []Item{
		{Key: "crawl/a.jsonl", ContentType: "application/x-ndjson", Body: []byte(strings.Join(lines, "")), Modified: 1},
		{Key: "crawl/b.jsonl.gz", ContentType: "application/gzip", Body: z.Bytes(), Modified: 1},
		{Key: "crawl/c.jsonl.gz", ContentType: "application/gzip", Body: damaged, Modified: 1},
	}
	if err := b.ApplyWith(items, nil, ApplyOptions{Bundles: []extract.Bundle{bd}}); err != nil {
		t.Fatal(err)
	}
	for _, term := range []string{"請求書", "請求書類", "便り"} {
		ms, err := b.SearchWith(term, SearchOptions{Verify: true})
		if err != nil {
			t.Fatal(err)
		}
		byKey := map[string][]Match{}
		for _, m := range ms {
			byKey[m.Key] = append(byKey[m.Key], m)
		}
		plain, zipped := byKey["crawl/a.jsonl"], byKey["crawl/b.jsonl.gz"]
		if len(plain) == 0 || len(byKey["crawl/c.jsonl.gz"]) != 0 || len(byKey) != 2 {
			t.Fatalf("%s: %d plain, objects %d", term, len(plain), len(byKey))
		}
		var refs []DocRef
		for i := range zipped {
			zipped[i].Key = plain[min(i, len(plain)-1)].Key
			refs = append(refs, DocRef{"crawl/a.jsonl", plain[min(i, len(plain)-1)].Line}, DocRef{"crawl/b.jsonl.gz", zipped[i].Line})
		}
		if !reflect.DeepEqual(plain, zipped) {
			t.Fatalf("%s:\nplain  %+v\nzipped %+v", term, plain, zipped)
		}
		sn, err := b.Snippets(refs, term, 5)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < len(refs); i += 2 {
			a, z := sn[refs[i]], sn[refs[i+1]]
			if len(a.Parts) == 0 || !reflect.DeepEqual(a, z) {
				t.Fatalf("%s snippets of line %d: %+v and %+v", term, refs[i].Line, a, z)
			}
		}
	}
	sk, _ := b.ListSkipped("", false, "", 10)
	if len(sk) != 1 || sk[0].Key != "crawl/c.jsonl.gz" || sk[0].Reason != ReasonExtractFailed {
		t.Fatalf("skipped: %+v", sk)
	}
}
