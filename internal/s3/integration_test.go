// SPDX-License-Identifier: MIT OR Apache-2.0

package s3_test

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	minio "github.com/minio/minio-go/v7"
	miniocreds "github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/paps-jp/pinion/internal/minioformat/minioformattest"
	"github.com/paps-jp/pinion/internal/server"
)

const (
	testAK = "testaccesskey"
	testSK = "testsecretkey123"
)

// testDrives returns the data directories of a test server: one, or the
// number given by PINION_TEST_DRIVES (CI runs the suite on erasure pools).
func testDrives(t *testing.T) []string {
	n, _ := strconv.Atoi(os.Getenv("PINION_TEST_DRIVES"))
	if n <= 1 {
		return []string{t.TempDir()}
	}
	base := t.TempDir()
	var ds []string
	for i := 0; i < n; i++ {
		ds = append(ds, filepath.Join(base, fmt.Sprintf("d%d", i+1)))
	}
	return ds
}

// testTakeover returns MinIO drives to serve underneath (a captured MinIO
// deployment) when PINION_TEST_TAKEOVER=1, so the suite also runs against a
// MinIO takeover (internal/storage/overlay).
func testTakeover(t *testing.T) []string {
	if os.Getenv("PINION_TEST_TAKEOVER") != "1" {
		return nil
	}
	return minioformattest.Drives(t, filepath.Join(minioformattest.Dir(t), "obs4"))
}

