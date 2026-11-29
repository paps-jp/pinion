// SPDX-License-Identifier: MIT OR Apache-2.0

package overlay_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"

	"github.com/paps-jp/pinion/internal/minioformat/minioformattest"
	"github.com/paps-jp/pinion/internal/server"
)

const ak, sk = "takeover-root", "takeover-secret-key"

type env struct {
	t       *testing.T
	lower   []string
	upper   string
	c       *s3.Client
	inst    *server.Instance
	closeFn func()
}

func (e *env) start() {
	e.t.Helper()
	inst, err := server.New(context.Background(), server.Config{
		Drives: []string{e.upper}, MinIOTakeover: e.lower, RootUser: ak, RootPassword: sk,
		Region: "us-east-1", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		e.t.Fatal(err)
	}
	ts := httptest.NewServer(inst.Handler)
	e.inst = inst
	e.closeFn = func() { ts.Close(); inst.Close() }
	e.c = s3.New(s3.Options{Region: "us-east-1", BaseEndpoint: aws.String(ts.URL), UsePathStyle: true,
		Credentials: credentials.NewStaticCredentialsProvider(ak, sk, "")})
}

func newEnv(t *testing.T, capture string) (*env, []minioformattest.Object) {
	dir := filepath.Join(minioformattest.Dir(t), capture)
	e := &env{t: t, lower: minioformattest.Drives(t, dir), upper: t.TempDir()}
	e.start()
	t.Cleanup(func() { e.closeFn() })
	return e, minioformattest.Manifest(t, dir)
}

// snapshot hashes every file of the MinIO drives (to prove they stay
// untouched).
func snapshot(t *testing.T, drives []string) map[string]string {
	out := map[string]string{}
	for _, d := range drives {
		filepath.WalkDir(d, func(p string, de fs.DirEntry, err error) error {
			if err != nil || de.IsDir() {
				return err
			}
			b, _ := os.ReadFile(p)
			s := sha256.Sum256(b)
			out[p] = hex.EncodeToString(s[:])
			return nil
		})
	}
	return out
}

func code(err error) string {
	var ae smithy.APIError
	if errors.As(err, &ae) {
		return ae.ErrorCode()
	}
	return ""
}

func get(t *testing.T, c *s3.Client, bucket, key, vid string) ([]byte, *s3.GetObjectOutput) {
	t.Helper()
	in := &s3.GetObjectInput{Bucket: &bucket, Key: &key}
	if vid != "" {
		in.VersionId = &vid
	}
	out, err := c.GetObject(context.Background(), in)
	if err != nil {
		t.Fatalf("get %s/%s %s: %v", bucket, key, vid, err)
	}
	b, err := io.ReadAll(out.Body)
	out.Body.Close()
	if err != nil {
		t.Fatalf("read %s/%s: %v", bucket, key, err)
	}
	return b, out
}

func keys(t *testing.T, c *s3.Client, bucket, prefix, delim string) (objs, prefixes []string) {
	t.Helper()
	p := s3.NewListObjectsV2Paginator(c, &s3.ListObjectsV2Input{Bucket: &bucket, Prefix: &prefix, Delimiter: &delim, MaxKeys: aws.Int32(7)})
	for p.HasMorePages() {
		pg, err := p.NextPage(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range pg.Contents {
			objs = append(objs, aws.ToString(o.Key))
		}
		for _, cp := range pg.CommonPrefixes {
			prefixes = append(prefixes, aws.ToString(cp.Prefix))
		}
	}
	return objs, prefixes
}

// TestTakeoverReads serves each capture in place and checks every version
// the manifest records (content, ETag, metadata, dates) and the listings.
func TestTakeoverReads(t *testing.T) {
	for _, capture := range []string{"obs1", "obs4", "obs8"} {
		t.Run(capture, func(t *testing.T) {
			e, manifest := newEnv(t, capture)
			before := snapshot(t, e.lower)
			want := map[string][]string{}
			for _, o := range manifest {
				if o.DeleteMarker {
					continue
				}
				vid := o.VersionID
				if vid == "" {
					vid = "null"
				}
				b, out := get(t, e.c, o.Bucket, o.Key, vid)
				sum := sha256.Sum256(b)
				if hex.EncodeToString(sum[:]) != o.SHA256 || aws.ToString(out.ETag) != o.ETag || aws.ToString(out.ContentType) != o.ContentType {
					t.Errorf("%s/%s %s: content %x etag %s type %s", o.Bucket, o.Key, vid, sum, aws.ToString(out.ETag), aws.ToString(out.ContentType))
				}
				lm, _ := time.Parse("2006-01-02T15:04:05.000000000Z", o.LastModified)
				if d := out.LastModified.Sub(lm); d > time.Second || d < -time.Second {
					t.Errorf("%s/%s: last modified %s, want %s", o.Bucket, o.Key, out.LastModified, lm)
				}
				for k, v := range o.Metadata {
					if out.Metadata[strings.ToLower(k)] != v {
						t.Errorf("%s/%s: metadata %s", o.Bucket, o.Key, k)
					}
				}
				if o.IsLatest {
					want[o.Bucket] = append(want[o.Bucket], o.Key)
				}
			}
			for _, b := range []string{"obs", "obslock"} {
				got, _ := keys(t, e.c, b, "", "")
				w := want[b]
				sort.Strings(w)
				if strings.Join(got, "|") != strings.Join(w, "|") {
					t.Errorf("%s listing\n got %q\nwant %q", b, got, w)
				}
			}
			_, prefixes := keys(t, e.c, "obs", "", "/")
			if strings.Join(prefixes, " ") != "dir/ order/ sort/ 日本語/" {
				t.Errorf("prefixes %q", prefixes)
			}
			if got, _ := keys(t, e.c, "obsv", "", ""); strings.Join(got, ",") != "doc" { // "gone" ends with a delete marker
				t.Errorf("obsv listing %q", got)
			}
			vs, err := e.c.ListObjectVersions(context.Background(), &s3.ListObjectVersionsInput{Bucket: aws.String("obsv")})
			if err != nil || len(vs.Versions) != 4 || len(vs.DeleteMarkers) != 2 {
				t.Errorf("obsv versions %d markers %d: %v", len(vs.Versions), len(vs.DeleteMarkers), err)
			}
			if after := snapshot(t, e.lower); len(after) != len(before) {
				t.Errorf("MinIO files changed")
			}
		})
	}
}

// TestTakeoverWrites changes MinIO objects through Pinion and checks the
// result, its persistence across a restart, and that MinIO's files stay
// untouched.
func TestTakeoverWrites(t *testing.T) {
	ctx := context.Background()
	e, manifest := newEnv(t, "obs4")
	before := snapshot(t, e.lower)
	c := e.c
	put := func(bucket, key, body string) *s3.PutObjectOutput {
		t.Helper()
		out, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: &bucket, Key: &key, Body: strings.NewReader(body)})
		if err != nil {
			t.Fatalf("put %s/%s: %v", bucket, key, err)
		}
		return out
	}

	// Unversioned bucket: overwrite, delete, create.
	put("obs", "small.txt", "overwritten\n")
	if b, _ := get(t, c, "obs", "small.txt", ""); string(b) != "overwritten\n" {
		t.Fatalf("overwrite: %q", b)
	}
	if _, err := c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String("obs"), Key: aws.String("empty")}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("obs"), Key: aws.String("empty")}); err == nil {
		t.Fatal("deleted MinIO object still visible")
	}
	put("obs", "ec-unit-00-new", "between ec-unit-0 and ec-unit-1")
	// Tags on a MinIO object copy it up unchanged.
	_, large := get(t, c, "obs", "large-3m", "")
	if _, err := c.PutObjectTagging(ctx, &s3.PutObjectTaggingInput{Bucket: aws.String("obs"), Key: aws.String("large-3m"),
		Tagging: &types.Tagging{TagSet: []types.Tag{{Key: aws.String("k"), Value: aws.String("v")}}}}); err != nil {
		t.Fatal(err)
	}
	b, out := get(t, c, "obs", "large-3m", "")
	sum := sha256.Sum256(b)
	var wantSum string
	for _, o := range manifest {
		if o.Bucket == "obs" && o.Key == "large-3m" {
			wantSum = o.SHA256
		}
	}
	if hex.EncodeToString(sum[:]) != wantSum || aws.ToString(out.ETag) != aws.ToString(large.ETag) || !out.LastModified.Equal(*large.LastModified) {
		t.Fatalf("copy-up changed the object: etag %s/%s mtime %s/%s", aws.ToString(out.ETag), aws.ToString(large.ETag), out.LastModified, large.LastModified)
	}
	// A multipart upload replaces a MinIO object.
	mp, err := c.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: aws.String("obs"), Key: aws.String("multipart")})
	if err != nil {
		t.Fatal(err)
	}
	part, err := c.UploadPart(ctx, &s3.UploadPartInput{Bucket: aws.String("obs"), Key: aws.String("multipart"), UploadId: mp.UploadId,
		PartNumber: aws.Int32(1), Body: bytes.NewReader([]byte("one part"))})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: aws.String("obs"), Key: aws.String("multipart"), UploadId: mp.UploadId,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: []types.CompletedPart{{PartNumber: aws.Int32(1), ETag: part.ETag}}}}); err != nil {
		t.Fatal(err)
	}
	// Conditional write against a MinIO object.
	if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("obs"), Key: aws.String("medium-200k"), Body: strings.NewReader("x"),
		IfNoneMatch: aws.String("*")}); code(err) != "PreconditionFailed" {
		t.Fatalf("If-None-Match on a MinIO object: %v", err)
	}

	// Versioned bucket: a new version on top of MinIO's history.
	vs0, _ := c.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: aws.String("obsv"), Prefix: aws.String("doc")})
	put("obsv", "doc", "fourth\n")
	vs1, _ := c.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: aws.String("obsv"), Prefix: aws.String("doc")})
	if len(vs1.Versions) != len(vs0.Versions)+1 {
		t.Fatalf("versions %d -> %d", len(vs0.Versions), len(vs1.Versions))
	}
	oldest := vs0.Versions[len(vs0.Versions)-1]
	if b, _ := get(t, c, "obsv", "doc", aws.ToString(oldest.VersionId)); string(b) != "v1\n" {
		t.Fatalf("old MinIO version after a new one: %q", b)
	}
	if _, err := c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String("obsv"), Key: aws.String("doc"), VersionId: oldest.VersionId}); err != nil {
		t.Fatal(err)
	}
	vs2, _ := c.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: aws.String("obsv"), Prefix: aws.String("doc")})
	if len(vs2.Versions) != len(vs1.Versions)-1 {
		t.Fatalf("delete one version: %d -> %d", len(vs1.Versions), len(vs2.Versions))
	}
	// Object Lock of a MinIO version still protects it.
	lv, _ := c.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: aws.String("obslock")})
	if _, err := c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String("obslock"), Key: aws.String("locked.txt"),
		VersionId: lv.Versions[0].VersionId}); err == nil {
		t.Fatal("deleted a version under legal hold")
	}

	check := func(stage string) {
		t.Helper()
		got, _ := keys(t, c, "obs", "ec-", "")
		if strings.Join(got, " ") != "ec-ones-1m ec-unit-0 ec-unit-00-new ec-unit-1" {
			t.Errorf("%s: listing %q", stage, got)
		}
		all, _ := keys(t, c, "obs", "", "")
		for _, k := range all {
			if k == "empty" {
				t.Errorf("%s: deleted key listed", stage)
			}
		}
		if b, _ := get(t, c, "obs", "multipart", ""); string(b) != "one part" {
			t.Errorf("%s: multipart %q", stage, b)
		}
		tg, err := c.GetObjectTagging(ctx, &s3.GetObjectTaggingInput{Bucket: aws.String("obs"), Key: aws.String("large-3m")})
		if err != nil || len(tg.TagSet) != 1 {
			t.Errorf("%s: tags %v %v", stage, tg, err)
		}
	}
	check("running")
	e.closeFn()
	e.start()
	c = e.c
	check("after restart")

	after := snapshot(t, e.lower)
	if len(after) != len(before) {
		t.Fatalf("MinIO files: %d -> %d", len(before), len(after))
	}
	for p, h := range before {
		if after[p] != h {
			t.Fatalf("MinIO file changed: %s", p)
		}
	}
}

