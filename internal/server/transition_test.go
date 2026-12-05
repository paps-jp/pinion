// SPDX-License-Identifier: MIT OR Apache-2.0

package server_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/server"
)

// A server with a fast pool and a COLD one: new keys go to the fast pool,
// x-amz-storage-class picks the COLD one, a lifecycle Transition moves old
// keys there with their versions, and text search finds them as before.
func TestPoolClassTransition(t *testing.T) {
	bundled := buildSearchText(t)
	base := t.TempDir()
	var hot, cold []string
	for i := 1; i <= 4; i++ {
		hot = append(hot, filepath.Join(base, "hot", string(rune('0'+i))))
		cold = append(cold, filepath.Join(base, "cold", string(rune('0'+i))))
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	// One pool first, then a second one.
	first, err := server.New(context.Background(), server.Config{Drives: hot, RootUser: rootUser, RootPassword: rootPass, Region: "us-east-1", Log: logger})
	if err != nil {
		t.Fatal(err)
	}
	first.Close()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	inst, err := server.New(ctx, server.Config{Drives: append(append([]string(nil), hot...), cold...), DriveGroups: []int{4, 4},
		RootUser: rootUser, RootPassword: rootPass, Region: "us-east-1", Log: logger,
		BundledPluginsDir: bundled, NotifyBackoff: 20 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(inst.Handler)
	t.Cleanup(func() { ts.Close(); inst.Close() })
	inst.Start(ctx)
	adm, _ := client.New(ts.URL, rootUser, rootPass, "us-east-1")
	c := s3c(ts.URL, rootUser, rootPass)

	// Pool 1 becomes COLD.
	if err := adm.Admin(ctx, http.MethodPut, "/pools/1", nil, map[string]string{"class": "cold"}, nil); err == nil || !strings.Contains(err.Error(), "InvalidStorageClass") {
		t.Fatalf("a lowercase class: %v", err)
	}
	var pools struct {
		Pools []struct {
			Index int    `json:"index"`
			Class string `json:"class"`
		} `json:"pools"`
	}
	if err := adm.Admin(ctx, http.MethodPut, "/pools/1", nil, map[string]string{"class": "COLD"}, &pools); err != nil {
		t.Fatal(err)
	}
	if len(pools.Pools) != 2 || pools.Pools[0].Class != "STANDARD" || pools.Pools[1].Class != "COLD" {
		t.Fatalf("pools: %+v", pools)
	}

	b := aws.String("logs")
	if _, err := c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: b}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{Bucket: b,
		VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled}}); err != nil {
		t.Fatal(err)
	}
	put := func(key, body string, class types.StorageClass) error {
		_, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String(key), Body: strings.NewReader(body), StorageClass: class})
		return err
	}
	class := func(key string) types.StorageClass {
		t.Helper()
		out, err := c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: b, Key: aws.String(key)})
		if err != nil {
			t.Fatalf("head %s: %v", key, err)
		}
		return out.StorageClass
	}
	if err := put("plain.txt", "plain", ""); err != nil {
		t.Fatal(err)
	}
	if err := put("frozen.txt", "frozen", "COLD"); err != nil {
		t.Fatal(err)
	}
	if err := put("x.txt", "x", "GLACIER"); err == nil || !strings.Contains(err.Error(), "InvalidStorageClass") {
		t.Fatalf("a class no pool has: %v", err)
	}
	if class("plain.txt") != "" || class("frozen.txt") != "COLD" {
		t.Fatalf("classes: %q %q", class("plain.txt"), class("frozen.txt"))
	}
	list, err := c.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: b})
	if err != nil || len(list.Contents) != 2 || list.Contents[0].StorageClass != "COLD" || list.Contents[1].StorageClass != "STANDARD" {
		t.Fatalf("listing: %+v %v", list, err)
	}

	// A bundle indexed while in the fast pool.
	page := `{"url":"https://a.example/1","text":"今月の請求書を送ります"}` + "\n"
	for i := 0; i < 2; i++ { // two versions
		if err := put("pages/1.jsonl", page, ""); err != nil {
			t.Fatal(err)
		}
	}
	bundle := map[string]any{"match": "pages/*.jsonl", "key": "url", "fields": map[string]string{"body": "text"}}
	if err := adm.Admin(ctx, http.MethodPut, "/text-index/logs", nil, map[string]any{"bundles": []any{bundle}}, nil); err != nil {
		t.Fatal(err)
	}
	find := func() string {
		t.Helper()
		deadline := time.Now().Add(60 * time.Second)
		for {
			var out struct {
				Objects []struct {
					Key       string `json:"key"`
					Documents []struct {
						Snippets []struct {
							Text string `json:"text"`
						} `json:"snippets"`
					} `json:"documents"`
				} `json:"objects"`
			}
			err := adm.Admin(ctx, http.MethodPost, "/search", nil, map[string]any{"bucket": "logs", "q": "text:請求書"}, &out)
			if err == nil && len(out.Objects) == 1 && len(out.Objects[0].Documents) == 1 && len(out.Objects[0].Documents[0].Snippets) > 0 {
				return out.Objects[0].Key + " " + out.Objects[0].Documents[0].Snippets[0].Text
			}
			if time.Now().After(deadline) {
				t.Fatalf("search: %+v %v", out, err)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	before := find()

	// Lifecycle: a class no pool has is refused; COLD after a day.
	rule := func(sc types.TransitionStorageClass) error {
		_, err := c.PutBucketLifecycleConfiguration(ctx, &s3.PutBucketLifecycleConfigurationInput{Bucket: b,
			LifecycleConfiguration: &types.BucketLifecycleConfiguration{Rules: []types.LifecycleRule{
				{ID: aws.String("cold"), Status: types.ExpirationStatusEnabled, Filter: &types.LifecycleRuleFilter{Prefix: aws.String("pages/")},
					Transitions: []types.Transition{{Days: aws.Int32(1), StorageClass: sc}}},
			}}})
		return err
	}
	if err := rule("GLACIER"); err == nil || !strings.Contains(err.Error(), "InvalidStorageClass") {
		t.Fatalf("a Transition to a class no pool has: %v", err)
	}
	if err := rule("COLD"); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	var st map[string]any
	if err := adm.Admin(ctx, http.MethodPost, "/lifecycle/run?at="+at, nil, nil, &st); err != nil {
		t.Fatal(err)
	}
	if st["transitioned"] != float64(1) {
		t.Fatalf("lifecycle: %v", st)
	}
	if class("pages/1.jsonl") != "COLD" || class("plain.txt") != "" {
		t.Fatal("the bundle did not move")
	}
	vs, err := c.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: b, Prefix: aws.String("pages/")})
	if err != nil || len(vs.Versions) != 2 || vs.Versions[1].StorageClass != "COLD" {
		t.Fatalf("versions: %+v %v", vs, err)
	}
	if got := find(); got != before {
		t.Fatalf("search after the move: %q, want %q", got, before)
	}
	if body := get(t, c, "logs", "pages/1.jsonl"); string(body) != page {
		t.Fatalf("read after the move: %q", body)
	}

	// Copying the object onto itself with a class moves it back.
	if _, err := c.CopyObject(ctx, &s3.CopyObjectInput{Bucket: b, Key: aws.String("pages/1.jsonl"),
		CopySource: aws.String("logs/pages/1.jsonl"), StorageClass: types.StorageClassStandard}); err != nil {
		t.Fatal(err)
	}
	if class("pages/1.jsonl") != "" {
		t.Fatal("the copy did not move the key back")
	}
	if vs, _ := c.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: b, Prefix: aws.String("pages/")}); len(vs.Versions) != 3 {
		t.Fatalf("versions after the copy: %d", len(vs.Versions))
	}
	// And to COLD.
	if _, err := c.CopyObject(ctx, &s3.CopyObjectInput{Bucket: b, Key: aws.String("plain.txt"),
		CopySource: aws.String("logs/plain.txt"), StorageClass: "COLD"}); err != nil {
		t.Fatal(err)
	}
	if class("plain.txt") != "COLD" {
		t.Fatal("the copy did not move the key to COLD")
	}
}
