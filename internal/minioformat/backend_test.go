// SPDX-License-Identifier: MIT OR Apache-2.0

package minioformat

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/minioformat/minioformattest"
	"github.com/paps-jp/pinion/internal/storage"
)

func TestBackend(t *testing.T) {
	capture := filepath.Join(minioformattest.Dir(t), "obs4")
	d, err := Open(minioformattest.Drives(t, capture))
	if err != nil {
		t.Fatal(err)
	}
	b := NewBackend(d)
	ctx := context.Background()

	bs, err := b.ListBuckets(ctx)
	if err != nil || len(bs) != 3 || bs[0].Name != "obs" || bs[0].Created.IsZero() {
		t.Fatalf("buckets %+v %v", bs, err)
	}
	cfg, _ := b.GetBucketConfig(ctx, "obsv")
	if cfg.Versioning != storage.VersioningEnabled {
		t.Errorf("obsv versioning %q", cfg.Versioning)
	}
	cfg, _ = b.GetBucketConfig(ctx, "obslock")
	if cfg.Versioning != storage.VersioningEnabled || !strings.Contains(string(cfg.ObjectLock), "Enabled") {
		t.Errorf("obslock config %q %q", cfg.Versioning, cfg.ObjectLock)
	}
	cfg, _ = b.GetBucketConfig(ctx, "obs")
	if cfg.Versioning != "" || cfg.Tags["team"] != "infra" || !strings.Contains(string(cfg.Policy), "s3:GetObject") {
		t.Errorf("obs config %+v", cfg)
	}

	info, err := b.StatObject(ctx, "obs", "headers.html", "")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"cache-control": "max-age=60", "content-disposition": `attachment; filename="a.html"`,
		"content-encoding": "identity", "content-language": "ja", "expires": "Mon, 03 Feb 2031 04:05:06 GMT"}
	for k, v := range want {
		if info.SysMeta[k] != v {
			t.Errorf("%s = %q, want %q", k, info.SysMeta[k], v)
		}
	}
	if info.ContentType != "text/html" || info.VersionID != "null" || !info.IsLatest {
		t.Errorf("headers.html %+v", info)
	}
	info, err = b.StatObject(ctx, "obslock", "locked.txt", "")
	if err != nil {
		t.Fatal(err)
	}
	if info.Retention == nil || info.Retention.Mode != storage.LockGovernance ||
		!info.Retention.Until.Equal(time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)) || !info.LegalHold {
		t.Errorf("lock %+v %v", info.Retention, info.LegalHold)
	}
	info, _ = b.StatObject(ctx, "obs", "multipart", "")
	if !info.Multipart || len(info.Parts) != 2 || info.Parts[0].Size != 5<<20 {
		t.Errorf("multipart %+v", info)
	}
	if _, err := b.StatObject(ctx, "obsv", "gone", ""); !errors.As(err, new(*storage.DeleteMarkerError)) {
		t.Errorf("gone: %v", err)
	}
	if _, err := b.StatObject(ctx, "obs", "nope", ""); !errors.Is(err, storage.ErrObjectNotFound) {
		t.Errorf("nope: %v", err)
	}
	if _, err := b.StatObject(ctx, "nobucket", "x", ""); !errors.Is(err, storage.ErrBucketNotFound) {
		t.Errorf("nobucket: %v", err)
	}

	// Listing in pages, with and without delete markers.
	var keys []string
	after := ""
	for {
		page, err := b.ListKeys(ctx, "obs", "", after, 4, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		for _, o := range page {
			keys = append(keys, o.Key)
		}
		after = page[len(page)-1].Key
	}
	if len(keys) != 12 || keys[0] != "dir/nested/key.bin" {
		t.Errorf("keys %v", keys)
	}
	if page, _ := b.ListKeys(ctx, "obs", "ec-", "", 0, false); len(page) != 3 {
		t.Errorf("prefix ec-: %d", len(page))
	}
	if page, _ := b.ListKeys(ctx, "obsv", "", "", 0, false); len(page) != 1 {
		t.Errorf("obsv without markers: %d", len(page))
	}
	if page, _ := b.ListKeys(ctx, "obsv", "", "", 0, true); len(page) != 2 || !page[1].DeleteMarker {
		t.Errorf("obsv with markers: %+v", page)
	}
	if vs, _ := b.ListVersions(ctx, "obsv", "doc"); len(vs) != 4 || !vs[0].IsLatest || !vs[1].DeleteMarker {
		t.Errorf("doc versions %+v", vs)
	}

	// Ranged reads.
	obj, _ := b.OpenObject(ctx, "obs", "small.txt", "")
	r, err := obj.Reader(6, 5)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(r)
	r.Close()
	if string(got) != "minio" {
		t.Errorf("range %q", got)
	}
	if err := b.MakeBucket(ctx, "x"); !errors.Is(err, ErrReadOnly) {
		t.Errorf("write accepted: %v", err)
	}
}
