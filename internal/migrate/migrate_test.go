// SPDX-License-Identifier: MIT OR Apache-2.0

package migrate

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/server"
)

func newServer(t *testing.T) *client.Client {
	t.Helper()
	inst, err := server.New(context.Background(), server.Config{
		Drives: []string{t.TempDir()}, RootUser: "migrator", RootPassword: "migrator-secret",
		Region: "us-east-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(inst.Handler)
	t.Cleanup(ts.Close)
	c, err := client.New(ts.URL, "migrator", "migrator-secret", "")
	if err != nil {
		t.Fatal(err)
	}
	// Small multipart settings so the test exercises multipart on both sides.
	c.MultipartThreshold, c.PartSize = 6<<20, 5<<20
	return c
}

func get(t *testing.T, c *client.Client, b, k string) ([]byte, client.ObjectInfo) {
	t.Helper()
	rc, info, err := c.Get(context.Background(), b, k)
	if err != nil {
		t.Fatalf("get %s/%s: %v", b, k, err)
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return data, info
}

func TestMigrateEndToEnd(t *testing.T) {
	ctx := context.Background()
	src, dst := newServer(t), newServer(t)

	big := make([]byte, 13<<20)
	rand.Read(big)
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write([]byte(strings.Repeat("compressible ", 1000)))
	zw.Close()

	type obj struct {
		bucket, key string
		data        []byte
		opts        client.PutOptions
	}
	objs := []obj{
		{"photos", "2026/11/a.jpg", []byte("jpeg-bytes"), client.PutOptions{ContentType: "image/jpeg",
			Metadata: map[string]string{"camera": "x100"}, Tags: map[string]string{"album": "trip", "keep": "yes"}}},
		{"photos", "日本語/スペース あり.txt", []byte("unicode"), client.PutOptions{}},
		{"photos", "empty", nil, client.PutOptions{}},
		{"photos", "big.bin", big, client.PutOptions{ContentType: "application/octet-stream"}},
		{"logs", "app.log.gz", gz.Bytes(), client.PutOptions{ContentType: "text/plain",
			SysMeta: map[string]string{"Content-Encoding": "gzip", "Cache-Control": "max-age=60"}}},
	}
	for _, b := range []string{"photos", "logs"} {
		if err := src.MakeBucket(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	for _, o := range objs {
		if _, err := src.PutObject(ctx, o.bucket, o.key, bytes.NewReader(o.data), int64(len(o.data)), o.opts); err != nil {
			t.Fatalf("seed %s: %v", o.key, err)
		}
	}

	// plan
	p, err := MakePlan(ctx, src, dst, PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if p.Objects != int64(len(objs)) || len(p.Buckets) != 2 || p.SourceServer != "Pinion" || len(p.Blockers) != 0 {
		t.Fatalf("plan: %+v", p)
	}
	for _, b := range p.Buckets {
		if b.Name == "photos" && (b.MultipartObjects != 1 || b.SampledTagged != 1) {
			t.Fatalf("plan photos: %+v", b)
		}
	}

	// dry run changes nothing
	sum, err := Run(ctx, src, dst, RunOptions{DryRun: true}, nil)
	if err != nil || sum.Planned != int64(len(objs)) || sum.Copied != 0 {
		t.Fatalf("dry run: %+v %v", sum, err)
	}
	if bs, _ := dst.ListBuckets(ctx); len(bs) != 0 {
		t.Fatalf("dry run created buckets: %v", bs)
	}

	// run
	sum, err = Run(ctx, src, dst, RunOptions{Workers: 3}, nil)
	if err != nil || sum.Copied != int64(len(objs)) || sum.Verified != int64(len(objs)) || sum.Failed != 0 {
		t.Fatalf("run: %+v %v", sum, err)
	}
	for _, o := range objs {
		got, info := get(t, dst, o.bucket, o.key)
		if !bytes.Equal(got, o.data) {
			t.Fatalf("%s: content differs (%d vs %d bytes)", o.key, len(got), len(o.data))
		}
		if o.opts.ContentType != "" && info.ContentType != o.opts.ContentType {
			t.Fatalf("%s: content type %q", o.key, info.ContentType)
		}
		for k, v := range o.opts.Metadata {
			if info.Metadata[k] != v {
				t.Fatalf("%s: metadata %v", o.key, info.Metadata)
			}
		}
		for k, v := range o.opts.SysMeta {
			if info.SysMeta[k] != v {
				t.Fatalf("%s: %s = %q", o.key, k, info.SysMeta[k])
			}
		}
		if len(o.opts.Tags) > 0 {
			tags, err := dst.GetTags(ctx, o.bucket, o.key)
			if err != nil || len(tags) != len(o.opts.Tags) || tags["album"] != "trip" {
				t.Fatalf("%s: tags %v %v", o.key, tags, err)
			}
		}
	}

	// rerun is a no-op (resumable)
	sum, err = Run(ctx, src, dst, RunOptions{}, nil)
	if err != nil || sum.Copied != 0 || sum.Skipped != int64(len(objs)) {
		t.Fatalf("rerun: %+v %v", sum, err)
	}

	// changes on the source, then sync --remove
	src.PutObject(ctx, "photos", "2026/11/a.jpg", strings.NewReader("edited jpeg"), 11, client.PutOptions{})
	src.Delete(ctx, "photos", "empty")
	src.PutObject(ctx, "logs", "new.log", strings.NewReader("new"), 3, client.PutOptions{})
	sum, err = Run(ctx, src, dst, RunOptions{Remove: true, DryRun: true}, nil)
	if err != nil || sum.Planned != 3 {
		t.Fatalf("sync dry run: %+v %v", sum, err)
	}
	sum, err = Run(ctx, src, dst, RunOptions{Remove: true}, nil)
	if err != nil || sum.Copied != 2 || sum.Removed != 1 || sum.Skipped != 3 {
		t.Fatalf("sync: %+v %v", sum, err)
	}
	if got, _ := get(t, dst, "photos", "2026/11/a.jpg"); string(got) != "edited jpeg" {
		t.Fatalf("sync did not update: %q", got)
	}
	if _, err := dst.Stat(ctx, "photos", "empty"); err == nil {
		t.Fatal("sync --remove kept a deleted object")
	}
}