func startServer(t *testing.T) *httptest.Server {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	inst, err := server.New(context.Background(), server.Config{
		Drives: testDrives(t), RootUser: testAK, RootPassword: testSK,
		Region: "us-east-1", Log: log, MinIOTakeover: testTakeover(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(inst.Handler)
	t.Cleanup(ts.Close)
	return ts
}

func awsClient(t *testing.T, url string) *s3.Client {
	return s3.New(s3.Options{
		Region:       "us-east-1",
		BaseEndpoint: aws.String(url),
		UsePathStyle: true,
		Credentials:  credentials.NewStaticCredentialsProvider(testAK, testSK, ""),
	})
}

func minioClient(t *testing.T, url string) *minio.Client {
	c, err := minio.New(strings.TrimPrefix(url, "http://"), &minio.Options{
		Creds: miniocreds.NewStaticV4(testAK, testSK, ""), Secure: false, Region: "us-east-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func apiCode(err error) string {
	var ae smithy.APIError
	if errors.As(err, &ae) {
		return ae.ErrorCode()
	}
	return ""
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

func md5hex(b []byte) string {
	s := md5.Sum(b)
	return hex.EncodeToString(s[:])
}

func TestAWSSDKBasics(t *testing.T) {
	ts := startServer(t)
	c := awsClient(t, ts.URL)
	ctx := context.Background()

	if _, err := c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("bkt")}); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}
	_, err := c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("bkt")})
	if apiCode(err) != "BucketAlreadyOwnedByYou" {
		t.Fatalf("CreateBucket again: %v", err)
	}
	if _, err := c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("Bad_Name")}); apiCode(err) != "InvalidBucketName" {
		t.Fatalf("invalid bucket: %v", err)
	}
	if _, err := c.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String("bkt")}); err != nil {
		t.Fatalf("HeadBucket: %v", err)
	}

	// PutObject: the SDK sends a CRC32 checksum by default (trailer or header).
	body := []byte("hello pinion")
	put, err := c.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String("bkt"), Key: aws.String("dir/hello.txt"), Body: bytes.NewReader(body),
		ContentType: aws.String("text/plain"), Metadata: map[string]string{"color": "blue"},
		CacheControl: aws.String("max-age=60"),
	})
	if err != nil {
		t.Fatalf("PutObject: %v", err)
	}
	if strings.Trim(aws.ToString(put.ETag), `"`) != md5hex(body) {
		t.Fatalf("ETag %s", aws.ToString(put.ETag))
	}

	// Unicode and special characters in keys.
	weird := "日本語/スペース あり+plus%percent?q=1#hash.txt"
	if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("bkt"), Key: aws.String(weird), Body: strings.NewReader("w")}); err != nil {
		t.Fatalf("PutObject weird key: %v", err)
	}

	get, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("bkt"), Key: aws.String("dir/hello.txt"), ChecksumMode: types.ChecksumModeEnabled})
	if err != nil {
		t.Fatalf("GetObject: %v", err)
	}
	got, err := io.ReadAll(get.Body)
	get.Body.Close()
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("GetObject body %q %v", got, err)
	}
	if aws.ToString(get.ContentType) != "text/plain" || get.Metadata["color"] != "blue" || aws.ToString(get.CacheControl) != "max-age=60" {
		t.Fatalf("metadata: %v %v %v", aws.ToString(get.ContentType), get.Metadata, aws.ToString(get.CacheControl))
	}
	if aws.ToString(get.ChecksumCRC32) == "" && aws.ToString(get.ChecksumCRC64NVME) == "" {
		t.Fatalf("expected a checksum in the response, got type=%q", get.ChecksumType)
	}
	t.Logf("stored checksum: crc32=%q crc64nvme=%q type=%q", aws.ToString(get.ChecksumCRC32), aws.ToString(get.ChecksumCRC64NVME), get.ChecksumType)

	// Range
	rg, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("bkt"), Key: aws.String("dir/hello.txt"), Range: aws.String("bytes=6-11")})
	if err != nil {
		t.Fatalf("range GET: %v", err)
	}
	part, _ := io.ReadAll(rg.Body)
	rg.Body.Close()
	if string(part) != "pinion" || aws.ToString(rg.ContentRange) != "bytes 6-11/12" {
		t.Fatalf("range body %q %q", part, aws.ToString(rg.ContentRange))
	}
	if _, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("bkt"), Key: aws.String("dir/hello.txt"), Range: aws.String("bytes=100-")}); apiCode(err) != "InvalidRange" {
		t.Fatalf("invalid range: %v", err)
	}

	// Conditional GET
	if _, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("bkt"), Key: aws.String("dir/hello.txt"), IfMatch: aws.String(`"nope"`)}); apiCode(err) != "PreconditionFailed" {
		t.Fatalf("If-Match: %v", err)
	}

	// HEAD
	head, err := c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("bkt"), Key: aws.String("dir/hello.txt")})
	if err != nil || aws.ToInt64(head.ContentLength) != int64(len(body)) {
		t.Fatalf("HeadObject: %v", err)
	}
	if _, err := c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("bkt"), Key: aws.String("missing")}); err == nil {
		t.Fatal("HeadObject missing: expected error")
	}
	if _, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("bkt"), Key: aws.String("missing")}); apiCode(err) != "NoSuchKey" {
		t.Fatalf("GetObject missing: %v", err)
	}
	if _, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("nobucket"), Key: aws.String("x")}); apiCode(err) != "NoSuchBucket" {
		t.Fatalf("GetObject missing bucket: %v", err)
	}

	// Conditional write
	_, err = c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("bkt"), Key: aws.String("dir/hello.txt"), Body: strings.NewReader("x"), IfNoneMatch: aws.String("*")})
	if apiCode(err) != "PreconditionFailed" {
		t.Fatalf("If-None-Match * on existing: %v", err)
	}
	if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("bkt"), Key: aws.String("new.txt"), Body: strings.NewReader("x"), IfNoneMatch: aws.String("*")}); err != nil {
		t.Fatalf("If-None-Match * on new: %v", err)
	}

	// Copy with metadata directive COPY
	if _, err := c.CopyObject(ctx, &s3.CopyObjectInput{Bucket: aws.String("bkt"), Key: aws.String("copy.txt"), CopySource: aws.String("bkt/dir/hello.txt")}); err != nil {
		t.Fatalf("CopyObject: %v", err)
	}
	cp, err := c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("bkt"), Key: aws.String("copy.txt")})
	if err != nil || cp.Metadata["color"] != "blue" || strings.Trim(aws.ToString(cp.ETag), `"`) != md5hex(body) {
		t.Fatalf("copy metadata: %v %v", err, cp)
	}
	if _, err := c.CopyObject(ctx, &s3.CopyObjectInput{Bucket: aws.String("bkt"), Key: aws.String("copy.txt"), CopySource: aws.String("bkt/copy.txt")}); apiCode(err) != "InvalidRequest" {
		t.Fatalf("self copy: %v", err)
	}

	// Listing with delimiter
	lst, err := c.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String("bkt"), Delimiter: aws.String("/")})
	if err != nil {
		t.Fatalf("ListObjectsV2: %v", err)
	}
	var keys, prefixes []string
	for _, o := range lst.Contents {
		keys = append(keys, aws.ToString(o.Key))
	}
	for _, p := range lst.CommonPrefixes {
		prefixes = append(prefixes, aws.ToString(p.Prefix))
	}
	if strings.Join(keys, ",") != "copy.txt,new.txt" || strings.Join(prefixes, ",") != "dir/,日本語/" {
		t.Fatalf("list: keys=%v prefixes=%v", keys, prefixes)
	}

	// Delete objects in batch (SDK sends a checksum for this request).
	del, err := c.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: aws.String("bkt"), Delete: &types.Delete{
		Objects: []types.ObjectIdentifier{{Key: aws.String("copy.txt")}, {Key: aws.String("new.txt")}, {Key: aws.String("never-existed")}},
	}})
	if err != nil || len(del.Deleted) != 3 || len(del.Errors) != 0 {
		t.Fatalf("DeleteObjects: %v %+v", err, del)
	}
	if _, err := c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String("bkt"), Key: aws.String("dir/hello.txt")}); err != nil {
		t.Fatalf("DeleteObject: %v", err)
	}
	if _, err := c.DeleteBucket(ctx, &s3.DeleteBucketInput{Bucket: aws.String("bkt")}); apiCode(err) != "BucketNotEmpty" {
		t.Fatalf("DeleteBucket non-empty: %v", err)
	}
	if _, err := c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String("bkt"), Key: aws.String(weird)}); err != nil {
		t.Fatalf("DeleteObject weird: %v", err)
	}
	if _, err := c.DeleteBucket(ctx, &s3.DeleteBucketInput{Bucket: aws.String("bkt")}); err != nil {
		t.Fatalf("DeleteBucket: %v", err)
	}
	out, err := c.ListBuckets(ctx, &s3.ListBucketsInput{})
	n := 0
	for _, b := range out.Buckets {
		if !strings.HasPrefix(aws.ToString(b.Name), "obs") { // the MinIO buckets of PINION_TEST_TAKEOVER
			n++
		}
	}
	if err != nil || n != 0 {
		t.Fatalf("ListBuckets: %v %v", err, out)
	}
}

