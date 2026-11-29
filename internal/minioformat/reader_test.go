// SPDX-License-Identifier: MIT OR Apache-2.0

package minioformat

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/paps-jp/pinion/internal/minioformat/minioformattest"
)

func corpusDir(t *testing.T) string { return minioformattest.Dir(t) }

func loadManifest(t *testing.T, path string) []CorpusObject {
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m []CorpusObject
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func drivesOf(t *testing.T, data string) []string {
	return minioformattest.Drives(t, filepath.Dir(data))
}

func checkDeployment(t *testing.T, d *Deployment, manifest []CorpusObject) {
	t.Helper()
	for _, want := range manifest {
		vs, err := d.Versions(want.Bucket, want.Key)
		if err != nil {
			t.Errorf("%s/%s: %v", want.Bucket, want.Key, err)
			continue
		}
		var got *Version
		for i := range vs {
			if vs[i].ID == want.VersionID || (want.VersionID == "" && vs[i].ID == "null") {
				got = &vs[i]
			}
		}
		if got == nil {
			t.Errorf("%s/%s: version %s not found", want.Bucket, want.Key, want.VersionID)
			continue
		}
		if latest := &vs[0] == got; latest != want.IsLatest && want.VersionID != "" && want.VersionID != "null" {
			t.Errorf("%s/%s %s: latest %v, want %v", want.Bucket, want.Key, want.VersionID, latest, want.IsLatest)
		}
		if want.DeleteMarker {
			if got.Type != TypeDelete {
				t.Errorf("%s/%s %s: type %d, want delete marker", want.Bucket, want.Key, want.VersionID, got.Type)
			}
			continue
		}
		if e := strings.Trim(want.ETag, `"`); got.ETag() != e {
			t.Errorf("%s/%s: etag %s, want %s", want.Bucket, want.Key, got.ETag(), e)
		}
		if got.ContentType() != want.ContentType {
			t.Errorf("%s/%s: content-type %q, want %q", want.Bucket, want.Key, got.ContentType(), want.ContentType)
		}
		if um := got.UserMetadata(); len(want.Metadata)+len(um) > 0 && !reflect.DeepEqual(um, want.Metadata) {
			t.Errorf("%s/%s: metadata %v, want %v", want.Bucket, want.Key, um, want.Metadata)
		}
		if want.Tags != nil {
			q, _ := url.ParseQuery(got.Tags())
			tags := map[string]string{}
			for k := range q {
				tags[k] = q.Get(k)
			}
			if !reflect.DeepEqual(tags, want.Tags) {
				t.Errorf("%s/%s: tags %v, want %v", want.Bucket, want.Key, tags, want.Tags)
			}
		}
		r, _, err := d.OpenVersion(want.Bucket, want.Key, got.ID)
		if err != nil {
			t.Errorf("%s/%s: open: %v", want.Bucket, want.Key, err)
			continue
		}
		h := sha256.New()
		n, err := io.Copy(h, r)
		r.Close()
		if err != nil {
			t.Errorf("%s/%s: read: %v", want.Bucket, want.Key, err)
			continue
		}
		if n != want.Size || hex.EncodeToString(h.Sum(nil)) != want.SHA256 {
			t.Errorf("%s/%s: read %d bytes sha256 %x, want %d %s", want.Bucket, want.Key, n, h.Sum(nil), want.Size, want.SHA256)
		}
	}
}

func TestReadCorpus(t *testing.T) {
	dir := corpusDir(t)
	for _, name := range []string{"obs1", "obs4", "obs8"} {
		t.Run(name, func(t *testing.T) {
			manifest := loadManifest(t, filepath.Join(dir, name, "manifest.json"))
			drives := drivesOf(t, filepath.Join(dir, name, "data"))
			d, err := Open(drives)
			if err != nil {
				t.Fatal(err)
			}
			checkDeployment(t, d, manifest)

			// Every key in the manifest is listed, and nothing else.
			want := map[string]bool{}
			for _, o := range manifest {
				want[o.Bucket+"/"+o.Key] = true
			}
			got := map[string]bool{}
			bs, _ := d.Buckets()
			for _, b := range bs {
				keys, err := d.Keys(b)
				if err != nil {
					t.Fatal(err)
				}
				for _, k := range keys {
					got[b+"/"+k] = true
				}
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("keys %v, want %v", got, want)
			}

			bm, err := d.BucketMetadata("obsv")
			if err != nil {
				t.Fatal(err)
			}
			if bm.Name != "obsv" || bm.Created.IsZero() || !strings.Contains(string(bm.Configs["VersioningConfigXML"]), "<Status>Enabled</Status>") {
				t.Errorf("obsv metadata: %+v", bm)
			}
			if name != "obs1" { // the single-drive capture predates the bucket policy
				bm, err := d.BucketMetadata("obs")
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(string(bm.Configs["PolicyConfigJSON"]), "arn:aws:s3:::obs/dir/*") ||
					!strings.Contains(string(bm.Configs["TaggingConfigXML"]), "infra") {
					t.Errorf("obs metadata: %q", bm.Configs)
				}
			}

			if len(drives) == 1 {
				return
			}
			// Lose as many drives as there is parity (half of them here).
			lost := len(drives) / 2
			d2, err := Open(drives[lost:])
			if err != nil {
				t.Fatal(err)
			}
			checkDeployment(t, d2, manifest)
			// One drive more is too many.
			d3, err := Open(drives[lost+1:])
			if err != nil {
				t.Fatal(err)
			}
			if _, err := d3.Versions("obs", "large-3m"); !errors.Is(err, ErrQuorum) {
				t.Errorf("one drive too many lost: %v", err)
			}
		})
	}
}

// TestReadCorrupt flips bytes in one shard of an erasure-coded object: the
// reader finds the bad shard with the parity and still returns the data.
func TestReadCorrupt(t *testing.T) {
	src := filepath.Join(corpusDir(t), "obs4")
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(src)); err != nil {
		t.Fatal(err)
	}
	drives := drivesOf(t, filepath.Join(dir, "data"))
	parts, _ := filepath.Glob(filepath.Join(drives[1], "obs", "large-3m", "*", "part.1"))
	if len(parts) != 1 {
		t.Fatal("part file not found")
	}
	b, _ := os.ReadFile(parts[0])
	for i := 1000; i < 1100; i++ {
		b[i] ^= 0xff
	}
	b[len(b)-10] ^= 1 // last block too
	os.WriteFile(parts[0], b, 0o644)
	d, err := Open(drives)
	if err != nil {
		t.Fatal(err)
	}
	var obj []CorpusObject
	for _, o := range loadManifest(t, filepath.Join(dir, "manifest.json")) {
		if o.Key == "large-3m" {
			obj = append(obj, o)
		}
	}
	checkDeployment(t, d, obj)
}

