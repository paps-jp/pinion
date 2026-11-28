// SPDX-License-Identifier: MIT OR Apache-2.0

//go:build e2e

// End-to-end migration test against a real MinIO server (black-box: only
// the S3 API is used). Run with:
//
//	PINION_E2E_MINIO_URL=http://127.0.0.1:9000 PINION_E2E_MINIO_USER=minioadmin \
//	PINION_E2E_MINIO_PASSWORD=minioadmin go test -tags e2e -run MinIO -v ./internal/migrate/
//
// or, to keep the secret out of the command line, register an alias first
// (`pinion alias set minio URL ACCESS_KEY SECRET_KEY`) and run with
// PINION_E2E_MINIO_ALIAS=minio.
//
// The test only touches two new buckets named "pinion-e2e-<random>-*",
// which it creates and deletes; it never reads or changes other buckets.
package migrate

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	minio "github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/minio/minio-go/v7/pkg/lifecycle"

	"github.com/paps-jp/pinion/internal/client"
)

// e2eSource resolves the MinIO endpoint from an alias or from variables.
func e2eSource(t *testing.T) (endpoint, user, pass string) {
	if alias := os.Getenv("PINION_E2E_MINIO_ALIAS"); alias != "" {
		dir := os.Getenv("PINION_CONFIG_DIR")
		if dir == "" {
			home, _ := os.UserHomeDir()
			dir = filepath.Join(home, ".pinion")
		}
		raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
		if err != nil {
			t.Fatalf("read pinion config: %v", err)
		}
		var cf struct {
			Aliases map[string]struct{ URL, AccessKey, SecretKey string }
		}
		if err := json.Unmarshal(raw, &cf); err != nil {
			t.Fatal(err)
		}
		a, ok := cf.Aliases[alias]
		if !ok {
			t.Fatalf("alias %q not found in %s", alias, dir)
		}
		return a.URL, a.AccessKey, a.SecretKey
	}
	endpoint = os.Getenv("PINION_E2E_MINIO_URL")
	if endpoint == "" {
		t.Skip("set PINION_E2E_MINIO_ALIAS or PINION_E2E_MINIO_URL")
	}
	return endpoint, os.Getenv("PINION_E2E_MINIO_USER"), os.Getenv("PINION_E2E_MINIO_PASSWORD")
}