// TestTakeoverBuckets: buckets come with their MinIO settings; a deleted
// bucket does not come back on restart.
func TestTakeoverBuckets(t *testing.T) {
	ctx := context.Background()
	e, _ := newEnv(t, "obs4")
	c := e.c
	ver, err := c.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: aws.String("obsv")})
	if err != nil || ver.Status != types.BucketVersioningStatusEnabled {
		t.Fatalf("versioning %v %v", ver, err)
	}
	pol, err := c.GetBucketPolicy(ctx, &s3.GetBucketPolicyInput{Bucket: aws.String("obs")})
	if err != nil || !strings.Contains(aws.ToString(pol.Policy), "obs/dir/*") {
		t.Fatalf("policy %v", err)
	}
	if _, err := c.DeleteBucket(ctx, &s3.DeleteBucketInput{Bucket: aws.String("obs")}); code(err) != "BucketNotEmpty" {
		t.Fatalf("delete non-empty: %v", err)
	}
	// Empty a bucket made only of MinIO objects, then delete it.
	lv, _ := c.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: aws.String("obsv")})
	for _, v := range lv.Versions {
		c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String("obsv"), Key: v.Key, VersionId: v.VersionId})
	}
	for _, m := range lv.DeleteMarkers {
		c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String("obsv"), Key: m.Key, VersionId: m.VersionId})
	}
	if _, err := c.DeleteBucket(ctx, &s3.DeleteBucketInput{Bucket: aws.String("obsv")}); err != nil {
		t.Fatalf("delete emptied bucket: %v", err)
	}
	e.closeFn()
	e.start()
	out, err := e.c.ListBuckets(ctx, &s3.ListBucketsInput{})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, b := range out.Buckets {
		names = append(names, aws.ToString(b.Name))
	}
	if strings.Join(names, ",") != "obs,obslock" {
		t.Fatalf("buckets after restart %v", names)
	}
}