// TestReadCorruptNoParity: without parity a damaged block cannot be found,
// but the ETag check fails the read before the last bytes are returned.
func TestReadCorruptNoParity(t *testing.T) {
	src := filepath.Join(corpusDir(t), "obs1")
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(src)); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"large-3m", "multipart"} {
		parts, _ := filepath.Glob(filepath.Join(dir, "data", "obs", key, "*", "part.1"))
		if len(parts) != 1 {
			t.Fatal("part file not found")
		}
		b, _ := os.ReadFile(parts[0])
		b[5000] ^= 0x55
		os.WriteFile(parts[0], b, 0o644)
	}
	d, err := Open([]string{filepath.Join(dir, "data")})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"large-3m", "multipart"} {
		r, v, err := d.OpenVersion("obs", key, "")
		if err != nil {
			t.Fatal(err)
		}
		n, err := io.Copy(io.Discard, r)
		r.Close()
		if !errors.Is(err, ErrCorrupt) || n >= v.Size {
			t.Errorf("%s: read %d of %d bytes, err %v", key, n, v.Size, err)
		}
	}
}

// TestWalkKeys checks the walk against the manifest (S3 order, as MinIO
// listed it) for many prefix and start positions.
func TestWalkKeys(t *testing.T) {
	for _, name := range []string{"obs1", "obs4", "obs8"} {
		capture := filepath.Join(minioformattest.Dir(t), name)
		d, err := Open(minioformattest.Drives(t, capture))
		if err != nil {
			t.Fatal(err)
		}
		var all []string
		for _, o := range minioformattest.Manifest(t, capture) {
			if o.Bucket == "obs" && (len(all) == 0 || all[len(all)-1] != o.Key) {
				all = append(all, o.Key)
			}
		}
		if got, _ := d.Keys("obs"); !reflect.DeepEqual(got, all) {
			t.Fatalf("%s: walk order\n got %q\nwant %q", name, got, all)
		}
		starts := []string{"", "a", "dir", "dir/", "dir/nested/key.bin", "order/a", "order/a-", "order/a/", "sort/p", "sort/p/",
			"sort/p/1", "sort/p/1x", "sort/p/1x/deep", "sort/p0", "zzz", "\xff"}
		prefixes := []string{"", "sort/", "sort/p", "sort/p/", "order/a", "dir/n", "nope/", "日本語/"}
		for _, prefix := range prefixes {
			for _, after := range append(starts, all...) {
				var want []string
				for _, k := range all {
					if strings.HasPrefix(k, prefix) && k > after {
						want = append(want, k)
					}
				}
				var got []string
				d.WalkKeys("obs", prefix, after, func(k string) bool {
					got = append(got, k)
					return true
				})
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("%s: prefix %q after %q\n got %q\nwant %q", name, prefix, after, got, want)
				}
			}
		}
		// Stopping early.
		n := 0
		d.WalkKeys("obs", "", "", func(string) bool { n++; return n < 3 })
		if n != 3 {
			t.Errorf("stop: %d", n)
		}
	}
}
