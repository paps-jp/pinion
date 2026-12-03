// SPDX-License-Identifier: MIT OR Apache-2.0

package s3_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/minioformat/minioformattest"
	"github.com/paps-jp/pinion/internal/server"
)

func putBody(t *testing.T, c *s3.Client, bucket, key, body string) {
	t.Helper()
	if _, err := c.PutObject(context.Background(), &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String(key), Body: strings.NewReader(body)}); err != nil {
		t.Fatal(err)
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// statusOf returns the replication status of the latest version of a key.
func statusOf(t *testing.T, c *s3.Client, bucket, key string) string {
	t.Helper()
	h, err := c.HeadObject(context.Background(), &s3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	if err != nil {
		t.Fatal(err)
	}
	return string(h.ReplicationStatus)
}

// resync calls POST /replication/resync?bucket=prod with more query
// parameters and returns the answer.
func resync(t *testing.T, adm *client.Client, query string) replResync {
	t.Helper()
	var rs replResync
	if err := adm.Admin(context.Background(), http.MethodPost, "/replication/resync?bucket=prod"+query, nil, nil, &rs); err != nil {
		t.Fatalf("resync %q: %v", query, err)
	}
	return rs
}

func resyncOf(t *testing.T, adm *client.Client, bucket string) replResync {
	t.Helper()
	var out replStatus
	if err := adm.Admin(context.Background(), http.MethodGet, "/replication/status", nil, nil, &out); err != nil {
		t.Fatal(err)
	}
	for _, r := range out.Resyncs {
		if r.Bucket == bucket {
			return r
		}
	}
	t.Fatalf("no resync of %s in the status: %+v", bucket, out.Resyncs)
	return replResync{}
}

// A version the destination refuses is set aside: the versions of other keys
// behind it in the same queue are sent, the later version of its own key
// waits behind it, and both arrive in order once the destination takes them.
func TestReplicationFailedVersionDoesNotBlock(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := &slowDest{}
	d.failKey.Store("bad")
	// One sender: every key shares its queue.
	c, dc, adm, _ := replPair(t, ctx, d, server.Config{ReplicationWorkers: 1})

	putBody(t, c, "prod", "bad", "bad v1")
	for i := 0; i < 6; i++ {
		putBody(t, c, "prod", fmt.Sprintf("good-%d", i), "good")
	}
	putBody(t, c, "prod", "bad", "bad v2")
	for i := 6; i < 9; i++ {
		putBody(t, c, "prod", fmt.Sprintf("good-%d", i), "good")
	}
	waitFor(t, "the nine good versions", func() bool { return targetStatus(t, adm).Completed == 9 })
	for i := 0; i < 9; i++ {
		key := fmt.Sprintf("good-%d", i)
		waitStatus(t, c, "prod", key, "COMPLETED")
		if !exists(dc, "offsite", key) {
			t.Fatalf("%s is not on the destination", key)
		}
	}
	if st := targetStatus(t, adm); st.Queued != 2 || st.Retrying != 2 {
		t.Fatalf("with one key refused: %+v, want its 2 versions queued and set aside", st)
	}
	if exists(dc, "offsite", "bad") {
		t.Fatal("the refused key is on the destination")
	}
	// The second version was never tried: it waits behind the first.
	if got := statusOf(t, c, "prod", "bad"); got != "PENDING" {
		t.Fatalf("the later version of the refused key is %s, want PENDING", got)
	}
	// A version that never succeeds does not make the target look
	// unreachable: new versions are sent without waiting for it.
	time.Sleep(400 * time.Millisecond) // several retries of "bad" (the first delay is 50 ms)
	putBody(t, c, "prod", "late", "late")
	waitStatus(t, c, "prod", "late", "COMPLETED")

	d.failKey.Store("")
	waitQueue(t, adm, 12)
	if got := string(getBody(t)(dc.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("offsite"), Key: aws.String("bad")}))); got != "bad v2" {
		t.Fatalf("the refused key on the destination is %q, want its last version", got)
	}
	if st := targetStatus(t, adm); st.Retrying != 0 {
		t.Fatalf("after the destination took them: %+v", st)
	}
}

