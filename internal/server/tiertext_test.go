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

// Text search across the cold tier: a bundle indexed in the fast pool is
// found the same way after a lifecycle Transition moves it, with its
// versions, to the cold pool, and a version written there is indexed too.
func TestTextSearchColdTier(t *testing.T) {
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
	if err := adm.Admin(ctx, http.MethodPost, "/pools/1/tier?tier=cold", nil, nil, nil); err != nil {
		t.Fatal(err)
	}

	b := aws.String("logs")
	if _, err := c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: b}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{Bucket: b,
		VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled}}); err != nil {
		t.Fatal(err)
	}
	put := func(key, body string) {
		t.Helper()
		if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: b, Key: aws.String(key), Body: strings.NewReader(body)}); err != nil {
			t.Fatal(err)
		}
	}
	class := func(key string) types.StorageClass {
		t.Helper()
		out, err := c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: b, Key: aws.String(key)})
		if err != nil {
			t.Fatalf("head %s: %v", key, err)
		}
		return out.StorageClass
	}

	// A bundle indexed while in the fast pool.
	page := `{"url":"https://a.example/1","text":"今月の請求書を送ります"}` + "\n"
	put("pages/1.jsonl", page)
	put("pages/1.jsonl", page) // two versions
	bundle := map[string]any{"match": "pages/*.jsonl", "key": "url", "fields": map[string]string{"body": "text"}}
	if err := adm.Admin(ctx, http.MethodPut, "/text-index/logs", nil, map[string]any{"bundles": []any{bundle}}, nil); err != nil {
		t.Fatal(err)
	}
	find := func(q string) string {
		t.Helper()
		deadline := time.Now().Add(60 * time.Second)
		for {
			var out struct {
				Objects []struct {
					Key       string `json:"key"`
					Documents []struct {
						Snippets []struct {
							Parts []struct {
								Text string `json:"text"`
							} `json:"parts"`
						} `json:"snippets"`
					} `json:"documents"`
				} `json:"objects"`
			}
			err := adm.Admin(ctx, http.MethodPost, "/search", nil, map[string]any{"bucket": "logs", "q": q}, &out)
			if err == nil && len(out.Objects) == 1 && len(out.Objects[0].Documents) == 1 && len(out.Objects[0].Documents[0].Snippets) > 0 {
				var all []string
				for _, sn := range out.Objects[0].Documents[0].Snippets {
					for _, p := range sn.Parts {
						all = append(all, p.Text)
					}
				}
				return out.Objects[0].Key + " " + strings.Join(all, "|")
			}
			if time.Now().After(deadline) {
				t.Fatalf("search %s: %+v %v", q, out, err)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	before := find("text:請求書")
	if !strings.Contains(before, "請求書") {
		t.Fatalf("search: %q", before)
	}

	// The bundle moves to the cold pool after a day.
	rule := `<LifecycleConfiguration><Rule><ID>cold</ID><Status>Enabled</Status><Filter><Prefix>pages/</Prefix></Filter>` +
		`<Transition><Days>1</Days><StorageClass>COLD</StorageClass></Transition></Rule></LifecycleConfiguration>`
	if err := adm.PutLifecycle(ctx, "logs", []byte(rule)); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	var st struct {
		Transitioned int `json:"transitioned"`
	}
	if err := adm.Admin(ctx, http.MethodPost, "/lifecycle/run?at="+at, nil, nil, &st); err != nil {
		t.Fatal(err)
	}
	if st.Transitioned != 1 || class("pages/1.jsonl") != "COLD" {
		t.Fatalf("transition: %d %q", st.Transitioned, class("pages/1.jsonl"))
	}
	vs, err := c.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: b, Prefix: aws.String("pages/")})
	if err != nil || len(vs.Versions) != 2 {
		t.Fatalf("versions: %+v %v", vs, err)
	}
	if got := find("text:請求書"); got != before {
		t.Fatalf("search after the move: %q, want %q", got, before)
	}
	if body := get(t, c, "logs", "pages/1.jsonl"); string(body) != page {
		t.Fatalf("read after the move: %q", body)
	}

	// A new version, written where the key is, is indexed as before.
	put("pages/1.jsonl", `{"url":"https://a.example/1","text":"来月の見積書を送ります"}`+"\n")
	if class("pages/1.jsonl") != "COLD" {
		t.Fatal("the key left the cold pool")
	}
	if got := find("text:見積書"); !strings.Contains(got, "見積書") {
		t.Fatalf("search the new version: %q", got)
	}
}