func TestAWSSDKChecksumAlgorithms(t *testing.T) {
	ts := startServer(t)
	c := awsClient(t, ts.URL)
	ctx := context.Background()
	if _, err := c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("sums")}); err != nil {
		t.Fatal(err)
	}
	for _, algo := range []types.ChecksumAlgorithm{types.ChecksumAlgorithmCrc32, types.ChecksumAlgorithmCrc32c,
		types.ChecksumAlgorithmSha1, types.ChecksumAlgorithmSha256, types.ChecksumAlgorithmCrc64nvme} {
		key := "obj-" + string(algo)
		data := randBytes(100 << 10)
		if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("sums"), Key: aws.String(key),
			Body: bytes.NewReader(data), ChecksumAlgorithm: algo}); err != nil {
			t.Fatalf("PutObject %s: %v", algo, err)
		}
		// GetObject validates the response checksum in the SDK.
		g, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("sums"), Key: aws.String(key), ChecksumMode: types.ChecksumModeEnabled})
		if err != nil {
			t.Fatalf("GetObject %s: %v", algo, err)
		}
		b, err := io.ReadAll(g.Body)
		g.Body.Close()
		if err != nil || !bytes.Equal(b, data) {
			t.Fatalf("GetObject %s body mismatch: %v", algo, err)
		}
	}
}