// While the destination is down a sender does not work through its queue
// failing every version: after a few failures it tries one version at a
// time, and the rest stay PENDING until the destination is back.
func TestReplicationUnreachableTargetTouchesFewVersions(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const total = 40
	d := &slowDest{}
	c, dc, adm, _ := replPair(t, ctx, d, server.Config{ReplicationWorkers: 1})
	d.down.Store(true)
	for i := 0; i < total; i++ {
		putBody(t, c, "prod", fmt.Sprintf("k%02d", i), "body")
	}
	// 5 failures in a row, then single tries 50, 100, 200, 400 ms apart.
	time.Sleep(time.Second)
	failed, pending := 0, 0
	for i := 0; i < total; i++ {
		switch got := statusOf(t, c, "prod", fmt.Sprintf("k%02d", i)); got {
		case "FAILED":
			failed++
		case "PENDING":
			pending++
		default:
			t.Fatalf("k%02d is %s with the destination down", i, got)
		}
	}
	if failed < 5 || failed > 15 {
		t.Fatalf("%d of %d versions were tried and FAILED in 1 s with the destination down (%d PENDING, %d writes refused), want 5 to 15",
			failed, total, pending, d.refused.Load())
	}
	// (One more version may have been tried since they were counted.)
	if st := targetStatus(t, adm); st.Queued != total || st.Retrying < failed || st.Retrying > failed+2 {
		t.Fatalf("with the destination down: %+v, want %d queued and about %d set aside", st, total, failed)
	}

	d.down.Store(false)
	waitQueue(t, adm, total)
	for i := 0; i < total; i++ {
		key := fmt.Sprintf("k%02d", i)
		waitStatus(t, c, "prod", key, "COMPLETED")
		if !exists(dc, "offsite", key) {
			t.Fatalf("%s is not on the destination", key)
		}
	}
}

// A resync sends what its options select: by replication status, key prefix
// and time of the last change.
func TestReplicationResyncFilters(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := &slowDest{}
	c, dc, adm, _ := replPair(t, ctx, d, server.Config{})
	cfg, err := c.GetBucketReplication(ctx, &s3.GetBucketReplicationInput{Bucket: aws.String("prod")})
	if err != nil {
		t.Fatal(err)
	}

	// old/*: written without a rule, so they have no replication status.
	if _, err := c.DeleteBucketReplication(ctx, &s3.DeleteBucketReplicationInput{Bucket: aws.String("prod")}); err != nil {
		t.Fatal(err)
	}
	putBody(t, c, "prod", "old/1", "x")
	time.Sleep(50 * time.Millisecond)
	since := time.Now().UTC()
	time.Sleep(50 * time.Millisecond)
	putBody(t, c, "prod", "old/2", "x")
	putBody(t, c, "prod", "old/3", "x")
	putBody(t, c, "prod", "other/1", "x")
	cfg.ReplicationConfiguration.Role = aws.String("")
	if _, err := c.PutBucketReplication(ctx, &s3.PutBucketReplicationInput{Bucket: aws.String("prod"), ReplicationConfiguration: cfg.ReplicationConfiguration}); err != nil {
		t.Fatal(err)
	}
	// wait/*: written with the rule but without its target, so PENDING.
	if err := adm.Admin(ctx, http.MethodDelete, "/replication/targets/dr-site", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		putBody(t, c, "prod", fmt.Sprintf("wait/%d", i), "x")
	}
	// A resync needs a target to send to.
	var rs replResync
	if err := adm.Admin(ctx, http.MethodPost, "/replication/resync?bucket=prod", nil, nil, &rs); err == nil {
		t.Fatalf("resync without a registered target: %+v", rs)
	}
	if err := adm.Admin(ctx, http.MethodPost, "/replication/targets", nil, map[string]any{
		"id": "dr-site", "endpoint": strings.TrimSuffix(d.url(t, dc), "/"), "bucket": "offsite", "accessKey": "dstadmin", "secretKey": "dstpassword1"}, nil); err != nil {
		t.Fatal(err)
	}
	onDest := func() string {
		var got []string
		for _, k := range []string{"old/1", "old/2", "old/3", "other/1", "wait/1", "wait/2", "wait/3"} {
			if exists(dc, "offsite", k) {
				got = append(got, k)
			}
		}
		return strings.Join(got, " ")
	}
	step := func(query string, queued, scanned int64, want string) {
		t.Helper()
		rs := resync(t, adm, query)
		if rs.State != "finished" || rs.Queued != queued || rs.Scanned != scanned {
			t.Fatalf("resync %q: %+v, want finished with %d queued of %d keys", query, rs, queued, scanned)
		}
		waitFor(t, "the queue to empty", func() bool { return targetStatus(t, adm).Queued == 0 })
		if got := onDest(); got != want {
			t.Fatalf("after resync %q the destination has [%s], want [%s]", query, got, want)
		}
	}
	for _, bad := range []string{"&status=sent", "&since=yesterday", "&all=1&status=failed", "&wait=-1"} {
		if err := adm.Admin(ctx, http.MethodPost, "/replication/resync?bucket=prod"+bad, nil, nil, &rs); !client.IsCode(err, "InvalidRequest") {
			t.Fatalf("resync %q: %v, want InvalidRequest", bad, err)
		}
	}
	step("&status=pending", 3, 7, "wait/1 wait/2 wait/3")
	step("&prefix=old/&since="+url.QueryEscape(since.Format(time.RFC3339Nano)), 2, 3, "old/2 old/3 wait/1 wait/2 wait/3")
	step("&status=failed,pending", 0, 7, "old/2 old/3 wait/1 wait/2 wait/3")
	step("", 2, 7, "old/1 old/2 old/3 other/1 wait/1 wait/2 wait/3")
	puts := d.puts.Load()
	step("", 0, 7, "old/1 old/2 old/3 other/1 wait/1 wait/2 wait/3")
	step("&all=1&prefix=wait/", 3, 3, "old/1 old/2 old/3 other/1 wait/1 wait/2 wait/3")
	if got := d.puts.Load() - puts; got != 3 {
		t.Fatalf("a resync of everything under wait/ wrote %d objects to the destination, want 3", got)
	}
	if r := resyncOf(t, adm, "prod"); r.State != "finished" || r.Queued != 3 {
		t.Fatalf("the status shows the last resync as %+v", r)
	}
}

