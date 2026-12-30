// SPDX-License-Identifier: MIT OR Apache-2.0

package migrate

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/server"
)

func newServer(t *testing.T) *client.Client {
	t.Helper()
	return newServerKMS(t, "")
}

func newServerKMS(t *testing.T, kmsKey string) *client.Client {
	t.Helper()
	inst, err := server.New(context.Background(), server.Config{
		Drives: []string{t.TempDir()}, RootUser: "migrator", RootPassword: "migrator-secret",
		Region: "us-east-1", KMSSecretKey: kmsKey, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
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

// Objects copied to a bucket with default encryption are verified too, those
// sent in several parts included.
func TestMigrateToEncryptedBucket(t *testing.T) {
	ctx := context.Background()
	src, dst := newServer(t), newServerKMS(t, "migrate-test:MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	big := make([]byte, 13<<20)
	rand.Read(big)
	for _, c := range []*client.Client{src, dst} {
		if err := c.MakeBucket(ctx, "docs"); err != nil {
			t.Fatal(err)
		}
	}
	if err := dst.PutBucketSubresource(ctx, "docs", "encryption", []byte(`<ServerSideEncryptionConfiguration><Rule><ApplyServerSideEncryptionByDefault><SSEAlgorithm>AES256</SSEAlgorithm></ApplyServerSideEncryptionByDefault></Rule></ServerSideEncryptionConfiguration>`)); err != nil {
		t.Fatal(err)
	}
	for k, data := range map[string][]byte{"small.txt": []byte("small"), "big.bin": big} {
		if _, err := src.PutObject(ctx, "docs", k, bytes.NewReader(data), int64(len(data)), client.PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	sum, err := Run(ctx, src, dst, RunOptions{}, nil)
	if err != nil || sum.Copied != 2 || sum.Verified != 2 || sum.Unverified != 0 || sum.Failed != 0 {
		t.Fatalf("run: %+v %v", sum, err)
	}
	if got, info := get(t, dst, "docs", "big.bin"); !bytes.Equal(got, big) || !info.Encrypted {
		t.Fatalf("big.bin: same content %v, encrypted %v", bytes.Equal(got, big), info.Encrypted)
	}
}

func TestMigrateAllVersions(t *testing.T) {
	ctx := context.Background()
	src, dst := newServer(t), newServer(t)
	src.MakeBucket(ctx, "hist")
	put := func(k, s string) {
		t.Helper()
		if _, err := src.PutObject(ctx, "hist", k, strings.NewReader(s), int64(len(s)), client.PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	put("doc", "v0-null") // written before versioning: the "null" version
	if err := src.SetVersioning(ctx, "hist", "Enabled"); err != nil {
		t.Fatal(err)
	}
	put("doc", "v1")
	put("doc", "v2-latest")
	put("gone", "x")
	src.Delete(ctx, "hist", "gone") // delete marker
	put("plain", "only")

	sum, err := Run(ctx, src, dst, RunOptions{Versions: "all", DryRun: true}, nil)
	if err != nil || sum.Planned != 7 { // 6 versions and setting the versioning status
		t.Fatalf("dry run: %+v %v", sum, err)
	}
	sum, err = Run(ctx, src, dst, RunOptions{Versions: "all"}, nil)
	if err != nil || sum.Copied != 6 || sum.Failed != 0 {
		t.Fatalf("run: %+v %v", sum, err)
	}
	if st, _ := dst.Versioning(ctx, "hist"); st != "Enabled" {
		t.Fatalf("target versioning %q", st)
	}
	srcH, _ := histories(ctx, src, "hist")
	dstH, _ := histories(ctx, dst, "hist")
	for k, sv := range srcH {
		dv := dstH[k]
		if !sameShape(sv, dv) {
			t.Fatalf("%s: history shape differs: %+v vs %+v", k, sv, dv)
		}
		for i := range sv {
			if sv[i].DeleteMarker {
				continue
			}
			a, _ := readVersion(t, src, "hist", k, sv[i].VersionID)
			b, _ := readVersion(t, dst, "hist", k, dv[i].VersionID)
			if a != b {
				t.Fatalf("%s version %d: %q vs %q", k, i, a, b)
			}
		}
	}
	if _, err := dst.Stat(ctx, "hist", "gone"); err == nil {
		t.Fatal("delete marker was not recreated")
	}
	sum, err = Run(ctx, src, dst, RunOptions{Versions: "all"}, nil)
	if err != nil || sum.Copied != 0 || sum.Skipped != 6 {
		t.Fatalf("rerun: %+v %v", sum, err)
	}
}

func readVersion(t *testing.T, c *client.Client, b, k, vid string) (string, error) {
	t.Helper()
	rc, _, err := c.GetVersion(context.Background(), b, k, vid)
	if err != nil {
		t.Fatalf("get %s@%s: %v", k, vid, err)
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	return string(data), err
}

func TestPlanProgress(t *testing.T) {
	ctx := context.Background()
	src, dst := newServer(t), newServer(t)
	for _, b := range []string{"plan-a", "plan-b"} {
		src.MakeBucket(ctx, b)
	}
	src.SetVersioning(ctx, "plan-b", "Enabled")
	for i := 0; i < 25; i++ {
		s := strings.Repeat("x", i)
		src.PutObject(ctx, "plan-a", fmt.Sprintf("k%02d", i), strings.NewReader(s), int64(len(s)), client.PutOptions{})
	}
	src.PutObject(ctx, "plan-b", "v", strings.NewReader("1"), 1, client.PutOptions{})
	src.PutObject(ctx, "plan-b", "v", strings.NewReader("2"), 1, client.PutOptions{})
	var got []PlanProgress
	_, err := MakePlan(ctx, src, dst, PlanOptions{Progress: func(p PlanProgress) { got = append(got, p) }, ProgressInterval: time.Nanosecond})
	if err != nil {
		t.Fatal(err)
	}
	phases := map[string][]string{}
	var done []PlanProgress
	for _, p := range got {
		phases[p.Bucket] = append(phases[p.Bucket], p.Phase)
		if p.Phase == PhaseDone {
			done = append(done, p)
		}
		if p.Buckets != 2 {
			t.Errorf("progress %+v", p)
		}
	}
	if len(done) != 2 || done[0].Bucket != "plan-a" || done[0].Index != 1 || done[0].Objects != 25 || done[0].Bytes != 300 ||
		done[1].Bucket != "plan-b" || done[1].Index != 2 || done[1].Objects != 1 {
		t.Fatalf("done reports %+v", done)
	}
	if p := phases["plan-a"]; p[0] != PhaseObjects || p[len(p)-1] != PhaseDone {
		t.Errorf("phases of a: %v", p)
	}
	if !strings.Contains(strings.Join(phases["plan-b"], ","), PhaseVersions) {
		t.Errorf("phases of b: %v", phases["plan-b"])
	}
	// --max-objects: the counts become lower bounds.
	p, err := MakePlan(ctx, src, dst, PlanOptions{MaxObjects: 1})
	if err != nil {
		t.Fatal(err)
	}
	// Listings come in pages of 1000: these small buckets fit in the first
	// page, so they are counted completely and not marked truncated.
	for _, b := range p.Buckets {
		if b.Truncated || (b.Name == "plan-a" && b.Objects != 25) {
			t.Errorf("plan with --max-objects %+v", b)
		}
	}
}

// TestMigrateShardedResume interrupts a run split by prefix, resumes it from
// the saved state, then syncs with --remove.
func TestMigrateShardedResume(t *testing.T) {
	ctx := context.Background()
	src, dst := newServer(t), newServer(t)
	src.MakeBucket(ctx, "big")
	var keys []string
	for p := 0; p < 3; p++ {
		for i := 0; i < 150; i++ {
			keys = append(keys, fmt.Sprintf("p%d/%03d", p, i))
		}
	}
	for i := 0; i < 20; i++ {
		keys = append(keys, fmt.Sprintf("top-%02d", i))
	}
	keys = append(keys, "p1-sibling", "p1/x/deeper")
	for _, k := range keys {
		if _, err := src.PutObject(ctx, "big", k, strings.NewReader(k), int64(len(k)), client.PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	state := filepath.Join(t.TempDir(), "state.json")
	o := RunOptions{Parallel: 3, Workers: 3, StateFile: state}

	// Stop after about a third of the objects.
	cctx, cancel := context.WithCancel(ctx)
	var copied int
	var mu sync.Mutex
	first, err := Run(cctx, src, dst, o, func(e Event) {
		mu.Lock()
		defer mu.Unlock()
		if e.Type == EventCopied {
			if copied++; copied == 150 {
				cancel()
			}
		}
	})
	cancel()
	if err == nil {
		t.Fatalf("interrupted run finished: %+v", first)
	}
	if _, err := os.Stat(state); err != nil {
		t.Fatalf("no state saved: %v", err)
	}

	second, err := Run(ctx, src, dst, o, nil)
	t.Logf("first %+v; second %+v", first, second)
	if err != nil || !second.Resumed || second.Failed != 0 {
		t.Fatalf("resumed run: %v %+v", err, second)
	}
	// The resumed run starts after the saved positions: it neither copies
	// nor even compares most of what the first run did.
	if second.Copied+second.Skipped >= int64(len(keys)) {
		t.Errorf("resumed run looked at %d keys of %d", second.Copied+second.Skipped, len(keys))
	}
	got := map[string]bool{}
	dst.List(ctx, "big", "", "", func(pg client.ListPage) error {
		for _, o := range pg.Objects {
			got[o.Key] = true
		}
		return nil
	})
	for _, k := range keys {
		if !got[k] {
			t.Errorf("missing %s", k)
		}
	}
	if len(got) != len(keys) {
		t.Errorf("target has %d keys, want %d", len(got), len(keys))
	}

	// The finished state starts a new run: everything is compared again.
	third, err := Run(ctx, src, dst, o, nil)
	if err != nil || third.Resumed || third.Skipped != int64(len(keys)) || third.Copied != 0 {
		t.Fatalf("third run: %v %+v", err, third)
	}

	// sync --remove removes keys that are only on the target, in every
	// shard, including prefixes the source does not have.
	for _, k := range []string{"p0/zzz", "p2/000a", "onlytarget/a", "top-99"} {
		dst.PutObject(ctx, "big", k, strings.NewReader("x"), 1, client.PutOptions{})
	}
	src.PutObject(ctx, "big", "p0/000", strings.NewReader("changed!"), 8, client.PutOptions{})
	sum, err := Run(ctx, src, dst, RunOptions{Parallel: 4, Workers: 2, Remove: true}, nil)
	if err != nil || sum.Removed != 4 || sum.Copied != 1 {
		t.Fatalf("sync: %v %+v", err, sum)
	}
}
