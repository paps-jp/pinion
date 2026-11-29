// SPDX-License-Identifier: MIT OR Apache-2.0

// Package minioformattest gives tests the MinIO drives captured by
// scripts/minio-observe.sh (internal/minioformat/testdata/corpus.tar.gz).
package minioformattest

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Object is one entry of a capture's manifest.json: what MinIO returned
// over S3 for each version after the corpus was written.
type Object struct {
	Bucket             string            `json:"bucket"`
	Key                string            `json:"key"`
	VersionID          string            `json:"versionId,omitempty"`
	DeleteMarker       bool              `json:"deleteMarker,omitempty"`
	IsLatest           bool              `json:"isLatest,omitempty"`
	Size               int64             `json:"size"`
	ETag               string            `json:"etag,omitempty"`
	MD5                string            `json:"md5,omitempty"`
	SHA256             string            `json:"sha256,omitempty"`
	ContentType        string            `json:"contentType,omitempty"`
	Metadata           map[string]string `json:"metadata,omitempty"`
	Tags               map[string]string `json:"tags,omitempty"`
	LastModified       string            `json:"lastModified,omitempty"`
	CacheControl       string            `json:"cacheControl,omitempty"`
	ContentDisposition string            `json:"contentDisposition,omitempty"`
	ContentEncoding    string            `json:"contentEncoding,omitempty"`
	ContentLanguage    string            `json:"contentLanguage,omitempty"`
	Expires            string            `json:"expires,omitempty"`
	LockMode           string            `json:"lockMode,omitempty"`
	RetainUntil        string            `json:"retainUntil,omitempty"`
	LegalHold          string            `json:"legalHold,omitempty"`
	Content            string            `json:"content,omitempty"`
	// Hidden marks a key MinIO serves but does not list (a key below
	// another key, such as "a/b" next to "a").
	Hidden bool `json:"hidden,omitempty"`
}

// Dir returns a directory holding the captures obs1, obs4 and obs8 (1, 4
// and 8 drives; each with data/ and manifest.json): $PINION_MINIO_CORPUS,
// or the bundled archive extracted to a temporary directory. The test is
// skipped when neither exists.
func Dir(t testing.TB) string {
	t.Helper()
	if d := os.Getenv("PINION_MINIO_CORPUS"); d != "" {
		return d
	}
	_, self, _, _ := runtime.Caller(0)
	f, err := os.Open(filepath.Join(filepath.Dir(self), "..", "testdata", "corpus.tar.gz"))
	if err != nil {
		t.Skip("no internal/minioformat/testdata/corpus.tar.gz")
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
		if !strings.HasPrefix(p, dir+string(filepath.Separator)) {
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

// Manifest reads a capture's manifest.json.
func Manifest(t testing.TB, capture string) []Object {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(capture, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m []Object
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// Drives returns the drive directories of a capture, in name order.
func Drives(t testing.TB, capture string) []string {
	t.Helper()
	data := filepath.Join(capture, "data")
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
	return out
}