// A long resync runs in the background. It keeps the queue short, so the
// versions written meanwhile are still queued; it can be stopped; and a
// restarted server continues it where it was.
func TestReplicationResyncPacesStopsAndContinues(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const total, limit = 60, 10
	d := &slowDest{gate: make(chan struct{})}
	// The destination holds every write until the gate opens. It also opens
	// when the test fails, or closing the destination would wait forever.
	var once sync.Once
	open := func() { once.Do(func() { close(d.gate) }) }
	defer open()
	dir := t.TempDir()
	// replPair makes its own directory; this test needs to start a second
	// server on it, so it sets the pair up by hand around startSource.
	ctx1, stop1 := context.WithCancel(ctx)
	_, dc, _, _ := replPair(t, ctx, d, server.Config{})
	src, c, adm := startSource(t, ctx1, dir, server.Config{ReplicationWorkers: 2, ReplicationQueueLimit: limit})
	if _, err := c.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("prod")}); err != nil {
		t.Fatal(err)
	}
	c.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{Bucket: aws.String("prod"),
		VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled}})
	for i := 0; i < total; i++ {
		putBody(t, c, "prod", fmt.Sprintf("k%03d", i), "body") // no rule yet: no status
	}
	if err := adm.Admin(ctx, http.MethodPost, "/replication/targets", nil, map[string]any{
		"id": "dr-site", "endpoint": strings.TrimSuffix(d.url(t, dc), "/"), "bucket": "offsite", "accessKey": "dstadmin", "secretKey": "dstpassword1"}, nil); err != nil {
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

	// The destination holds every write, so nothing leaves the queue.
	rs := resync(t, adm, "&wait=0")
	if rs.State != "running" {
		t.Fatalf("resync with wait=0: %+v, want running", rs)
	}
	waitFor(t, "the resync to fill its share of the queue", func() bool { return targetStatus(t, adm).Queued >= limit/2 })
	time.Sleep(300 * time.Millisecond)
	if st := targetStatus(t, adm); st.Queued != limit/2 {
		t.Fatalf("a resync filled the queue to %d, want half the limit of %d", st.Queued, limit)
	}
	// A version written now is queued, not left for another resync.
	putBody(t, c, "prod", "live", "live")
	if st := targetStatus(t, adm); st.Deferred != 0 || st.Queued != limit/2+1 {
		t.Fatalf("a write during the resync: %+v, want it queued", st)
	}
	// A second resync is refused; stopping works once.
	var out replResync
	if err := adm.Admin(ctx, http.MethodPost, "/replication/resync?bucket=prod&wait=0", nil, nil, &out); !client.IsCode(err, "ResyncRunning") {
		t.Fatalf("a second resync: %v, want ResyncRunning", err)
	}
	if err := adm.Admin(ctx, http.MethodDelete, "/replication/resync?bucket=prod", nil, nil, &out); err != nil || out.State != "stopped" {
		t.Fatalf("stop: %+v %v", out, err)
	}
	if err := adm.Admin(ctx, http.MethodDelete, "/replication/resync?bucket=prod", nil, nil, &out); !client.IsCode(err, "NotFound") {
		t.Fatalf("stop without a running resync: %v, want NotFound", err)
	}
	if r := resyncOf(t, adm, "prod"); r.State != "stopped" {
		t.Fatalf("the status after the stop: %+v", r)
	}

	// Start it again and stop the server in the middle.
	if rs := resync(t, adm, "&wait=0"); rs.State != "running" {
		t.Fatalf("resync after a stop: %+v, want running", rs)
	}
	waitFor(t, "the second resync to start looking at keys", func() bool { return resyncOf(t, adm, "prod").Scanned > 0 })
	stop1()
	src.Close()

	// The new server continues the resync without being asked.
	_, c, adm = startSource(t, ctx, dir, server.Config{ReplicationWorkers: 2, ReplicationQueueLimit: limit})
	if r := resyncOf(t, adm, "prod"); r.State != "running" {
		t.Fatalf("the resync after a restart: %+v, want running", r)
	}
	open()
	waitFor(t, "the resync to finish", func() bool { return resyncOf(t, adm, "prod").State == "finished" })
	waitFor(t, "the queue to empty", func() bool { return targetStatus(t, adm).Queued == 0 })
	for i := 0; i < total; i++ {
		key := fmt.Sprintf("k%03d", i)
		waitStatus(t, c, "prod", key, "COMPLETED")
		if !exists(dc, "offsite", key) {
			t.Fatalf("%s is not on the destination", key)
		}
	}
	waitStatus(t, c, "prod", "live", "COMPLETED")
	// A version queued twice (by the stopped resync and by the next one, or
	// again after the restart) is sent once. Only the two writes that were
	// in flight when the first server stopped are sent again.
	if got := d.puts.Load(); got < total+1 || got > total+3 {
		t.Fatalf("the destination received %d writes for %d versions", got, total+1)
	}
	if r := resyncOf(t, adm, "prod"); r.Scanned < total || r.Error != "" {
		t.Fatalf("the finished resync: %+v", r)
	}
}

