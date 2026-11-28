// SPDX-License-Identifier: MIT OR Apache-2.0

package s3_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	minio "github.com/minio/minio-go/v7"
)

func body(t *testing.T, c *s3.Client, bucket, key, vid string) string {
	t.Helper()
	in := &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)}
	if vid != "" {
		in.VersionId = aws.String(vid)
	}
	out, err := c.GetObject(context.Background(), in)
	if err != nil {
		t.Fatalf("get %s@%s: %v", key, vid, err)
	}
	defer out.Body.Close()
	b, _ := io.ReadAll(out.Body)
	return string(b)
}

func httpStatus(err error) int {
	var re *smithyhttp.ResponseError
	if errors.As(err, &re) {
		return re.HTTPStatusCode()
	}
	return 0
}

func TestVersioningLifecycleOfAKey(t *testing.T) {
	ts := startServer(t)
	c := awsClient(t, ts.URL)
	ctx := context.Background()
	b := aws.String("ver")
	c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: b})
	put := func(key, data string) string {
		t.Helper()
		out, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String(key), Body: strings.NewReader(data)})
		if err != nil {
			t.Fatal(err)
		}
		return aws.ToString(out.VersionId)
	}
	if vid := put("k", "v0-before-versioning"); vid != "" {
		t.Fatalf("unversioned PUT returned version %q", vid)
	}
	gv, _ := c.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: b})
	if gv.Status != "" {
		t.Fatalf("initial status %q", gv.Status)
	}
	if _, err := c.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{Bucket: b,
		VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled}}); err != nil {
		t.Fatal(err)
	}
	gv, _ = c.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: b})
	if gv.Status != types.BucketVersioningStatusEnabled {
		t.Fatalf("status %q", gv.Status)
	}
	v1 := put("k", "v1")
	v2 := put("k", "v2")
	if v1 == "" || v2 == "" || v1 == v2 {
		t.Fatalf("version ids %q %q", v1, v2)
	}
	if got := body(t, c, "ver", "k", ""); got != "v2" {
		t.Fatalf("latest = %q", got)
	}
	if got := body(t, c, "ver", "k", v1); got != "v1" {
		t.Fatalf("v1 = %q", got)
	}
	if got := body(t, c, "ver", "k", "null"); got != "v0-before-versioning" {
		t.Fatalf("null version = %q", got)
	}
	lv, err := c.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: b})
	if err != nil || len(lv.Versions) != 3 || aws.ToString(lv.Versions[0].VersionId) != v2 || !aws.ToBool(lv.Versions[0].IsLatest) ||
		aws.ToString(lv.Versions[2].VersionId) != "null" {
		t.Fatalf("ListObjectVersions: %v %+v", err, lv)
	}

	// Delete without version ID creates a delete marker.
	del, err := c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: b, Key: aws.String("k")})
	if err != nil || !aws.ToBool(del.DeleteMarker) || aws.ToString(del.VersionId) == "" {
		t.Fatalf("delete: %v %+v", err, del)
	}
	dm := aws.ToString(del.VersionId)
	if _, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: b, Key: aws.String("k")}); apiCode(err) != "NoSuchKey" {
		t.Fatalf("get after delete: %v", err)
	}
	if _, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: b, Key: aws.String("k"), VersionId: aws.String(dm)}); httpStatus(err) != http.StatusMethodNotAllowed {
		t.Fatalf("get delete marker by id: %v", err)
	}
	lo, _ := c.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: b})
	if len(lo.Contents) != 0 {
		t.Fatalf("ListObjects shows a deleted key: %+v", lo.Contents)
	}
	lv, _ = c.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: b})
	if len(lv.DeleteMarkers) != 1 || !aws.ToBool(lv.DeleteMarkers[0].IsLatest) || len(lv.Versions) != 3 {
		t.Fatalf("versions after delete: %+v", lv)
	}
	if _, err := c.DeleteBucket(ctx, &s3.DeleteBucketInput{Bucket: b}); apiCode(err) != "BucketNotEmpty" {
		t.Fatalf("bucket with versions must not be deletable: %v", err)
	}
	// Removing the delete marker restores the object.
	if _, err := c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: b, Key: aws.String("k"), VersionId: aws.String(dm)}); err != nil {
		t.Fatal(err)
	}
	if got := body(t, c, "ver", "k", ""); got != "v2" {
		t.Fatalf("after removing marker = %q", got)
	}
	// Permanently delete v2: v1 becomes latest.
	if _, err := c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: b, Key: aws.String("k"), VersionId: aws.String(v2)}); err != nil {
		t.Fatal(err)
	}
	if got := body(t, c, "ver", "k", ""); got != "v1" {
		t.Fatalf("after deleting v2 = %q", got)
	}
	if _, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: b, Key: aws.String("k"), VersionId: aws.String(v2)}); apiCode(err) != "NoSuchVersion" {
		t.Fatalf("deleted version: %v", err)
	}
	// Copy from an old version.
	cp, err := c.CopyObject(ctx, &s3.CopyObjectInput{Bucket: b, Key: aws.String("copy"), CopySource: aws.String("ver/k?versionId=null")})
	if err != nil || aws.ToString(cp.CopySourceVersionId) != "null" {
		t.Fatalf("copy from version: %v %+v", err, cp)
	}
	if got := body(t, c, "ver", "copy", ""); got != "v0-before-versioning" {
		t.Fatalf("copied = %q", got)
	}
	// Restore an old version over the latest (same key, explicit version).
	if _, err := c.CopyObject(ctx, &s3.CopyObjectInput{Bucket: b, Key: aws.String("k"), CopySource: aws.String("ver/k?versionId=null")}); err != nil {
		t.Fatalf("restore by copy: %v", err)
	}
	if got := body(t, c, "ver", "k", ""); got != "v0-before-versioning" {
		t.Fatalf("restored = %q", got)
	}

	// Suspended: PUT replaces the null version.
	c.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{Bucket: b,
		VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusSuspended}})
	n1 := put("s", "s1")
	n2 := put("s", "s2")
	if n1 != "null" || n2 != "null" {
		t.Fatalf("suspended version ids %q %q", n1, n2)
	}
	lv, _ = c.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: b, Prefix: aws.String("s")})
	if len(lv.Versions) != 1 {
		t.Fatalf("suspended bucket kept %d null versions", len(lv.Versions))
	}
	// Status cannot go back to unversioned.
	if _, err := c.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{Bucket: b,
		VersioningConfiguration: &types.VersioningConfiguration{}}); apiCode(err) != "MalformedXML" {
		t.Fatalf("empty status: %v", err)
	}
}

