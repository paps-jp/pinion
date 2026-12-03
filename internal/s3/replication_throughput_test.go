// SPDX-License-Identifier: MIT OR Apache-2.0

package s3_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/server"
)

// replStatus is the part of GET /replication/status the tests read.
type replStatus struct {
	Targets []struct {
		ID        string  `json:"id"`
		Queued    int     `json:"queued"`
		Completed int64   `json:"completed"`
		Deferred  int64   `json:"deferred"`
		Retrying  int     `json:"retrying"`
		Workers   int     `json:"workers"`
		AvgOpenMs float64 `json:"avgOpenMs"`
		AvgSendMs float64 `json:"avgSendMs"`
		AvgMarkMs float64 `json:"avgMarkMs"`
	} `json:"targets"`
	Resyncs []replResync `json:"resyncs"`
}

// replResync is the answer of POST /replication/resync and an entry of
// "resyncs" in the status.
type replResync struct {
	Bucket  string `json:"bucket"`
	State   string `json:"state"`
	Scanned int64  `json:"scanned"`
	Queued  int64  `json:"queued"`
	After   string `json:"after"`
	Error   string `json:"error"`
}

// slowDest is a destination that takes a fixed time for every object write
// and records how it was used.
type slowDest struct {
	h     http.Handler
	delay time.Duration
	// gate, when set, holds object writes until it is closed.
	gate chan struct{}
	down atomic.Bool
	// failKey, when set to a string, fails the writes of keys that contain
	// it (the destination works for every other key).
	failKey atomic.Value
	// refused counts the object writes answered with an error.
	refused  atomic.Int64
	inFlight atomic.Int32
	maxSeen  atomic.Int32
	puts     atomic.Int64
	conns    atomic.Int64
}

func (d *slowDest) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	put := r.Method == http.MethodPut && strings.Count(strings.Trim(r.URL.Path, "/"), "/") >= 1
	if d.down.Load() {
		if put {
			d.refused.Add(1)
		}
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	if k, _ := d.failKey.Load().(string); put && k != "" && strings.Contains(r.URL.Path, k) {
		d.refused.Add(1)
		http.Error(w, "refused", http.StatusInternalServerError)
		return
	}
	if put {
		n := d.inFlight.Add(1)
		for {
			m := d.maxSeen.Load()
			if n <= m || d.maxSeen.CompareAndSwap(m, n) {
				break
			}
		}
		d.puts.Add(1)
		if d.gate != nil {
			<-d.gate
		}
		time.Sleep(d.delay)
		defer d.inFlight.Add(-1)
	}
	d.h.ServeHTTP(w, r)
}

// replPair starts a destination behind d and a single-drive source that
// replicates bucket "prod" to its bucket "offsite". It returns the source
// client, its admin client and its data directory.
func replPair(t *testing.T, ctx context.Context, d *slowDest, cfg server.Config) (*s3.Client, *s3.Client, *client.Client, string) {
	t.Helper()
	return replPairTB(t, ctx, d, cfg)
}

func replPairTB(t testing.TB, ctx context.Context, d *slowDest, cfg server.Config) (*s3.Client, *s3.Client, *client.Client, string) {
	t.Helper()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	dstInst, err := server.New(ctx, server.Config{Drives: []string{t.TempDir()}, RootUser: "dstadmin", RootPassword: "dstpassword1",
		Region: "us-east-1", Log: quiet})
	if err != nil {
		t.Fatal(err)
	}
	d.h = dstInst.Handler
	dst := httptest.NewUnstartedServer(d)
	dst.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			d.conns.Add(1)
		}
	}
	dst.Start()
	t.Cleanup(dst.Close)
	dc := userClient(dst.URL, "dstadmin", "dstpassword1")
	if _, err := dc.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("offsite")}); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	_, c, adm := startSource(t, ctx, dir, cfg)
	if _, err := c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("prod")}); err != nil {
		t.Fatal(err)
	}
	c.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{Bucket: aws.String("prod"),
		VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled}})
	if err := adm.Admin(ctx, http.MethodPost, "/replication/targets", nil, map[string]any{
		"id": "dr-site", "endpoint": dst.URL, "bucket": "offsite", "accessKey": "dstadmin", "secretKey": "dstpassword1"}, nil); err != nil {
		t.Fatal(err)
	}
	rule := &types.ReplicationConfiguration{Role: aws.String(""), Rules: []types.ReplicationRule{{
		ID: aws.String("all"), Status: types.ReplicationRuleStatusEnabled, Priority: aws.Int32(1),
		Filter:                  &types.ReplicationRuleFilter{Prefix: aws.String("")},
		DeleteMarkerReplication: &types.DeleteMarkerReplication{Status: types.DeleteMarkerReplicationStatusEnabled},
		Destination:             &types.Destination{Bucket: aws.String("arn:pinion:replication::dr-site:offsite")}}}}
	if _, err := c.PutBucketReplication(ctx, &s3.PutBucketReplicationInput{Bucket: aws.String("prod"), ReplicationConfiguration: rule}); err != nil {
		t.Fatal(err)
	}
	return c, dc, adm, dir
}

