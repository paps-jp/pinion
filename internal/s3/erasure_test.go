// SPDX-License-Identifier: MIT OR Apache-2.0

package s3_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	minio "github.com/minio/minio-go/v7"

	"github.com/paps-jp/pinion/internal/server"
)

func startErasure(t *testing.T, drives []string) (*server.Instance, *httptest.Server) {
	t.Helper()
	inst, err := server.New(context.Background(), server.Config{
		Drives: drives, RootUser: testAK, RootPassword: testSK, Region: "us-east-1",
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(inst.Handler)
	t.Cleanup(ts.Close)
	return inst, ts
}

// removeAllRetry removes a directory, retrying while Windows still holds
// files open.
func removeAllRetry(t *testing.T, dir string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		err := os.RemoveAll(dir)
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("remove %s: %v", dir, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestErasureDriveLoss(t *testing.T) {
	base := t.TempDir()
	var drives []string
	for i := 1; i <= 4; i++ {
		drives = append(drives, filepath.Join(base, fmt.Sprintf("disk%d", i)))
	}
	inst, ts := startErasure(t, drives)
	if inst.Erasure == nil || inst.Erasure.Parity != 2 || inst.Protection().Level != 1 {
		t.Fatalf("erasure info %+v, protection %+v", inst.Erasure, inst.Protection())
	}
	ctx := context.Background()
	c := awsClient(t, ts.URL)
	mc := minioClient(t, ts.URL)
	if _, err := c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("ecb")}); err != nil {
		t.Fatal(err)
	}
	small := randBytes(100_000)
	big := randBytes(20 << 20) // minio-go uploads this as multipart
	if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("ecb"), Key: aws.String("small"), Body: bytes.NewReader(small)}); err != nil {
		t.Fatal(err)
	}
	if _, err := mc.PutObject(ctx, "ecb", "big", bytes.NewReader(big), int64(len(big)), minio.PutObjectOptions{PartSize: 5 << 20}); err != nil {
		t.Fatal(err)
	}
	check := func(stage string) {
		t.Helper()
		out, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("ecb"), Key: aws.String("small")})
		if err != nil {
			t.Fatalf("%s: get small: %v", stage, err)
		}
		got, _ := io.ReadAll(out.Body)
		out.Body.Close()
		if !bytes.Equal(got, small) {
			t.Fatalf("%s: small differs", stage)
		}
		rng, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("ecb"), Key: aws.String("big"),
			Range: aws.String("bytes=5242870-5242899")})
		if err != nil {
			t.Fatalf("%s: range: %v", stage, err)
		}
		got, _ = io.ReadAll(rng.Body)
		rng.Body.Close()
		if !bytes.Equal(got, big[5242870:5242900]) {
			t.Fatalf("%s: range across parts differs", stage)
		}
		obj, err := mc.GetObject(ctx, "ecb", "big", minio.GetObjectOptions{})
		if err != nil {
			t.Fatal(err)
		}
		got, err = io.ReadAll(obj)
		if err != nil || !bytes.Equal(got, big) {
			t.Fatalf("%s: big differs: %v", stage, err)
		}
	}
	check("healthy")

	// Two of four drives fail: reads still work. With EC:2 on 4 drives the
	// write quorum is 3, so new writes fail while two drives are gone.
	os.RemoveAll(drives[0])
	os.RemoveAll(drives[2])
	time.Sleep(1100 * time.Millisecond) // drives re-check their identity every second
	check("two drives lost")
	_, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("ecb"), Key: aws.String("new"), Body: bytes.NewReader([]byte("x"))})
	if apiCode(err) != "ServiceUnavailable" {
		t.Fatalf("write with two drives lost: %v", err)
	}

	// Restart with the two drives replaced by empty disks: they are formatted
	// as replacements and the data is still served. (On Windows the running
	// server may have kept files open, so the removal is finished here.)
	ts.Close()
	inst.Close()
	for _, d := range []string{drives[0], drives[2]} {
		removeAllRetry(t, d)
	}
	inst, ts = startErasure(t, drives)
	if len(inst.Erasure.FreshDrives) != 2 {
		t.Fatalf("fresh drives: %v", inst.Erasure.FreshDrives)
	}
	c = awsClient(t, ts.URL)
	mc = minioClient(t, ts.URL)
	check("after restart with replaced drives")
	if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("ecb"), Key: aws.String("new"), Body: bytes.NewReader([]byte("x"))}); err != nil {
		t.Fatalf("write after replacement: %v", err)
	}

	// Three drives gone: below the read quorum.
	os.RemoveAll(drives[1])
	os.RemoveAll(drives[3])
	os.RemoveAll(drives[0])
	time.Sleep(1100 * time.Millisecond)
	_, err = c.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("ecb"), Key: aws.String("small")})
	if apiCode(err) != "ServiceUnavailable" {
		t.Fatalf("read with three drives lost: %v", err)
	}
}