// TestTakeoverLifecycle: the lifecycle scan of a takeover expires
// noncurrent versions of the keys Pinion holds and leaves MinIO's alone.
func TestTakeoverLifecycle(t *testing.T) {
	ctx := context.Background()
	e, _ := newEnv(t, "obs4")
	c := e.c
	if _, err := c.PutBucketLifecycleConfiguration(ctx, &s3.PutBucketLifecycleConfigurationInput{Bucket: aws.String("obsv"),
		LifecycleConfiguration: &types.BucketLifecycleConfiguration{Rules: []types.LifecycleRule{{
			ID: aws.String("noncurrent"), Status: types.ExpirationStatusEnabled, Filter: &types.LifecycleRuleFilter{Prefix: aws.String("")},
			NoncurrentVersionExpiration: &types.NoncurrentVersionExpiration{NoncurrentDays: aws.Int32(1)},
		}}}}); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"one", "two", "three"} {
		if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("obsv"), Key: aws.String("new"), Body: strings.NewReader(body)}); err != nil {
			t.Fatal(err)
		}
	}
	count := func(key string) int {
		out, err := c.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: aws.String("obsv"), Prefix: aws.String(key)})
		if err != nil {
			t.Fatal(err)
		}
		return len(out.Versions) + len(out.DeleteMarkers)
	}
	docBefore := count("doc")
	st := e.inst.Scanner.ScanOnce(ctx, time.Now().Add(72*time.Hour))
	if st.ExpiredNoncurrent != 2 {
		t.Fatalf("expired %d noncurrent versions, want 2 (stats %+v)", st.ExpiredNoncurrent, st)
	}
	if n := count("new"); n != 1 {
		t.Errorf("new has %d versions after the scan", n)
	}
	if n := count("doc"); n != docBefore {
		t.Errorf("MinIO key doc: %d versions, want %d untouched", n, docBefore)
	}
}