func TestVersionListingPagination(t *testing.T) {
	ts := startServer(t)
	c := awsClient(t, ts.URL)
	ctx := context.Background()
	b := aws.String("verpage")
	c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: b})
	c.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{Bucket: b,
		VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled}})
	want := 0
	for _, k := range []string{"a", "b", "c"} {
		for i := 0; i < 3; i++ {
			c.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String(k), Body: strings.NewReader(k)})
			want++
		}
	}
	c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: b, Key: aws.String("b")})
	want++
	seen := map[string]bool{}
	in := &s3.ListObjectVersionsInput{Bucket: b, MaxKeys: aws.Int32(2)}
	pages := 0
	for {
		out, err := c.ListObjectVersions(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		for _, v := range out.Versions {
			id := aws.ToString(v.Key) + "@" + aws.ToString(v.VersionId)
			if seen[id] {
				t.Fatalf("duplicate %s", id)
			}
			seen[id] = true
		}
		for _, d := range out.DeleteMarkers {
			seen[aws.ToString(d.Key)+"@"+aws.ToString(d.VersionId)] = true
		}
		if !aws.ToBool(out.IsTruncated) {
			break
		}
		in.KeyMarker, in.VersionIdMarker = out.NextKeyMarker, out.NextVersionIdMarker
	}
	if len(seen) != want || pages < 5 {
		t.Fatalf("paged versions: %d of %d in %d pages", len(seen), want, pages)
	}
	// DeleteObjects with version IDs removes them permanently.
	lv, _ := c.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: b, Prefix: aws.String("a")})
	var ids []types.ObjectIdentifier
	for _, v := range lv.Versions {
		ids = append(ids, types.ObjectIdentifier{Key: v.Key, VersionId: v.VersionId})
	}
	if _, err := c.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: b, Delete: &types.Delete{Objects: ids}}); err != nil {
		t.Fatal(err)
	}
	lv, _ = c.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: b, Prefix: aws.String("a")})
	if len(lv.Versions) != 0 {
		t.Fatalf("versions left: %d", len(lv.Versions))
	}
}

func TestVersioningWithMinioGo(t *testing.T) {
	ts := startServer(t)
	mc := minioClient(t, ts.URL)
	ctx := context.Background()
	mc.MakeBucket(ctx, "mcver", minio.MakeBucketOptions{})
	if err := mc.EnableVersioning(ctx, "mcver"); err != nil {
		t.Fatal(err)
	}
	var vids []string
	for _, s := range []string{"one", "two"} {
		info, err := mc.PutObject(ctx, "mcver", "obj", strings.NewReader(s), int64(len(s)), minio.PutObjectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		vids = append(vids, info.VersionID)
	}
	n := 0
	for o := range mc.ListObjects(ctx, "mcver", minio.ListObjectsOptions{WithVersions: true, Recursive: true}) {
		if o.Err != nil {
			t.Fatal(o.Err)
		}
		n++
	}
	if n != 2 {
		t.Fatalf("minio-go saw %d versions", n)
	}
	obj, err := mc.GetObject(ctx, "mcver", "obj", minio.GetObjectOptions{VersionID: vids[0]})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(obj)
	obj.Close()
	if string(b) != "one" {
		t.Fatalf("old version %q", b)
	}
	if err := mc.RemoveObject(ctx, "mcver", "obj", minio.RemoveObjectOptions{VersionID: vids[1]}); err != nil {
		t.Fatal(err)
	}
}
