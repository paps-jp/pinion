// SPDX-License-Identifier: MIT OR Apache-2.0

package pinion_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"testing"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/testcontainers/testcontainers-go"

	pinion "github.com/paps-jp/pinion/testcontainers/go"
)

// image is the image under test: PINION_IMAGE (CI builds pinion:dev from
// the repository), else the published default.
func image() string {
	if v := os.Getenv("PINION_IMAGE"); v != "" {
		return v
	}
	return pinion.DefaultImage
}

func TestRun(t *testing.T) {
	testcontainers.SkipIfProviderIsNotHealthy(t)
	ctx := context.Background()
	ctr, err := pinion.Run(ctx, image(),
		pinion.WithUsername("tc-admin"), pinion.WithPassword("tc-password-123"),
		pinion.WithBuckets("artifacts"), pinion.WithConsole())
	testcontainers.CleanupContainer(t, ctr)
	if err != nil {
		t.Fatal(err)
	}
	if ctr.Username != "tc-admin" || ctr.Password != "tc-password-123" {
		t.Fatalf("credentials: %q %q", ctr.Username, ctr.Password)
	}
	addr, err := ctr.ConnectionString(ctx)
	if err != nil {
		t.Fatal(err)
	}
	mc, err := minio.New(addr, &minio.Options{Creds: credentials.NewStaticV4(ctr.Username, ctr.Password, "")})
	if err != nil {
		t.Fatal(err)
	}
	ok, err := mc.BucketExists(ctx, "artifacts")
	if err != nil || !ok {
		t.Fatalf("bucket from WithBuckets: %v %v", ok, err)
	}
	body := []byte("hello from testcontainers")
	if _, err := mc.PutObject(ctx, "artifacts", "hello.txt", bytes.NewReader(body), int64(len(body)), minio.PutObjectOptions{}); err != nil {
		t.Fatal(err)
	}
	obj, err := mc.GetObject(ctx, "artifacts", "hello.txt", minio.GetObjectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(obj)
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("round trip: %q %v", got, err)
	}

	console, err := ctr.ConsoleURL(ctx)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Get(console + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("console: %d", resp.StatusCode)
	}
}