func TestAWSSDKMultipart(t *testing.T) {
	ts := startServer(t)
	c := awsClient(t, ts.URL)
	ctx := context.Background()
	if _, err := c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("mpu-bucket")}); err != nil {
		t.Fatal(err)
	}
	for _, algo := range []types.ChecksumAlgorithm{"", types.ChecksumAlgorithmCrc32, types.ChecksumAlgorithmSha256} {
		t.Run("algo="+string(algo), func(t *testing.T) {
			key := "big-" + string(algo)
			create := &s3.CreateMultipartUploadInput{Bucket: aws.String("mpu-bucket"), Key: aws.String(key), ContentType: aws.String("application/x-test")}
			if algo != "" {
				create.ChecksumAlgorithm = algo
			}
			up, err := c.CreateMultipartUpload(ctx, create)
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			parts := [][]byte{randBytes(5 << 20), randBytes(5 << 20), randBytes(1234)}
			var completed []types.CompletedPart
			var all []byte
			for i, p := range parts {
				in := &s3.UploadPartInput{Bucket: aws.String("mpu-bucket"), Key: aws.String(key), UploadId: up.UploadId,
					PartNumber: aws.Int32(int32(i + 1)), Body: bytes.NewReader(p)}
				if algo != "" {
					in.ChecksumAlgorithm = algo
				}
				res, err := c.UploadPart(ctx, in)
				if err != nil {
					t.Fatalf("UploadPart %d: %v", i+1, err)
				}
				completed = append(completed, types.CompletedPart{PartNumber: aws.Int32(int32(i + 1)), ETag: res.ETag,
					ChecksumCRC32: res.ChecksumCRC32, ChecksumSHA256: res.ChecksumSHA256})
				all = append(all, p...)
			}
			lp, err := c.ListParts(ctx, &s3.ListPartsInput{Bucket: aws.String("mpu-bucket"), Key: aws.String(key), UploadId: up.UploadId})
			if err != nil || len(lp.Parts) != 3 {
				t.Fatalf("ListParts: %v", err)
			}
			lu, err := c.ListMultipartUploads(ctx, &s3.ListMultipartUploadsInput{Bucket: aws.String("mpu-bucket")})
			if err != nil || len(lu.Uploads) != 1 {
				t.Fatalf("ListMultipartUploads: %v %v", err, lu)
			}
			done, err := c.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: aws.String("mpu-bucket"), Key: aws.String(key),
				UploadId: up.UploadId, MultipartUpload: &types.CompletedMultipartUpload{Parts: completed}})
			if err != nil {
				t.Fatalf("Complete: %v", err)
			}
			if !strings.HasSuffix(strings.Trim(aws.ToString(done.ETag), `"`), "-3") {
				t.Fatalf("multipart ETag %s", aws.ToString(done.ETag))
			}
			g, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("mpu-bucket"), Key: aws.String(key), ChecksumMode: types.ChecksumModeEnabled})
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			b, _ := io.ReadAll(g.Body)
			g.Body.Close()
			if !bytes.Equal(b, all) || aws.ToString(g.ContentType) != "application/x-test" {
				t.Fatalf("multipart content mismatch (%d bytes)", len(b))
			}
			// Range across a part boundary.
			r, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("mpu-bucket"), Key: aws.String(key), Range: aws.String(fmt.Sprintf("bytes=%d-%d", (5<<20)-10, (5<<20)+9))})
			if err != nil {
				t.Fatalf("range: %v", err)
			}
			rb, _ := io.ReadAll(r.Body)
			r.Body.Close()
			if !bytes.Equal(rb, all[(5<<20)-10:(5<<20)+10]) {
				t.Fatal("range across parts mismatch")
			}
		})
	}

	// Errors: too small part, wrong ETag, abort.
	up, _ := c.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: aws.String("mpu-bucket"), Key: aws.String("small")})
	p1, _ := c.UploadPart(ctx, &s3.UploadPartInput{Bucket: aws.String("mpu-bucket"), Key: aws.String("small"), UploadId: up.UploadId, PartNumber: aws.Int32(1), Body: strings.NewReader("tiny")})
	p2, _ := c.UploadPart(ctx, &s3.UploadPartInput{Bucket: aws.String("mpu-bucket"), Key: aws.String("small"), UploadId: up.UploadId, PartNumber: aws.Int32(2), Body: strings.NewReader("tiny")})
	_, err := c.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: aws.String("mpu-bucket"), Key: aws.String("small"), UploadId: up.UploadId,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: []types.CompletedPart{{PartNumber: aws.Int32(1), ETag: p1.ETag}, {PartNumber: aws.Int32(2), ETag: p2.ETag}}}})
	if apiCode(err) != "EntityTooSmall" {
		t.Fatalf("EntityTooSmall: %v", err)
	}
	_, err = c.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: aws.String("mpu-bucket"), Key: aws.String("small"), UploadId: up.UploadId,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: []types.CompletedPart{{PartNumber: aws.Int32(1), ETag: aws.String(`"0000"`)}}}})
	if apiCode(err) != "InvalidPart" {
		t.Fatalf("InvalidPart: %v", err)
	}
	if _, err := c.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{Bucket: aws.String("mpu-bucket"), Key: aws.String("small"), UploadId: up.UploadId}); err != nil {
		t.Fatalf("Abort: %v", err)
	}
	if _, err := c.ListParts(ctx, &s3.ListPartsInput{Bucket: aws.String("mpu-bucket"), Key: aws.String("small"), UploadId: up.UploadId}); apiCode(err) != "NoSuchUpload" {
		t.Fatalf("ListParts after abort: %v", err)
	}
}

