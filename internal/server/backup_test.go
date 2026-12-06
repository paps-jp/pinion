// SPDX-License-Identifier: MIT OR Apache-2.0

package server_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/server"
)

// backupServer is a single-drive server for the backup tests.
type backupServer struct {
	inst *server.Instance
	hs   *httptest.Server
	c    *client.Client
}

func startBackupServer(t *testing.T, tlsOn bool, tune ...func(*server.Config)) *backupServer {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	hs := httptest.NewUnstartedServer(nil)
	cfg := server.Config{Drives: []string{t.TempDir()}, RootUser: rootUser, RootPassword: rootPass, Region: "us-east-1",
		Address: hs.Listener.Addr().String(), PairingPort: -1, BackupEvery: 200 * time.Millisecond,
		ReplicationBackoff: 50 * time.Millisecond, Log: testLog()}
	if tlsOn {
		hs.StartTLS()
		cfg.TLSCert = hs.Certificate().Raw
	}
	for _, f := range tune {
		f(&cfg)
	}
	inst, err := server.New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	hs.Config.Handler = inst.Handler
	if !tlsOn {
		hs.Start()
	}
	inst.Start(ctx)
	t.Cleanup(func() {
		hs.Close()
		inst.Close()
	})
	c, err := client.New(hs.URL, rootUser, rootPass, "us-east-1")
	if err != nil {
		t.Fatal(err)
	}
	if tlsOn {
		c.HTTP = hs.Client()
	}
	return &backupServer{inst: inst, hs: hs, c: c}
}

type codeReply struct {
	Code string   `json:"code"`
	URLs []string `json:"urls"`
}

type linkReply struct {
	ID      string `json:"id"`
	Peer    string `json:"peer"`
	Pinned  bool   `json:"pinned"`
	Buckets []struct {
		Source, Bucket, State, LastError, Pending string
		Completed                                 int64
	} `json:"buckets"`
}

type receiveReply struct {
	Links []struct {
		ID, Source, Stopped string
		Buckets             []struct{ Source, Bucket string }
	} `json:"links"`
}

func (s *backupServer) newCode(t *testing.T) string {
	t.Helper()
	var cr codeReply
	if err := s.c.Admin(context.Background(), http.MethodPost, "/backup/receive/code", nil, nil, &cr); err != nil {
		t.Fatal(err)
	}
	if len(cr.Code) != 19 {
		t.Fatalf("code %+v", cr)
	}
	return cr.Code
}

func (s *backupServer) receiving(t *testing.T) receiveReply {
	t.Helper()
	var rr receiveReply
	if err := s.c.Admin(context.Background(), http.MethodGet, "/backup/receive", nil, nil, &rr); err != nil {
		t.Fatal(err)
	}
	return rr
}

func (s *backupServer) links(t *testing.T) []linkReply {
	t.Helper()
	var out struct {
		Links []linkReply `json:"links"`
	}
	if err := s.c.Admin(context.Background(), http.MethodGet, "/backup/links", nil, nil, &out); err != nil {
		t.Fatal(err)
	}
	return out.Links
}

func put(t *testing.T, c *client.Client, bucket, key, body string) {
	t.Helper()
	if _, err := c.Put(context.Background(), bucket, key, strings.NewReader(body), int64(len(body)), "text/plain"); err != nil {
		t.Fatal(err)
	}
}

func waitFor(t *testing.T, what string, d time.Duration, f func() bool) {
	t.Helper()
	for deadline := time.Now().Add(d); !f(); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
	}
}

func exists(c *client.Client, bucket, key string) bool {
	_, err := c.Stat(context.Background(), bucket, key)
	return err == nil
}