// startSource starts a single-drive source on dir (a new one, or one a
// stopped server left) and returns it with an S3 and an admin client.
func startSource(t testing.TB, ctx context.Context, dir string, cfg server.Config) (*server.Instance, *s3.Client, *client.Client) {
	t.Helper()
	cfg.Drives, cfg.RootUser, cfg.RootPassword, cfg.Region = []string{dir}, testAK, testSK, "us-east-1"
	cfg.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg.ReplicationBackoff = 50 * time.Millisecond
	src, err := server.New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	src.Start(ctx)
	ts := httptest.NewServer(src.Handler)
	t.Cleanup(ts.Close)
	adm, err := client.New(ts.URL, testAK, testSK, "")
	if err != nil {
		t.Fatal(err)
	}
	return src, userClient(ts.URL, testAK, testSK), adm
}

func targetStatus(t *testing.T, adm *client.Client) (st struct {
	Queued              int
	Completed, Deferred int64
	Workers             int
	AvgSendMs           float64
	Retrying            int
}) {
	t.Helper()
	var out replStatus
	if err := adm.Admin(context.Background(), http.MethodGet, "/replication/status", nil, nil, &out); err != nil || len(out.Targets) != 1 {
		t.Fatalf("replication status: %+v %v", out, err)
	}
	x := out.Targets[0]
	st.Queued, st.Completed, st.Deferred, st.Workers, st.AvgSendMs, st.Retrying = x.Queued, x.Completed, x.Deferred, x.Workers, x.AvgSendMs, x.Retrying
	return st
}

func waitQueue(t *testing.T, adm *client.Client, completed int64) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		st := targetStatus(t, adm)
		if st.Queued == 0 && st.Completed >= completed {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("replication did not finish: %+v, want %d completed", st, completed)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Several senders work on one target at the same time, over connections
// they keep; the versions of a key still arrive in order.
func TestReplicationSendsInParallel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const workers, keys, versions = 8, 40, 3
	d := &slowDest{delay: 40 * time.Millisecond}
	c, dc, adm, _ := replPair(t, ctx, d, server.Config{ReplicationWorkers: workers})
	connsBefore := d.conns.Load()

	for v := 0; v < versions; v++ {
		for k := 0; k < keys; k++ {
			key := fmt.Sprintf("face/%03d.jpg", k)
			if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("prod"), Key: aws.String(key),
				Body: strings.NewReader(fmt.Sprintf("%s version %d", key, v))}); err != nil {
				t.Fatal(err)
			}
		}
	}
	waitQueue(t, adm, keys*versions)

	if got := d.puts.Load(); got != keys*versions {
		t.Fatalf("the destination received %d writes, want %d", got, keys*versions)
	}
	if m := d.maxSeen.Load(); m < 2 || m > workers {
		t.Fatalf("at most %d writes were in flight at once, want 2 to %d", m, workers)
	}
	// One connection per sender (a few more are tolerated for retries of the
	// HTTP client); the old code opened one per version.
	if n := d.conns.Load() - connsBefore; n > workers+4 {
		t.Fatalf("%d connections for %d versions with %d senders", n, keys*versions, workers)
	}
	for k := 0; k < keys; k++ {
		key := fmt.Sprintf("face/%03d.jpg", k)
		want := fmt.Sprintf("%s version %d", key, versions-1)
		if got := string(getBody(t)(dc.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("offsite"), Key: aws.String(key)}))); got != want {
			t.Fatalf("%s on the destination is %q, want %q (versions out of order)", key, got, want)
		}
		waitStatus(t, c, "prod", key, "COMPLETED")
	}
	st := targetStatus(t, adm)
	if st.Workers != workers || st.Deferred != 0 {
		t.Fatalf("status: %+v", st)
	}
	if st.AvgSendMs < float64(d.delay.Milliseconds()) {
		t.Fatalf("average send time %.1f ms is below the destination's delay of %v", st.AvgSendMs, d.delay)
	}
}

