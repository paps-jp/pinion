// SPDX-License-Identifier: MIT OR Apache-2.0

package server_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/server"
)

// A pool in the cold tier (HDDs) takes no new object; a lifecycle
// Transition moves old ones there, HEAD tells, and the tier outlives a
// restart.
func TestColdTierTransition(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	base := filepath.ToSlash(t.TempDir())
	var paths []string
	for d := 1; d <= 8; d++ {
		paths = append(paths, fmt.Sprintf("%s/d%d", base, d))
	}
	start := func(drives []string, groups []int) (*server.Instance, *httptest.Server) {
		t.Helper()
		in, err := server.New(ctx, server.Config{Drives: drives, DriveGroups: groups, RootUser: rootUser, RootPassword: rootPass, Region: "us-east-1", Log: testLog()})
		if err != nil {
			t.Fatal(err)
		}
		hs := httptest.NewServer(in.Handler)
		in.Start(ctx)
		return in, hs
	}
	in, hs := start(paths[:4], nil)
	hs.Close()
	in.Close()
	in, hs = start(paths, []int{4, 4}) // a second pool: the HDDs
	cl := s3.New(s3.Options{Region: "us-east-1", BaseEndpoint: aws.String(hs.URL), UsePathStyle: true,
		Credentials: credentials.NewStaticCredentialsProvider(rootUser, rootPass, "")})
	adm, err := client.New(hs.URL, rootUser, rootPass, "us-east-1")
	if err != nil {
		t.Fatal(err)
	}
	type pools struct {
		Pools []struct {
			Index   int    `json:"index"`
			Objects int64  `json:"objects"`
			Tier    string `json:"tier"`
		} `json:"pools"`
	}
	var ps pools
	if err := adm.Admin(ctx, http.MethodPost, "/pools/1/tier?tier=cold", nil, nil, &ps); err != nil {
		t.Fatalf("tier: %v", err)
	}
	if ps.Pools[1].Tier != "cold" {
		t.Fatalf("pools: %+v", ps.Pools)
	}
	// The last standard pool cannot go cold.
	if err := adm.Admin(ctx, http.MethodPost, "/pools/0/tier?tier=cold", nil, nil, nil); err == nil {
		t.Fatal("every pool went cold")
	}
	if _, err := cl.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("logs")}); err != nil {
		t.Fatal(err)
	}
	body := func(i int) []byte { return bytes.Repeat([]byte(fmt.Sprintf("log %d ", i)), 4000) }
	for i := 0; i < 20; i++ {
		key := fmt.Sprintf("old/%02d", i)
		if i >= 10 {
			key = fmt.Sprintf("new/%02d", i)
		}
		if _, err := cl.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("logs"), Key: aws.String(key), Body: bytes.NewReader(body(i))}); err != nil {
			t.Fatal(err)
		}
	}
	count := func() (hot, cold int64) {
		t.Helper()
		var ps pools
		if err := adm.Admin(ctx, http.MethodGet, "/pools", nil, nil, &ps); err != nil {
			t.Fatal(err)
		}
		return ps.Pools[0].Objects, ps.Pools[1].Objects
	}
	if hot, cold := count(); hot != 20 || cold != 0 {
		t.Fatalf("before: %d standard, %d cold", hot, cold)
	}
	rule := `<LifecycleConfiguration><Rule><ID>to-hdd</ID><Status>Enabled</Status><Filter><Prefix>old/</Prefix></Filter>` +
		`<Transition><Days>1</Days><StorageClass>COLD</StorageClass></Transition></Rule></LifecycleConfiguration>`
	if err := adm.PutLifecycle(ctx, "logs", []byte(rule)); err != nil {
		t.Fatalf("put lifecycle: %v", err)
	}
	at := time.Now().Add(72 * time.Hour).UTC().Format(time.RFC3339)
	var st struct {
		Transitioned int `json:"transitioned"`
	}
	if err := adm.Admin(ctx, http.MethodPost, "/lifecycle/run?at="+at, nil, nil, &st); err != nil {
		t.Fatal(err)
	}
	if st.Transitioned != 10 {
		t.Fatalf("transitioned %d", st.Transitioned)
	}
	if hot, cold := count(); hot != 10 || cold != 10 {
		t.Fatalf("after: %d standard, %d cold", hot, cold)
	}
	head, err := cl.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("logs"), Key: aws.String("old/03")})
	if err != nil || string(head.StorageClass) != "COLD" {
		t.Fatalf("head old/03: %v %v", head.StorageClass, err)
	}
	if got := get(t, cl, "logs", "old/03"); !bytes.Equal(got, body(3)) {
		t.Fatal("old/03 differs after the transition")
	}
	head, err = cl.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("logs"), Key: aws.String("new/13")})
	if err != nil || head.StorageClass != "" {
		t.Fatalf("head new/13: %v %v", head.StorageClass, err)
	}

	// After a restart the pool is still cold.
	hs.Close()
	in.Close()
	in, hs = start(paths, []int{4, 4})
	defer func() { hs.Close(); in.Close() }()
	adm, _ = client.New(hs.URL, rootUser, rootPass, "us-east-1")
	if err := adm.Admin(ctx, http.MethodGet, "/pools", nil, nil, &ps); err != nil || ps.Pools[1].Tier != "cold" {
		t.Fatalf("after restart: %+v %v", ps.Pools, err)
	}
}