func TestMigrateFromRealMinIO(t *testing.T) {
	endpoint, user, pass := e2eSource(t)
	ctx := context.Background()
	u, err := url.Parse(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	mc, err := minio.New(u.Host, &minio.Options{Creds: credentials.NewStaticV4(user, pass, ""), Secure: u.Scheme == "https"})
	if err != nil {
		t.Fatal(err)
	}
	src, err := client.New(endpoint, user, pass, "")
	if err != nil {
		t.Fatal(err)
	}
	dst := newServer(t)

	var rnd [3]byte
	rand.Read(rnd[:])
	prefix := "pinion-e2e-" + hex.EncodeToString(rnd[:])
	plain, versioned := prefix+"-plain", prefix+"-versioned"
	t.Logf("test buckets on MinIO: %s, %s (deleted at the end)", plain, versioned)
	for _, b := range []string{plain, versioned} {
		if ok, _ := mc.BucketExists(ctx, b); ok {
			t.Fatalf("bucket %s already exists; refusing to touch it", b)
		}
	}
	t.Cleanup(func() {
		for _, b := range []string{plain, versioned} {
			for o := range mc.ListObjects(ctx, b, minio.ListObjectsOptions{Recursive: true, WithVersions: true}) {
				if o.Err == nil {
					mc.RemoveObject(ctx, b, o.Key, minio.RemoveObjectOptions{VersionID: o.VersionID})
				}
			}
			if err := mc.RemoveBucket(ctx, b); err != nil {
				t.Logf("cleanup: could not remove %s: %v (remove it manually)", b, err)
			}
		}
	})

	// --- seed MinIO ---
	if err := mc.MakeBucket(ctx, plain, minio.MakeBucketOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := mc.MakeBucket(ctx, versioned, minio.MakeBucketOptions{}); err != nil {
		t.Fatal(err)
	}
	want := map[string][]byte{}
	put := func(b, k string, data []byte, o minio.PutObjectOptions) {
		t.Helper()
		if _, err := mc.PutObject(ctx, b, k, bytes.NewReader(data), int64(len(data)), o); err != nil {
			t.Fatalf("seed %s/%s: %v", b, k, err)
		}
		want[b+"/"+k] = data
	}
	big := make([]byte, 17<<20)
	rand.Read(big)
	put(plain, "photos/a.jpg", []byte("jpeg"), minio.PutObjectOptions{ContentType: "image/jpeg",
		UserMetadata: map[string]string{"camera": "x100"}, UserTags: map[string]string{"album": "trip"}, CacheControl: "max-age=60"})
	put(plain, "日本語/スペース あり.txt", []byte("unicode"), minio.PutObjectOptions{})
	put(plain, "empty", nil, minio.PutObjectOptions{})
	put(plain, "big.bin", big, minio.PutObjectOptions{PartSize: 5 << 20}) // multipart on MinIO
	if err := mc.SetBucketPolicy(ctx, plain, `{"Version":"2012-10-17","Statement":[{"Effect":"Deny","Principal":{"AWS":["*"]},"Action":["s3:DeleteObject"],"Resource":["arn:aws:s3:::`+plain+`/protected/*"]}]}`); err != nil {
		t.Fatalf("policy: %v", err)
	}
	lc := lifecycle.NewConfiguration()
	lc.Rules = []lifecycle.Rule{{ID: "expire", Status: "Enabled", RuleFilter: lifecycle.Filter{Prefix: "tmp/"}, Expiration: lifecycle.Expiration{Days: 7}}}
	if err := mc.SetBucketLifecycle(ctx, plain, lc); err != nil {
		t.Fatalf("lifecycle: %v", err)
	}
	if err := mc.EnableVersioning(ctx, versioned); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"v1", "v2", "v3-latest"} {
		put(versioned, "doc.txt", []byte(v), minio.PutObjectOptions{})
	}
	put(versioned, "gone.txt", []byte("x"), minio.PutObjectOptions{})
	mc.RemoveObject(ctx, versioned, "gone.txt", minio.RemoveObjectOptions{}) // delete marker
	delete(want, versioned+"/gone.txt")

	// --- plan ---
	p, err := MakePlan(ctx, src, dst, PlanOptions{Buckets: []string{plain, versioned}})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("source server header: %q", p.SourceServer)
	feat := map[string]map[string]bool{}
	for _, b := range p.Buckets {
		feat[b.Name] = map[string]bool{}
		for _, f := range b.Features {
			feat[b.Name][f.Name] = true
			t.Logf("plan %s: [%s] %s - %s", b.Name, f.Impact, f.Name, f.Detail)
		}
		t.Logf("plan %s: objects=%d bytes=%d multipart=%d noncurrent=%d deleteMarkers=%d tagged=%d/%d",
			b.Name, b.Objects, b.Bytes, b.MultipartObjects, b.NoncurrentVersions, b.DeleteMarkers, b.SampledTagged, b.Sampled)
		switch b.Name {
		case plain:
			if b.Objects != 4 || b.MultipartObjects != 1 || b.SampledTagged != 1 {
				t.Errorf("plain bucket plan: %+v", b)
			}
		case versioned:
			if b.Objects != 1 || b.NoncurrentVersions != 3 || b.DeleteMarkers != 1 { // doc.txt v1,v2 + gone.txt before its delete marker
				t.Errorf("versioned bucket plan: %+v", b)
			}
		}
	}
	for _, f := range []string{"bucket policy", "lifecycle rules"} {
		if !feat[plain][f] {
			t.Errorf("plan did not detect %q on %s", f, plain)
		}
	}
	if !feat[versioned]["versioning enabled"] {
		t.Errorf("plan did not detect versioning on %s", versioned)
	}

	// --- run ---
	sum, err := Run(ctx, src, dst, RunOptions{Buckets: []string{plain, versioned}}, func(e Event) {
		if e.Type == EventFailed {
			t.Logf("failed: %+v", e)
		}
	})
	t.Logf("run summary: %+v", sum)
	if err != nil || sum.Failed != 0 || sum.Copied != int64(len(want)) || sum.Verified != sum.Copied {
		t.Fatalf("run: %v %+v", err, sum)
	}
	for bk, data := range want {
		b, k, _ := strings.Cut(bk, "/")
		got, info := get(t, dst, b, k)
		if !bytes.Equal(got, data) {
			t.Fatalf("%s: content differs", bk)
		}
		if k == "photos/a.jpg" {
			tg, _ := dst.GetTags(ctx, b, k)
			if info.ContentType != "image/jpeg" || info.Metadata["camera"] != "x100" || info.SysMeta["Cache-Control"] != "max-age=60" || tg["album"] != "trip" {
				t.Fatalf("metadata not preserved: %+v tags=%v", info, tg)
			}
		}
		sumMD5 := md5.Sum(got)
		t.Logf("verified %s (%d bytes, md5 %s)", bk, len(got), hex.EncodeToString(sumMD5[:]))
	}
	// Bucket settings follow the objects.
	for sub, want := range map[string]string{"policy": "protected", "lifecycle": "expire"} {
		body, found, err := dst.BucketSubresource(ctx, plain, sub)
		if err != nil || !found || !strings.Contains(string(body), want) {
			t.Errorf("%s not copied: %v %v %s", sub, found, err, body)
		}
	}
	if sum.Configs != 3 || sum.ConfigErrors != 0 { // policy, lifecycle, versioning of the versioned bucket
		t.Errorf("configs: %+v", sum)
	}
	// --- rerun is a no-op ---
	sum, err = Run(ctx, src, dst, RunOptions{Buckets: []string{plain, versioned}}, nil)
	if err != nil || sum.Copied != 0 || sum.Skipped != int64(len(want)) {
		t.Fatalf("rerun: %v %+v", err, sum)
	}
	// --- full version history into a fresh Pinion ---
	dst2 := newServer(t)
	vs, err := Run(ctx, src, dst2, RunOptions{Buckets: []string{versioned}, Versions: "all"}, nil)
	t.Logf("versions run summary: %+v", vs)
	if err != nil || vs.Failed != 0 {
		t.Fatalf("versions run: %v %+v", err, vs)
	}
	srcH, err := histories(ctx, src, versioned)
	if err != nil {
		t.Fatal(err)
	}
	dstH, _ := histories(ctx, dst2, versioned)
	for k, sv := range srcH {
		if !sameShape(sv, dstH[k]) {
			t.Fatalf("%s: history differs: %+v vs %+v", k, sv, dstH[k])
		}
		for i := range sv {
			if sv[i].DeleteMarker {
				continue
			}
			a, _ := readVersion(t, src, versioned, k, sv[i].VersionID)
			b, _ := readVersion(t, dst2, versioned, k, dstH[k][i].VersionID)
			if a != b {
				t.Fatalf("%s version %d differs", k, i)
			}
		}
		t.Logf("history of %s: %d entries migrated in order", k, len(sv))
	}

	// --- cutover sync ---
	put(plain, "photos/a.jpg", []byte("edited"), minio.PutObjectOptions{})
	mc.RemoveObject(ctx, plain, "empty", minio.RemoveObjectOptions{})
	sum, err = Run(ctx, src, dst, RunOptions{Buckets: []string{plain}, Remove: true}, nil)
	if err != nil || sum.Copied != 1 || sum.Removed != 1 {
		t.Fatalf("sync: %v %+v", err, sum)
	}
	if got, _ := get(t, dst, plain, "photos/a.jpg"); string(got) != "edited" {
		t.Fatalf("sync content %q", got)
	}
}