func TestBackupByCode(t *testing.T) {
	ctx := context.Background()
	src, dst := startBackupServer(t, false), startBackupServer(t, false)
	for _, b := range []string{"photos", "docs", "private"} {
		if err := src.c.MakeBucket(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	if err := dst.c.MakeBucket(ctx, "docs"); err != nil { // taken on the receiver
		t.Fatal(err)
	}
	put(t, src.c, "photos", "old.txt", "written before the backup")
	put(t, src.c, "docs", "a.txt", "a")

	// A wrong code is refused.
	code := dst.newCode(t)
	var hello struct {
		Name    string   `json:"name"`
		Buckets []string `json:"buckets"`
	}
	wrong := "ZZZZ-ZZZZ-ZZZZ-ZZZZ"
	err := src.c.Admin(ctx, http.MethodPost, "/backup/links/hello", nil, map[string]string{"code": dst.hs.URL + " " + wrong}, &hello)
	var ae *client.APIError
	if !errors.As(err, &ae) || ae.Code != "BadCode" {
		t.Fatalf("wrong code: %v", err)
	}
	// The right one (with the address pasted in front).
	if err := src.c.Admin(ctx, http.MethodPost, "/backup/links/hello", nil, map[string]string{"code": dst.hs.URL + " " + code}, &hello); err != nil {
		t.Fatal(err)
	}
	if hello.Name == "" || strings.Join(hello.Buckets, ",") != "docs,photos,private" {
		t.Fatalf("hello: %+v", hello)
	}
	var lr linkReply
	if err := src.c.Admin(ctx, http.MethodPost, "/backup/links", nil, map[string]any{
		"code": strings.ToLower(code), "address": dst.hs.URL, "buckets": []string{"photos", "docs"}, "future": true,
	}, &lr); err != nil {
		t.Fatal(err)
	}
	if lr.Pinned || len(lr.Buckets) != 2 {
		t.Fatalf("link: %+v", lr)
	}
	// The code is used up.
	if err := src.c.Admin(ctx, http.MethodPost, "/backup/links/hello", nil, map[string]string{"code": code, "address": dst.hs.URL}, &hello); err == nil {
		t.Fatal("a used code still answers")
	}

	rr := dst.receiving(t)
	if len(rr.Links) != 1 || len(rr.Links[0].Buckets) != 2 {
		t.Fatalf("receiving: %+v", rr)
	}
	to := map[string]string{}
	for _, b := range rr.Links[0].Buckets {
		to[b.Source] = b.Bucket
	}
	if to["photos"] != "photos" || !strings.HasPrefix(to["docs"], "docs-") {
		t.Fatalf("bucket names on the receiver: %v", to)
	}
	if v, err := dst.c.Versioning(ctx, to["docs"]); err != nil || v != "Enabled" {
		t.Fatalf("versioning of %s: %q %v", to["docs"], v, err)
	}

	// What was there and what is written now arrive.
	put(t, src.c, "photos", "new.txt", "written after")
	waitFor(t, "objects on the receiver", 20*time.Second, func() bool {
		return exists(dst.c, "photos", "old.txt") && exists(dst.c, "photos", "new.txt") && exists(dst.c, to["docs"], "a.txt")
	})
	// Deletions are not sent: the backup keeps the object.
	if err := src.c.Delete(ctx, "photos", "old.txt"); err != nil {
		t.Fatal(err)
	}
	put(t, src.c, "photos", "after-delete.txt", "x")
	waitFor(t, "a write after the delete", 20*time.Second, func() bool { return exists(dst.c, "photos", "after-delete.txt") })
	if !exists(dst.c, "photos", "old.txt") {
		t.Fatal("a deletion reached the backup")
	}
	// The link's user writes only into its buckets.
	if dst.c.MakeBucket(ctx, "other") != nil {
		t.Fatal("make bucket")
	}

	// A bucket created later is sent too (future); "private" was left out.
	if err := src.c.MakeBucket(ctx, "music"); err != nil {
		t.Fatal(err)
	}
	put(t, src.c, "music", "song.txt", "la")
	waitFor(t, "the new bucket on the receiver", 20*time.Second, func() bool { return exists(dst.c, "music", "song.txt") })
	for _, l := range src.links(t) {
		for _, b := range l.Buckets {
			if b.Source == "private" {
				t.Fatalf("a bucket left out is sent: %+v", l)
			}
		}
	}

	// The receiver stops: the sender reports failures.
	if err := dst.c.Admin(ctx, http.MethodDelete, "/backup/receive/"+rr.Links[0].ID, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	put(t, src.c, "photos", "refused.txt", "y")
	waitFor(t, "the sender sees the refusal", 20*time.Second, func() bool {
		for _, l := range src.links(t) {
			for _, b := range l.Buckets {
				if b.Source == "photos" && b.State == "failing" && b.LastError != "" {
					return true
				}
			}
		}
		return false
	})
	if exists(dst.c, "photos", "refused.txt") {
		t.Fatal("a write arrived after receiving stopped")
	}
	if rr := dst.receiving(t); rr.Links[0].Stopped != "here" {
		t.Fatalf("stopped: %+v", rr)
	}

	// The sender removes the link: no rule or target is left.
	if err := src.c.Admin(ctx, http.MethodDelete, "/backup/links/"+lr.ID, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if ls := src.links(t); len(ls) != 0 {
		t.Fatalf("links after removal: %+v", ls)
	}
	if st := src.inst.Replication.Status(); len(st) != 0 {
		t.Fatalf("targets after removal: %+v", st)
	}
}

func TestBackupSenderLeaves(t *testing.T) {
	ctx := context.Background()
	src, dst := startBackupServer(t, false), startBackupServer(t, false)
	if err := src.c.MakeBucket(ctx, "photos"); err != nil {
		t.Fatal(err)
	}
	code := dst.newCode(t)
	var lr linkReply
	if err := src.c.Admin(ctx, http.MethodPost, "/backup/links", nil, map[string]any{
		"code": code, "address": dst.hs.URL, "buckets": []string{"photos"},
	}, &lr); err != nil {
		t.Fatal(err)
	}
	rr := dst.receiving(t)
	if len(rr.Links) != 1 || rr.Links[0].Stopped != "" {
		t.Fatalf("receiving: %+v", rr)
	}
	if err := src.c.Admin(ctx, http.MethodDelete, "/backup/links/"+lr.ID, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if rr := dst.receiving(t); rr.Links[0].Stopped != "sender" {
		t.Fatalf("after the sender left: %+v", rr)
	}
	if users := dst.inst.IAM.ListUsers(); len(users) != 0 {
		t.Fatalf("the link's user is left: %+v", users)
	}
}

func TestBackupTLSPinned(t *testing.T) {
	ctx := context.Background()
	src, dst := startBackupServer(t, false), startBackupServer(t, true)
	if err := src.c.MakeBucket(ctx, "photos"); err != nil {
		t.Fatal(err)
	}
	put(t, src.c, "photos", "a.txt", "over TLS")
	code := dst.newCode(t)
	// No scheme: HTTPS is tried first.
	addr := strings.TrimPrefix(dst.hs.URL, "https://")
	var lr linkReply
	if err := src.c.Admin(ctx, http.MethodPost, "/backup/links", nil, map[string]any{
		"code": code, "address": addr, "buckets": []string{"photos"},
	}, &lr); err != nil {
		t.Fatal(err)
	}
	if !lr.Pinned {
		t.Fatalf("the self-signed certificate is not pinned: %+v", lr)
	}
	waitFor(t, "the object over TLS", 20*time.Second, func() bool { return exists(dst.c, "photos", "a.txt") })
	// A receiver whose certificate is not the one it states (something in
	// between answers) is refused.
	other := startBackupServer(t, true, func(c *server.Config) { c.TLSCert = []byte("another certificate") })
	code = other.newCode(t)
	err := src.c.Admin(ctx, http.MethodPost, "/backup/links/hello", nil, map[string]string{"code": code, "address": other.hs.URL}, nil)
	var ae *client.APIError
	if !errors.As(err, &ae) || ae.Code != "Certificate" {
		t.Fatalf("another certificate: %v", err)
	}
}