func TestUploadPartCopy(t *testing.T) {
	ts := startServer(t)
	c := awsClient(t, ts.URL)
	ctx := context.Background()
	c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("pcopy")})
	src := randBytes(6 << 20)
	if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("pcopy"), Key: aws.String("src"), Body: bytes.NewReader(src)}); err != nil {
		t.Fatal(err)
	}
	up, err := c.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: aws.String("pcopy"), Key: aws.String("dst")})
	if err != nil {
		t.Fatal(err)
	}
	a, err := c.UploadPartCopy(ctx, &s3.UploadPartCopyInput{Bucket: aws.String("pcopy"), Key: aws.String("dst"), UploadId: up.UploadId,
		PartNumber: aws.Int32(1), CopySource: aws.String("pcopy/src"), CopySourceRange: aws.String("bytes=0-5242879")})
	if err != nil {
		t.Fatalf("UploadPartCopy: %v", err)
	}
	b, err := c.UploadPartCopy(ctx, &s3.UploadPartCopyInput{Bucket: aws.String("pcopy"), Key: aws.String("dst"), UploadId: up.UploadId,
		PartNumber: aws.Int32(2), CopySource: aws.String("pcopy/src"), CopySourceRange: aws.String(fmt.Sprintf("bytes=5242880-%d", len(src)-1))})
	if err != nil {
		t.Fatalf("UploadPartCopy 2: %v", err)
	}
	_, err = c.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: aws.String("pcopy"), Key: aws.String("dst"), UploadId: up.UploadId,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: []types.CompletedPart{
			{PartNumber: aws.Int32(1), ETag: a.CopyPartResult.ETag}, {PartNumber: aws.Int32(2), ETag: b.CopyPartResult.ETag}}}})
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	g, _ := c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("pcopy"), Key: aws.String("dst")})
	got, _ := io.ReadAll(g.Body)
	g.Body.Close()
	if !bytes.Equal(got, src) {
		t.Fatal("UploadPartCopy content mismatch")
	}
}

func TestListingPagination(t *testing.T) {
	ts := startServer(t)
	c := awsClient(t, ts.URL)
	ctx := context.Background()
	c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("pages")})
	var want []string
	for i := 0; i < 25; i++ {
		k := fmt.Sprintf("a/%02d", i)
		if i%5 == 0 {
			k = fmt.Sprintf("b/sub%02d/x", i)
		}
		want = append(want, k)
		if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("pages"), Key: aws.String(k), Body: strings.NewReader("")}); err != nil {
			t.Fatal(err)
		}
	}
	sort.Strings(want)
	// V2 paginator without delimiter.
	var got []string
	p := s3.NewListObjectsV2Paginator(c, &s3.ListObjectsV2Input{Bucket: aws.String("pages"), MaxKeys: aws.Int32(7)})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range page.Contents {
			got = append(got, aws.ToString(o.Key))
		}
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("v2 pagination:\n got %v\nwant %v", got, want)
	}
	// V2 with delimiter and max-keys=1: every common prefix exactly once.
	var cps []string
	p = s3.NewListObjectsV2Paginator(c, &s3.ListObjectsV2Input{Bucket: aws.String("pages"), Delimiter: aws.String("/"), Prefix: aws.String("b/"), MaxKeys: aws.Int32(1)})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, cp := range page.CommonPrefixes {
			cps = append(cps, aws.ToString(cp.Prefix))
		}
	}
	if strings.Join(cps, ",") != "b/sub00/,b/sub05/,b/sub10/,b/sub15/,b/sub20/" {
		t.Fatalf("delimiter pagination: %v", cps)
	}
	// V1 with marker.
	v1, err := c.ListObjects(ctx, &s3.ListObjectsInput{Bucket: aws.String("pages"), Marker: aws.String("a/18"), MaxKeys: aws.Int32(3)})
	if err != nil || len(v1.Contents) != 3 || aws.ToString(v1.Contents[0].Key) != "a/19" || aws.ToString(v1.Contents[1].Key) != "a/21" || !aws.ToBool(v1.IsTruncated) {
		t.Fatalf("v1 marker: %v %+v", err, v1)
	}
	// encoding-type=url round trip is handled transparently by the SDK.
	c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("pages"), Key: aws.String("enc/a b+c"), Body: strings.NewReader("")})
	enc, err := c.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String("pages"), Prefix: aws.String("enc/"), EncodingType: types.EncodingTypeUrl})
	if err != nil || len(enc.Contents) != 1 {
		t.Fatalf("encoding-type: %v", err)
	}
}

