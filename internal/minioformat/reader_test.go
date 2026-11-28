// SPDX-License-Identifier: MIT OR Apache-2.0

package minioformat

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// corpusDir returns a directory with the captured MinIO deployments
// (obs1, obs4, obs8: 1, 4 and 8 drives, each with data/ and manifest.json):
// PINION_MINIO_CORPUS, or testdata/corpus.tar.gz extracted to a temp dir.
func corpusDir(t *testing.T) string {
	if d := os.Getenv("PINION_MINIO_CORPUS"); d != "" {
		return d
	}
	f, err := os.Open(filepath.Join("testdata", "corpus.tar.gz"))
	if err != nil {
		t.Skip("no testdata/corpus.tar.gz")
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, filepath.FromSlash(h.Name))
		if !strings.HasPrefix(p, dir) {
			t.Fatalf("bad path %s", h.Name)
		}
		switch h.Typeflag {
		case tar.TypeDir:
			os.MkdirAll(p, 0o755)
		case tar.TypeReg:
			os.MkdirAll(filepath.Dir(p), 0o755)
			out, err := os.Create(p)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.Copy(out, tr); err != nil {
				t.Fatal(err)
			}
			out.Close()
		}
	}
	return dir
}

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
	if _, err := os.Stat(filepath.Join(data, ".minio.sys")); err == nil {
		return []string{data}
	}
	ents, err := os.ReadDir(data)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, filepath.Join(data, e.Name()))
	}
	sort.Strings(out)
	return out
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
