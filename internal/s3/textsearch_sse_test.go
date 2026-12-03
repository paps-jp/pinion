// SPDX-License-Identifier: MIT OR Apache-2.0

package s3_test

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/paps-jp/pinion/internal/server"
)

// Text search of a bucket with default encryption: Pinion decrypts the
// objects to index them, and the plugin encrypts the index with a key
// derived from the bucket's KMS key, so no word of the objects reaches the
// plugin's files.
func TestTextSearchEncrypted(t *testing.T) {
	bundled := buildSearchText(t)
	drives := testDrives(t)
	logs := &logSink{}
	inst, err := server.New(context.Background(), server.Config{
		Drives: drives, RootUser: testAK, RootPassword: testSK, Region: "us-east-1", KMSSecretKey: testKMSKey, AllowInsecureSSEC: true,
		Log:               slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		BundledPluginsDir: bundled, NotifyBackoff: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	inst.Start(ctx)
	defer inst.Close()
	ts := httptest.NewServer(inst.Handler)
	defer ts.Close()
	c := awsClient(t, ts.URL)
	adm := rootAdmin(t, ts.URL)
	b := aws.String("vault")
	if _, err := c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: b}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PutBucketEncryption(ctx, &s3.PutBucketEncryptionInput{Bucket: b, ServerSideEncryptionConfiguration: &types.ServerSideEncryptionConfiguration{
		Rules: []types.ServerSideEncryptionRule{{ApplyServerSideEncryptionByDefault: &types.ServerSideEncryptionByDefault{SSEAlgorithm: types.ServerSideEncryptionAes256}}}}}); err != nil {
		t.Fatal(err)
	}
	put := func(in *s3.PutObjectInput) {
		t.Helper()
		in.Bucket = b
		if _, err := c.PutObject(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	// Encrypted by the bucket default (SSE-S3), with SSE-KMS, and with a
	// customer key (SSE-C: Pinion cannot read it, so it is skipped).
	put(&s3.PutObjectInput{Key: aws.String("a.txt"), ContentType: aws.String("text/plain"), Body: strings.NewReader("社外秘の請求書 alpha")})
	put(&s3.PutObjectInput{Key: aws.String("k.txt"), ContentType: aws.String("text/plain"), Body: strings.NewReader("社外秘の見積書 kappa"),
		ServerSideEncryption: types.ServerSideEncryptionAwsKms})
	ck := bytes.Repeat([]byte{0x42}, 32)
	sum := md5.Sum(ck)
	put(&s3.PutObjectInput{Key: aws.String("c.txt"), ContentType: aws.String("text/plain"), Body: strings.NewReader("社外秘の契約書 gamma"),
		SSECustomerAlgorithm: aws.String("AES256"), SSECustomerKey: aws.String(base64.StdEncoding.EncodeToString(ck)),
		SSECustomerKeyMD5: aws.String(base64.StdEncoding.EncodeToString(sum[:]))})
	// Several parts, each sealed on its own.
	up, err := c.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: b, Key: aws.String("m.txt"), ContentType: aws.String("text/plain")})
	if err != nil {
		t.Fatal(err)
	}
	var parts []types.CompletedPart
	for i, body := range []string{"前半の合言葉 " + strings.Repeat("x ", 3<<20), "後半 omega"} {
		n := int32(i + 1)
		r, err := c.UploadPart(ctx, &s3.UploadPartInput{Bucket: b, Key: aws.String("m.txt"), UploadId: up.UploadId, PartNumber: aws.Int32(n), Body: strings.NewReader(body)})
		if err != nil {
			t.Fatal(err)
		}
		parts = append(parts, types.CompletedPart{ETag: r.ETag, PartNumber: aws.Int32(n)})
	}
	if _, err := c.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: b, Key: aws.String("m.txt"), UploadId: up.UploadId,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: parts}}); err != nil {
		t.Fatal(err)
	}

	if err := adm.Admin(ctx, http.MethodPut, "/text-index/vault", nil, nil, nil); err != nil {
		t.Fatalf("enabling an encrypted bucket: %v", err)
	}
	type status struct {
		Objects      int64            `json:"objects"`
		SkipReasons  map[string]int64 `json:"skipReasons"`
		BackfillDone bool             `json:"backfillDone"`
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		var out struct{ Buckets []status }
		if err := adm.Admin(ctx, http.MethodGet, "/text-index/vault", nil, nil, &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Buckets) == 1 && out.Buckets[0].BackfillDone && out.Buckets[0].Objects == 3 {
			if out.Buckets[0].SkipReasons["encrypted"] != 1 {
				t.Fatalf("skipped: %+v", out.Buckets[0])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("status: %+v\n%s", out.Buckets, logs.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	for term, want := range map[string]string{"社外秘": "a.txt,k.txt", "請求書": "a.txt", "見積書": "k.txt", "前半の合言葉": "m.txt", "契約書": ""} {
		var res textResult
		if err := adm.Admin(ctx, http.MethodPost, "/search", nil, map[string]any{"q": "text:" + term, "bucket": "vault"}, &res); err != nil {
			t.Fatalf("%s: %v", term, err)
		}
		if got := hitKeys(res); got != want {
			t.Fatalf("text:%s: %q, want %q", term, got, want)
		}
	}
	var counted struct{ Rows []struct{ Count int64 } }
	if err := adm.Admin(ctx, http.MethodPost, "/search/count", nil, map[string]any{"bucket": "vault", "q": "text:社外秘"}, &counted); err != nil ||
		len(counted.Rows) != 1 || counted.Rows[0].Count != 2 {
		t.Fatalf("count: %+v %v", counted, err)
	}

	// The index files hold no word of the objects.
	found := false
	for _, d := range drives {
		filepath.WalkDir(d, func(path string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() || !strings.Contains(filepath.ToSlash(path), "plugin-data/search-text/") {
				return nil
			}
			found = true
			raw, _ := os.ReadFile(path)
			for _, w := range []string{"社外秘", "請求書", "見積書", "前半の合言葉", "alpha", "kappa"} {
				if bytes.Contains(raw, []byte(w)) {
					t.Errorf("%s holds %q", path, w)
				}
			}
			return nil
		})
	}
	if !found {
		t.Fatal("no index file found")
	}
}