func TestPresignedURLs(t *testing.T) {
	ts := startServer(t)
	c := awsClient(t, ts.URL)
	ctx := context.Background()
	c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("share")})
	ps := s3.NewPresignClient(c)
	pr, err := ps.PresignPutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("share"), Key: aws.String("up.txt")}, s3.WithPresignExpires(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPut, pr.URL, strings.NewReader("via presigned put"))
	for k, v := range pr.SignedHeader {
		req.Header[k] = v
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("presigned PUT: %v %d %s", err, resp.StatusCode, b)
	}
	resp.Body.Close()
	pg, err := ps.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("share"), Key: aws.String("up.txt")})
	if err != nil {
		t.Fatal(err)
	}
	resp, err = http.Get(pg.URL)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(b) != "via presigned put" {
		t.Fatalf("presigned GET: %d %q", resp.StatusCode, b)
	}
	// Tampering with the URL must fail.
	resp, _ = http.Get(strings.Replace(pg.URL, "up.txt", "other.txt", 1))
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("tampered presigned URL: %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestAuthErrors(t *testing.T) {
	ts := startServer(t)
	ctx := context.Background()
	bad := s3.New(s3.Options{Region: "us-east-1", BaseEndpoint: aws.String(ts.URL), UsePathStyle: true,
		Credentials: credentials.NewStaticCredentialsProvider(testAK, "wrong-secret", "")})
	_, err := bad.ListBuckets(ctx, &s3.ListBucketsInput{})
	if apiCode(err) != "SignatureDoesNotMatch" {
		t.Fatalf("wrong secret: %v", err)
	}
	unknown := s3.New(s3.Options{Region: "us-east-1", BaseEndpoint: aws.String(ts.URL), UsePathStyle: true,
		Credentials: credentials.NewStaticCredentialsProvider("nobody", testSK, "")})
	if _, err := unknown.ListBuckets(ctx, &s3.ListBucketsInput{}); apiCode(err) != "InvalidAccessKeyId" {
		t.Fatalf("unknown key: %v", err)
	}
	resp, err := http.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get("X-Pinion-Hint") == "" {
		t.Fatalf("anonymous: %d hint=%q", resp.StatusCode, resp.Header.Get("X-Pinion-Hint"))
	}
	for _, p := range []string{"/minio/health/live", "/minio/health/ready", "/pinion/health/ready"} {
		resp, err := http.Get(ts.URL + p)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("health %s: %v", p, err)
		}
		resp.Body.Close()
	}
}