// On a MinIO takeover a resync looks only at the keys Pinion holds. The
// keys MinIO still serves are not listed (that would walk the whole
// deployment) and not marked (that would copy each of them).
func TestReplicationResyncTakeover(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	capture := filepath.Join(minioformattest.Dir(t), "obs4")
	lower := ""
	for _, o := range minioformattest.Manifest(t, capture) {
		if o.Bucket == "obsv" && o.IsLatest && !o.DeleteMarker && !o.Hidden {
			lower = o.Key
			break
		}
	}
	if lower == "" {
		t.Fatal("the capture has no object in obsv")
	}
	d := &slowDest{}
	_, dc, _, _ := replPair(t, ctx, d, server.Config{})
	_, c, adm := startSource(t, ctx, t.TempDir(), server.Config{MinIOTakeover: minioformattest.Drives(t, capture)})
	if !exists(c, "obsv", lower) {
		t.Fatalf("%s is not served from the MinIO drives", lower)
	}
	putBody(t, c, "obsv", "written/1", "x")
	putBody(t, c, "obsv", "written/2", "x")
	if err := adm.Admin(ctx, http.MethodPost, "/replication/targets", nil, map[string]any{
		"id": "dr-site", "endpoint": strings.TrimSuffix(d.url(t, dc), "/"), "bucket": "offsite", "accessKey": "dstadmin", "secretKey": "dstpassword1"}, nil); err != nil {
		t.Fatal(err)
	}
	rule := &types.ReplicationConfiguration{Role: aws.String(""), Rules: []types.ReplicationRule{{
		ID: aws.String("all"), Status: types.ReplicationRuleStatusEnabled, Priority: aws.Int32(1),
		Filter:                  &types.ReplicationRuleFilter{Prefix: aws.String("")},
		DeleteMarkerReplication: &types.DeleteMarkerReplication{Status: types.DeleteMarkerReplicationStatusEnabled},
		Destination:             &types.Destination{Bucket: aws.String("arn:pinion:replication::dr-site:offsite")}}}}
	if _, err := c.PutBucketReplication(ctx, &s3.PutBucketReplicationInput{Bucket: aws.String("obsv"), ReplicationConfiguration: rule}); err != nil {
		t.Fatal(err)
	}
	var rs replResync
	if err := adm.Admin(ctx, http.MethodPost, "/replication/resync?bucket=obsv", nil, nil, &rs); err != nil {
		t.Fatal(err)
	}
	if rs.State != "finished" || rs.Scanned != 2 || rs.Queued != 2 {
		t.Fatalf("resync on a takeover: %+v, want the 2 keys written through Pinion", rs)
	}
	waitStatus(t, c, "obsv", "written/1", "COMPLETED")
	waitStatus(t, c, "obsv", "written/2", "COMPLETED")
	if !exists(dc, "offsite", "written/1") || !exists(dc, "offsite", "written/2") {
		t.Fatal("the keys written through Pinion are not on the destination")
	}
	if exists(dc, "offsite", lower) {
		t.Fatalf("%s, still served from the MinIO drives, was replicated", lower)
	}
	if got := statusOf(t, c, "obsv", lower); got != "" {
		t.Fatalf("%s, still served from the MinIO drives, has replication status %q", lower, got)
	}
}