// A full queue takes no more versions: they stay PENDING, the queue does not
// grow, and a resync replicates them once there is room.
func TestReplicationQueueLimit(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const limit, total = 3, 10
	d := &slowDest{}
	c, dc, adm, _ := replPair(t, ctx, d, server.Config{ReplicationWorkers: 2, ReplicationQueueLimit: limit})

	d.down.Store(true)
	for i := 0; i < total; i++ {
		if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("prod"), Key: aws.String(fmt.Sprintf("k%02d", i)),
			Body: strings.NewReader("body")}); err != nil {
			t.Fatal(err)
		}
	}
	st := targetStatus(t, adm)
	if st.Queued != limit || st.Deferred != total-limit || st.Completed != 0 {
		t.Fatalf("with the destination down: %+v, want %d queued and %d deferred", st, limit, total-limit)
	}

	d.down.Store(false)
	waitQueue(t, adm, limit)
	replicated := 0
	for i := 0; i < total; i++ {
		key := fmt.Sprintf("k%02d", i)
		h, err := c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("prod"), Key: aws.String(key)})
		if err != nil {
			t.Fatal(err)
		}
		switch h.ReplicationStatus {
		case types.ReplicationStatusCompleted:
			replicated++
			if !exists(dc, "offsite", key) {
				t.Fatalf("%s is COMPLETED but not on the destination", key)
			}
		case types.ReplicationStatusPending:
			if exists(dc, "offsite", key) {
				t.Fatalf("%s is PENDING but on the destination", key)
			}
		default:
			t.Fatalf("%s: replication status %q", key, h.ReplicationStatus)
		}
	}
	if replicated != limit {
		t.Fatalf("%d versions replicated, want the %d that were queued", replicated, limit)
	}

	var rs map[string]any
	if err := adm.Admin(ctx, http.MethodPost, "/replication/resync?bucket=prod", nil, nil, &rs); err != nil || rs["queued"].(float64) != total-limit {
		t.Fatalf("resync: %v %v, want %d queued", rs, err, total-limit)
	}
	waitQueue(t, adm, total)
	for i := 0; i < total; i++ {
		key := fmt.Sprintf("k%02d", i)
		waitStatus(t, c, "prod", key, "COMPLETED")
		if !exists(dc, "offsite", key) {
			t.Fatalf("%s is not on the destination after the resync", key)
		}
	}
}

// A rule whose target is not registered (kept from another server, or the
// target was removed) queues nothing: the version is PENDING and no file is
// written for it.
func TestReplicationRuleWithoutTarget(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := &slowDest{}
	c, dc, adm, dir := replPair(t, ctx, d, server.Config{})
	if err := adm.Admin(ctx, http.MethodDelete, "/replication/targets/dr-site", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("prod"), Key: aws.String("orphan"), Body: strings.NewReader("x")}); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, c, "prod", "orphan", "PENDING")
	// Removing the target removed its queue; queueing a task would make the
	// directory again.
	qdir := filepath.Join(dir, ".pinion.sys", "replication", "dr-site")
	if _, err := os.Stat(qdir); !os.IsNotExist(err) {
		t.Fatalf("a task was queued for a target that does not exist (%s: %v)", qdir, err)
	}
	if exists(dc, "offsite", "orphan") {
		t.Fatal("replicated without a target")
	}

	// Registering the target again makes new versions flow; the one written
	// in between is copied by a resync.
	if err := adm.Admin(ctx, http.MethodPost, "/replication/targets", nil, map[string]any{
		"id": "dr-site", "endpoint": strings.TrimSuffix(d.url(t, dc), "/"), "bucket": "offsite", "accessKey": "dstadmin", "secretKey": "dstpassword1"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("prod"), Key: aws.String("after"), Body: strings.NewReader("y")}); err != nil {
		t.Fatal(err)
	}
	waitStatus(t, c, "prod", "after", "COMPLETED")
	var rs map[string]any
	if err := adm.Admin(ctx, http.MethodPost, "/replication/resync?bucket=prod", nil, nil, &rs); err != nil || rs["queued"].(float64) != 1 {
		t.Fatalf("resync: %v %v", rs, err)
	}
	waitStatus(t, c, "prod", "orphan", "COMPLETED")
}

// url returns the endpoint of the destination the client talks to.
func (d *slowDest) url(t *testing.T, dc *s3.Client) string {
	t.Helper()
	return aws.ToString(dc.Options().BaseEndpoint)
}