// minio-go uses streaming (chunk-signed) uploads over plain HTTP, which
// exercises the STREAMING-AWS4-HMAC-SHA256-PAYLOAD path.
func TestMinioGoClient(t *testing.T) {
	ts := startServer(t)
	mc := minioClient(t, ts.URL)
	ctx := context.Background()
	if err := mc.MakeBucket(ctx, "mc-bucket", minio.MakeBucketOptions{}); err != nil {
		t.Fatalf("MakeBucket: %v", err)
	}
	ok, err := mc.BucketExists(ctx, "mc-bucket")
	if err != nil || !ok {
		t.Fatalf("BucketExists: %v %v", ok, err)
	}
	small := randBytes(200 << 10)
	if _, err := mc.PutObject(ctx, "mc-bucket", "small.bin", bytes.NewReader(small), int64(len(small)),
		minio.PutObjectOptions{ContentType: "application/octet-stream", UserMetadata: map[string]string{"owner": "paps"}}); err != nil {
		t.Fatalf("PutObject small: %v", err)
	}
	// Unknown size forces multipart in minio-go.
	big := randBytes(11 << 20)
	if _, err := mc.PutObject(ctx, "mc-bucket", "big.bin", bytes.NewReader(big), -1, minio.PutObjectOptions{PartSize: 5 << 20}); err != nil {
		t.Fatalf("PutObject big: %v", err)
	}
	for name, want := range map[string][]byte{"small.bin": small, "big.bin": big} {
		obj, err := mc.GetObject(ctx, "mc-bucket", name, minio.GetObjectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(obj)
		obj.Close()
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("GetObject %s: %v (got %d bytes)", name, err, len(got))
		}
	}
	st, err := mc.StatObject(ctx, "mc-bucket", "small.bin", minio.StatObjectOptions{})
	if err != nil || st.UserMetadata["Owner"] != "paps" {
		t.Fatalf("StatObject: %v %v", err, st.UserMetadata)
	}
	var n int
	for o := range mc.ListObjects(ctx, "mc-bucket", minio.ListObjectsOptions{Recursive: true}) {
		if o.Err != nil {
			t.Fatal(o.Err)
		}
		n++
	}
	if n != 2 {
		t.Fatalf("ListObjects: %d objects", n)
	}
	u, err := mc.PresignedGetObject(ctx, "mc-bucket", "small.bin", time.Minute, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Get(u.String())
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("presigned: %v", err)
	}
	resp.Body.Close()
	objs := make(chan minio.ObjectInfo, 2)
	objs <- minio.ObjectInfo{Key: "small.bin"}
	objs <- minio.ObjectInfo{Key: "big.bin"}
	close(objs)
	for e := range mc.RemoveObjects(ctx, "mc-bucket", objs, minio.RemoveObjectsOptions{}) {
		t.Fatalf("RemoveObjects: %v", e.Err)
	}
	if err := mc.RemoveBucket(ctx, "mc-bucket"); err != nil {
		t.Fatalf("RemoveBucket: %v", err)
	}
}

func TestPersistenceAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := server.Config{Drives: []string{dir}, RootUser: testAK, RootPassword: testSK, Region: "us-east-1", Log: log, Fsync: true, Buckets: []string{"keep"}}
	inst, err := server.New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(inst.Handler)
	c := awsClient(t, ts.URL)
	if _, err := c.PutObject(context.Background(), &s3.PutObjectInput{Bucket: aws.String("keep"), Key: aws.String("a/b.txt"), Body: strings.NewReader("persist")}); err != nil {
		t.Fatal(err)
	}
	ts.Close()
	inst2, err := server.New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	ts2 := httptest.NewServer(inst2.Handler)
	defer ts2.Close()
	g, err := awsClient(t, ts2.URL).GetObject(context.Background(), &s3.GetObjectInput{Bucket: aws.String("keep"), Key: aws.String("a/b.txt")})
	if err != nil {
		t.Fatalf("after restart: %v", err)
	}
	b, _ := io.ReadAll(g.Body)
	g.Body.Close()
	if string(b) != "persist" {
		t.Fatalf("after restart: %q", b)
	}
}

