// SPDX-License-Identifier: MIT OR Apache-2.0

package search

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/storage"
)

var now = time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

func obj(key string, size int64, age time.Duration, ct string, tags, meta map[string]string) storage.ObjectInfo {
	return storage.ObjectInfo{Bucket: "b", Key: key, Size: size, ModTime: now.Add(-age), ContentType: ct, Tags: tags, UserMeta: meta, ETag: "abc"}
}

func TestMatch(t *testing.T) {
	day := 24 * time.Hour
	big := obj("logs/2026/app.log", 2_000_000_000, 2*day, "text/plain; charset=utf-8",
		map[string]string{"project": "x", "tier": "hot"}, map[string]string{"owner": "alice", "priority": "10"})
	small := obj("img/cat.JPG", 1500, 40*day, "image/jpeg", map[string]string{"project": "y"}, nil)
	cases := []struct {
		q           string
		big, small  bool
		errContains string
	}{
		{q: "", big: true, small: true},
		{q: `tag.project=x AND size>1GB AND modified<7d AND meta.owner~"a*" AND key^logs/`, big: true},
		{q: `tag.project=x size>1GB`, big: true},
		{q: `tag.project=y OR size > 1.5GiB`, big: true, small: true},
		{q: `size>=1500 size<=1500`, small: true},
		{q: `size<2KiB`, small: true},
		{q: `modified>30d`, small: true},
		{q: `modified>=2026-11-27`, big: true},
		{q: `modified<2026-11-01`, small: true},
		{q: `modified=2026-11-27`, big: true},
		{q: `modified>2026-11-27T11:00:00Z`, big: true},
		{q: `type=image/jpeg`, small: true},
		{q: `type~image/*`, small: true},
		{q: `type=TEXT/PLAIN`, big: true},
		{q: `key~*.jpg`},
		{q: `key~*.JPG`, small: true},
		{q: `key~img/???.JPG`, small: true},
		{q: `cat`, small: true},
		{q: `"app.log"`, big: true},
		{q: `NOT tag.project=x`, small: true},
		{q: `-key^logs/`, small: true},
		{q: `tag.tier!=hot`, small: true},
		{q: `meta.priority>9`, big: true},
		{q: `meta.Owner=alice`, big: true},
		{q: `(tag.project=x OR tag.project=y) AND size<1MB`, small: true},
		{q: `tag.project:x`, big: true},
		{q: `etag="abc"`, big: true, small: true},
		{q: `bucket=b key^img`, small: true},
		{q: `a OR`, errContains: "missing"},
		{q: `(size>1`, errContains: "parenthesis"},
		{q: `size~1`, errContains: "supports"},
		{q: `colour=red`, errContains: "unknown field"},
		{q: `size>big`, errContains: "not a size"},
		{q: `modified<soon`, errContains: "neither"},
		{q: `key=`, errContains: "value is missing"},
		{q: `size=>1`, errContains: "unknown operator"},
		{q: `"open`, errContains: "quote"},
	}
	for _, c := range cases {
		q, err := Parse(c.q)
		if c.errContains != "" {
			if err == nil || !strings.Contains(err.Error(), c.errContains) {
				t.Errorf("%q: want error containing %q, got %v", c.q, c.errContains, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q: %v", c.q, err)
			continue
		}
		if got := q.Match(big, now); got != c.big {
			t.Errorf("%q on big: %v", c.q, got)
		}
		if got := q.Match(small, now); got != c.small {
			t.Errorf("%q on small: %v", c.q, got)
		}
	}
}

func TestPrefixAndBuckets(t *testing.T) {
	for q, want := range map[string]string{
		"key^logs/ size>1":               "logs/",
		"key~logs/2026/*.gz":             "logs/2026/",
		"key^a OR key^b":                 "",
		"tag.x=1":                        "",
		"key^logs/ key^logs/2026/":       "logs/2026/",
		"NOT key^logs/":                  "",
		"(key^logs/ AND size>1) tag.a=b": "logs/",
		"key=exact/name.txt":             "exact/name.txt",
	} {
		p, err := Parse(q)
		if err != nil {
			t.Fatal(err)
		}
		if got := p.Prefix(); got != want {
			t.Errorf("Prefix(%q) = %q, want %q", q, got, want)
		}
	}
	p, _ := Parse("bucket=a OR bucket=b")
	if got := p.Buckets(); strings.Join(got, ",") != "a,b" {
		t.Errorf("buckets: %v", got)
	}
	p, _ = Parse("bucket=a OR size>1")
	if p.Buckets() != nil {
		t.Errorf("buckets with an unrestricted branch: %v", p.Buckets())
	}
}

func TestGlob(t *testing.T) {
	for _, c := range []struct {
		p, s string
		ok   bool
	}{
		{"*", "", true}, {"*", "a/b/c", true}, {"a*", "abc", true}, {"*c", "abc", true},
		{"a*c", "ac", true}, {"a*c", "abcbc", true}, {"a*c", "abcb", false}, {"?", "", false},
		{"a?c", "abc", true}, {"*.jpg", "x/y.jpg", true}, {"*.jpg", "x/y.jpeg", false}, {"**", "x", true},
	} {
		if Glob(c.p, c.s) != c.ok {
			t.Errorf("Glob(%q, %q) != %v", c.p, c.s, c.ok)
		}
	}
}

type fakeLister map[string][]storage.ObjectInfo

func (f fakeLister) ListObjects(_ context.Context, bucket, prefix, _, after string, max int) (storage.ListResult, error) {
	objs, ok := f[bucket]
	if !ok {
		return storage.ListResult{}, storage.ErrBucketNotFound
	}
	var res storage.ListResult
	for _, o := range objs {
		if o.Key <= after || !strings.HasPrefix(o.Key, prefix) {
			continue
		}
		if len(res.Objects) == max {
			res.IsTruncated = true
			break
		}
		res.Objects = append(res.Objects, o)
		res.NextMarker = o.Key
	}
	return res, nil
}

func TestRunPagesAcrossBuckets(t *testing.T) {
	l := fakeLister{}
	for _, b := range []string{"a", "b"} {
		for i := 0; i < 2500; i++ {
			k := fmt.Sprintf("k/%05d", i)
			l[b] = append(l[b], storage.ObjectInfo{Bucket: b, Key: k, Size: int64(i)})
		}
		sort.Slice(l[b], func(i, j int) bool { return l[b][i].Key < l[b][j].Key })
	}
	q, _ := Parse("size>=2000")
	var all []string
	after := ""
	for pages := 0; ; pages++ {
		res, err := Run(context.Background(), l, q, Options{Buckets: []string{"b", "a", "missing"}, Limit: 300, After: after, Now: now})
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range res.Objects {
			all = append(all, o.Bucket+"/"+o.Key)
		}
		if !res.Truncated {
			break
		}
		after = res.Next
		if pages > 10 {
			t.Fatal("too many pages")
		}
	}
	if len(all) != 1000 || all[0] != "a/k/02000" || all[999] != "b/k/02499" {
		t.Fatalf("got %d matches, first %v last %v", len(all), all[0], all[len(all)-1])
	}
	// MaxScan bounds the work of one call.
	res, _ := Run(context.Background(), l, q, Options{Buckets: []string{"a"}, MaxScan: 10, Now: now})
	if !res.Truncated || res.Scanned != 10 || res.Next != "a/k/00009" {
		t.Fatalf("max scan: %+v", res)
	}
	if _, err := Run(context.Background(), l, q, Options{Buckets: []string{"a"}, After: "nobucket"}); err == nil {
		t.Fatal("bad cursor accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Run(ctx, l, q, Options{Buckets: []string{"a"}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %v", err)
	}
}
