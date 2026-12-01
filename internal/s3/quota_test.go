// SPDX-License-Identifier: MIT OR Apache-2.0

package s3_test

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

func TestBucketQuota(t *testing.T) {
	ts := startServer(t)
	c := awsClient(t, ts.URL)
	adm := rootAdmin(t, ts.URL)
	ctx := context.Background()
	b := aws.String("quota")
	if _, err := c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: b}); err != nil {
		t.Fatal(err)
	}
	put := func(key string, n int) error {
		_, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String(key), Body: bytes.NewReader(make([]byte, n))})
		return err
	}
	var q struct{ Size, Used, Objects int64 }
	if err := adm.Admin(ctx, http.MethodPut, "/buckets/quota/quota", nil, map[string]int64{"size": 10 << 20}, &q); err != nil || q.Size != 10<<20 {
		t.Fatalf("set quota: %v %+v", err, q)
	}
	if err := put("a", 4<<20); err != nil {
		t.Fatal(err)
	}
	if err := put("b", 9<<20); apiCode(err) != "BucketQuotaExceeded" {
		t.Fatalf("over quota PUT: %v", err)
	}
	// CopyObject counts the copy.
	_, err := c.CopyObject(ctx, &s3.CopyObjectInput{Bucket: b, Key: aws.String("a2"), CopySource: aws.String("quota/a")})
	if err != nil {
		t.Fatalf("copy within quota: %v", err)
	}
	_, err = c.CopyObject(ctx, &s3.CopyObjectInput{Bucket: b, Key: aws.String("a3"), CopySource: aws.String("quota/a")})
	if apiCode(err) != "BucketQuotaExceeded" {
		t.Fatalf("copy over quota: %v", err)
	}
	// Multipart: each part fits, the completed object does not.
	if _, err := c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: b, Key: aws.String("a2")}); err != nil {
		t.Fatal(err)
	}
	up, err := c.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: b, Key: aws.String("big")})
	if err != nil {
		t.Fatal(err)
	}
	var parts []types.CompletedPart
	for i, n := range []int{5 << 20, 2 << 20} {
		p, err := c.UploadPart(ctx, &s3.UploadPartInput{Bucket: b, Key: aws.String("big"), UploadId: up.UploadId, PartNumber: aws.Int32(int32(i + 1)),
			Body: bytes.NewReader(make([]byte, n))})
		if err != nil {
			t.Fatalf("part %d: %v", i, err)
		}
		parts = append(parts, types.CompletedPart{PartNumber: aws.Int32(int32(i + 1)), ETag: p.ETag})
	}
	_, err = c.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: b, Key: aws.String("big"), UploadId: up.UploadId,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: parts}})
	if apiCode(err) != "BucketQuotaExceeded" {
		t.Fatalf("complete over quota: %v", err)
	}
	// Info, then raising the quota lets the upload complete.
	if err := adm.Admin(ctx, http.MethodGet, "/buckets/quota/quota", nil, nil, &q); err != nil || q.Used != 4<<20 || q.Objects != 1 {
		t.Fatalf("quota info: %v %+v", err, q)
	}
	if err := adm.Admin(ctx, http.MethodPut, "/buckets/quota/quota", nil, map[string]int64{"size": 64 << 20}, &q); err != nil {
		t.Fatal(err)
	}
	_, err = c.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: b, Key: aws.String("big"), UploadId: up.UploadId,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: parts}})
	if err != nil {
		t.Fatalf("complete after raising the quota: %v", err)
	}
	// Removing the quota.
	if err := adm.Admin(ctx, http.MethodDelete, "/buckets/quota/quota", nil, nil, &q); err != nil || q.Size != 0 {
		t.Fatalf("clear quota: %v %+v", err, q)
	}
	if err := put("c", 1<<20); err != nil {
		t.Fatal(err)
	}
	// Errors of the admin endpoint.
	err = adm.Admin(ctx, http.MethodPut, "/buckets/nope/quota", nil, map[string]int64{"size": 1}, nil)
	if err == nil || !strings.Contains(err.Error(), "NoSuchBucket") {
		t.Fatalf("quota of a missing bucket: %v", err)
	}
	err = adm.Admin(ctx, http.MethodPut, "/buckets/quota/quota", nil, map[string]int64{"size": 0}, nil)
	if err == nil || !strings.Contains(err.Error(), "InvalidQuota") {
		t.Fatalf("zero quota: %v", err)
	}
}