// Over HTTPS the AWS SDK sends unsigned streaming payloads with a checksum
// trailer (STREAMING-UNSIGNED-PAYLOAD-TRAILER).
func TestAWSSDKOverTLSTrailer(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	inst, err := server.New(context.Background(), server.Config{Drives: []string{t.TempDir()}, RootUser: testAK, RootPassword: testSK, Region: "us-east-1", Log: log})
	if err != nil {
		t.Fatal(err)
	}
	var sawTrailer bool
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Amz-Content-Sha256") == "STREAMING-UNSIGNED-PAYLOAD-TRAILER" {
			sawTrailer = true
		}
		inst.Handler.ServeHTTP(w, r)
	}))
	defer ts.Close()
	c := s3.New(s3.Options{Region: "us-east-1", BaseEndpoint: aws.String(ts.URL), UsePathStyle: true, HTTPClient: ts.Client(),
		Credentials: credentials.NewStaticCredentialsProvider(testAK, testSK, "")})
	ctx := context.Background()
	if _, err := c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("tls")}); err != nil {
		t.Fatal(err)
	}
	data := randBytes(300 << 10)
	for _, algo := range []types.ChecksumAlgorithm{types.ChecksumAlgorithmCrc32, types.ChecksumAlgorithmCrc32c, types.ChecksumAlgorithmSha256} {
		// A non-seekable body forces streaming.
		if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("tls"), Key: aws.String(string(algo)),
			Body: io.NopCloser(bytes.NewReader(data)), ContentLength: aws.Int64(int64(len(data))), ChecksumAlgorithm: algo}); err != nil {
			t.Fatalf("PutObject %s: %v", algo, err)
		}
		g, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("tls"), Key: aws.String(string(algo)), ChecksumMode: types.ChecksumModeEnabled})
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(g.Body)
		g.Body.Close()
		if !bytes.Equal(b, data) {
			t.Fatalf("%s: content mismatch", algo)
		}
	}
	if !sawTrailer {
		t.Fatal("expected the SDK to use STREAMING-UNSIGNED-PAYLOAD-TRAILER over HTTPS")
	}
}

func TestObjectTagging(t *testing.T) {
	ts := startServer(t)
	c := awsClient(t, ts.URL)
	ctx := context.Background()
	c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("tags")})
	if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("tags"), Key: aws.String("k"),
		Body: strings.NewReader("x"), Tagging: aws.String("env=prod&team=a%20b")}); err != nil {
		t.Fatal(err)
	}
	h, err := c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("tags"), Key: aws.String("k")})
	if err != nil || aws.ToInt32(h.TagCount) != 2 {
		t.Fatalf("tag count: %v %v", err, h.TagCount)
	}
	gt, err := c.GetObjectTagging(ctx, &s3.GetObjectTaggingInput{Bucket: aws.String("tags"), Key: aws.String("k")})
	if err != nil || len(gt.TagSet) != 2 || aws.ToString(gt.TagSet[1].Value) != "a b" {
		t.Fatalf("GetObjectTagging: %v %+v", err, gt)
	}
	// Copy keeps tags by default.
	c.CopyObject(ctx, &s3.CopyObjectInput{Bucket: aws.String("tags"), Key: aws.String("k2"), CopySource: aws.String("tags/k")})
	gt2, _ := c.GetObjectTagging(ctx, &s3.GetObjectTaggingInput{Bucket: aws.String("tags"), Key: aws.String("k2")})
	if len(gt2.TagSet) != 2 {
		t.Fatalf("copy lost tags: %+v", gt2.TagSet)
	}
	if _, err := c.PutObjectTagging(ctx, &s3.PutObjectTaggingInput{Bucket: aws.String("tags"), Key: aws.String("k"),
		Tagging: &types.Tagging{TagSet: []types.Tag{{Key: aws.String("only"), Value: aws.String("one")}}}}); err != nil {
		t.Fatalf("PutObjectTagging: %v", err)
	}
	gt, _ = c.GetObjectTagging(ctx, &s3.GetObjectTaggingInput{Bucket: aws.String("tags"), Key: aws.String("k")})
	if len(gt.TagSet) != 1 || aws.ToString(gt.TagSet[0].Key) != "only" {
		t.Fatalf("after put: %+v", gt.TagSet)
	}
	if _, err := c.DeleteObjectTagging(ctx, &s3.DeleteObjectTaggingInput{Bucket: aws.String("tags"), Key: aws.String("k")}); err != nil {
		t.Fatal(err)
	}
	gt, _ = c.GetObjectTagging(ctx, &s3.GetObjectTaggingInput{Bucket: aws.String("tags"), Key: aws.String("k")})
	if len(gt.TagSet) != 0 {
		t.Fatalf("after delete: %+v", gt.TagSet)
	}
	many := "a=1&b=2&c=3&d=4&e=5&f=6&g=7&h=8&i=9&j=10&k=11"
	if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("tags"), Key: aws.String("k3"), Body: strings.NewReader("x"), Tagging: aws.String(many)}); apiCode(err) != "InvalidTag" {
		t.Fatalf("11 tags: %v", err)
	}
}
