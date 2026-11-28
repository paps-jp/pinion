// SPDX-License-Identifier: MIT OR Apache-2.0

package s3_test

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	minio "github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/encrypt"

	"github.com/paps-jp/pinion/internal/server"
)

const testKMSKey = "pinion-test:" + "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=" // 32 bytes

func startKMSServer(t *testing.T, withKMS bool) (*httptest.Server, []string) {
	t.Helper()
	drives := testDrives(t)
	cfg := server.Config{Drives: drives, RootUser: testAK, RootPassword: testSK, Region: "us-east-1",
		AllowInsecureSSEC: true, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if withKMS {
		cfg.KMSSecretKey = testKMSKey
	}
	inst, err := server.New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(inst.Handler)
	t.Cleanup(ts.Close)
	return ts, drives
}

// plaintextOnDisk reports whether marker appears in any file under dirs.
func plaintextOnDisk(t *testing.T, dirs []string, marker []byte) bool {
	found := false
	for _, d := range dirs {
		filepath.WalkDir(d, func(p string, e fs.DirEntry, err error) error {
			if err == nil && !e.IsDir() {
				if b, err := os.ReadFile(p); err == nil && bytes.Contains(b, marker) {
					found = true
				}
			}
			return nil
		})
	}
	return found
}

// getBody returns a function that reads a GetObject response:
// getBody(t)(c.GetObject(...)).
func getBody(t *testing.T) func(*s3.GetObjectOutput, error) []byte {
	return func(out *s3.GetObjectOutput, err error) []byte {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		defer out.Body.Close()
		b, err := io.ReadAll(out.Body)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
}

func TestServerSideEncryption(t *testing.T) {
	ts, drives := startKMSServer(t, true)
	c := awsClient(t, ts.URL)
	ctx := context.Background()
	b := aws.String("secrets")
	if _, err := c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: b}); err != nil {
		t.Fatal(err)
	}
	marker := []byte("TOP-SECRET-MARKER-0123456789")
	body := bytes.Repeat(marker, 9000) // > 4 packages

	// SSE-S3.
	put, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String("s3.bin"), Body: bytes.NewReader(body),
		ServerSideEncryption: types.ServerSideEncryptionAes256})
	if err != nil {
		t.Fatal(err)
	}
	if put.ServerSideEncryption != types.ServerSideEncryptionAes256 || strings.Trim(aws.ToString(put.ETag), `"`) != md5hex(body) {
		t.Fatalf("put response: %v %v", put.ServerSideEncryption, aws.ToString(put.ETag))
	}
	if plaintextOnDisk(t, drives, marker) {
		t.Fatal("plaintext found on disk")
	}
	head, err := c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: b, Key: aws.String("s3.bin")})
	if err != nil || head.ServerSideEncryption != types.ServerSideEncryptionAes256 || aws.ToInt64(head.ContentLength) != int64(len(body)) {
		t.Fatalf("head: %v %v %v", head.ServerSideEncryption, aws.ToInt64(head.ContentLength), err)
	}
	if got := getBody(t)(c.GetObject(ctx, &s3.GetObjectInput{Bucket: b, Key: aws.String("s3.bin")})); !bytes.Equal(got, body) {
		t.Fatal("SSE-S3 round trip")
	}
	rng := getBody(t)(c.GetObject(ctx, &s3.GetObjectInput{Bucket: b, Key: aws.String("s3.bin"), Range: aws.String("bytes=65530-131080")}))
	if !bytes.Equal(rng, body[65530:131081]) {
		t.Fatal("SSE-S3 range across packages")
	}
	l, err := c.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: b})
	if err != nil || aws.ToInt64(l.Contents[0].Size) != int64(len(body)) {
		t.Fatalf("listing shows the plaintext size: %v", err)
	}

	// SSE-KMS with a named key.
	if err := rootAdmin(t, ts.URL).Admin(ctx, http.MethodPost, "/kms/keys?name=app-key", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String("kms.bin"), Body: bytes.NewReader(body),
		ServerSideEncryption: types.ServerSideEncryptionAwsKms, SSEKMSKeyId: aws.String("app-key")}); err != nil {
		t.Fatal(err)
	}
	kh, err := c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: b, Key: aws.String("kms.bin")})
	if err != nil || kh.ServerSideEncryption != types.ServerSideEncryptionAwsKms || aws.ToString(kh.SSEKMSKeyId) != "app-key" {
		t.Fatalf("kms head: %v %v", kh, err)
	}
	if got := getBody(t)(c.GetObject(ctx, &s3.GetObjectInput{Bucket: b, Key: aws.String("kms.bin")})); !bytes.Equal(got, body) {
		t.Fatal("SSE-KMS round trip")
	}
	if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String("x"), Body: strings.NewReader("x"),
		ServerSideEncryption: types.ServerSideEncryptionAwsKms, SSEKMSKeyId: aws.String("missing-key")}); apiCode(err) != "InvalidArgument" {
		t.Fatalf("unknown KMS key: %v", err)
	}

	// SSE-C.
	ck := bytes.Repeat([]byte{0x42}, 32)
	sum := md5.Sum(ck)
	ckB64, sumB64 := base64.StdEncoding.EncodeToString(ck), base64.StdEncoding.EncodeToString(sum[:])
	if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String("c.bin"), Body: bytes.NewReader(body),
		SSECustomerAlgorithm: aws.String("AES256"), SSECustomerKey: aws.String(ckB64), SSECustomerKeyMD5: aws.String(sumB64)}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: b, Key: aws.String("c.bin")}); apiCode(err) != "InvalidRequest" {
		t.Fatalf("SSE-C without the key: %v", err)
	}
	wrong := bytes.Repeat([]byte{0x43}, 32)
	ws := md5.Sum(wrong)
	if _, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: b, Key: aws.String("c.bin"), SSECustomerAlgorithm: aws.String("AES256"),
		SSECustomerKey: aws.String(base64.StdEncoding.EncodeToString(wrong)), SSECustomerKeyMD5: aws.String(base64.StdEncoding.EncodeToString(ws[:]))}); apiCode(err) != "AccessDenied" {
		t.Fatalf("SSE-C with a wrong key: %v", err)
	}
	got := getBody(t)(c.GetObject(ctx, &s3.GetObjectInput{Bucket: b, Key: aws.String("c.bin"), Range: aws.String("bytes=100-200"),
		SSECustomerAlgorithm: aws.String("AES256"), SSECustomerKey: aws.String(ckB64), SSECustomerKeyMD5: aws.String(sumB64)}))
	if !bytes.Equal(got, body[100:201]) {
		t.Fatal("SSE-C range")
	}
	// Copy an SSE-C object into an SSE-S3 object.
	if _, err := c.CopyObject(ctx, &s3.CopyObjectInput{Bucket: b, Key: aws.String("copied.bin"), CopySource: aws.String("secrets/c.bin"),
		CopySourceSSECustomerAlgorithm: aws.String("AES256"), CopySourceSSECustomerKey: aws.String(ckB64), CopySourceSSECustomerKeyMD5: aws.String(sumB64),
		ServerSideEncryption: types.ServerSideEncryptionAes256}); err != nil {
		t.Fatal(err)
	}
	if got := getBody(t)(c.GetObject(ctx, &s3.GetObjectInput{Bucket: b, Key: aws.String("copied.bin")})); !bytes.Equal(got, body) {
		t.Fatal("copy SSE-C -> SSE-S3")
	}

	// Bucket default encryption.
	if _, err := c.PutBucketEncryption(ctx, &s3.PutBucketEncryptionInput{Bucket: b, ServerSideEncryptionConfiguration: &types.ServerSideEncryptionConfiguration{
		Rules: []types.ServerSideEncryptionRule{{ApplyServerSideEncryptionByDefault: &types.ServerSideEncryptionByDefault{SSEAlgorithm: types.ServerSideEncryptionAes256}}}}}); err != nil {
		t.Fatal(err)
	}
	ge, err := c.GetBucketEncryption(ctx, &s3.GetBucketEncryptionInput{Bucket: b})
	if err != nil || ge.ServerSideEncryptionConfiguration.Rules[0].ApplyServerSideEncryptionByDefault.SSEAlgorithm != types.ServerSideEncryptionAes256 {
		t.Fatalf("get bucket encryption: %v", err)
	}
	if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String("default.txt"), Body: bytes.NewReader(marker)}); err != nil {
		t.Fatal(err)
	}
	if dh, _ := c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: b, Key: aws.String("default.txt")}); dh.ServerSideEncryption != types.ServerSideEncryptionAes256 {
		t.Fatal("bucket default encryption not applied")
	}

	// Multipart with minio-go (SSE-S3 per request), read back across parts.
	mc := minioClient(t, ts.URL)
	big := bytes.Repeat([]byte("multipart-ssе "), (11<<20)/14)
	if _, err := mc.PutObject(ctx, "secrets", "big.bin", bytes.NewReader(big), int64(len(big)),
		minio.PutObjectOptions{PartSize: 5 << 20, ServerSideEncryption: encrypt.NewSSE()}); err != nil {
		t.Fatal(err)
	}
	obj, err := mc.GetObject(ctx, "secrets", "big.bin", minio.GetObjectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	all, err := io.ReadAll(obj)
	if err != nil || !bytes.Equal(all, big) {
		t.Fatalf("multipart SSE round trip: %v", err)
	}
	part := getBody(t)(c.GetObject(ctx, &s3.GetObjectInput{Bucket: b, Key: aws.String("big.bin"), Range: aws.String("bytes=5242870-5242900")}))
	if !bytes.Equal(part, big[5242870:5242901]) {
		t.Fatal("multipart SSE range across parts")
	}
	if plaintextOnDisk(t, drives, []byte("multipart-ssе multipart-ssе")) {
		t.Fatal("multipart plaintext found on disk")
	}
}

func TestSSEWithoutKMS(t *testing.T) {
	ts, _ := startKMSServer(t, false)
	c := awsClient(t, ts.URL)
	ctx := context.Background()
	c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("plain")})
	if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("plain"), Key: aws.String("k"), Body: strings.NewReader("x"),
		ServerSideEncryption: types.ServerSideEncryptionAes256}); apiCode(err) != "InvalidRequest" {
		t.Fatalf("SSE-S3 without KMS: %v", err)
	}
}
