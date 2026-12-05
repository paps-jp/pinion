// SPDX-License-Identifier: MIT OR Apache-2.0

package erasure

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/ext"
	"github.com/paps-jp/pinion/internal/lifecycle"
	"github.com/paps-jp/pinion/internal/storage"
)

// versionIDs lists the version IDs of key (newest first) and checks that
// every version reports class.
func versionIDs(t *testing.T, c *storage.ClusterLayer, key, class string) []string {
	t.Helper()
	vs, err := c.ListVersions(context.Background(), "b", key)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, v := range vs {
		if v.StorageClass != class {
			t.Fatalf("%s %s: class %q, want %q", key, v.VersionID, v.StorageClass, class)
		}
		ids = append(ids, v.VersionID)
	}
	return ids
}

// Pools with storage classes: new keys go to the STANDARD pools or to the
// class a write asks for, TransitionKey moves a key with all its versions,
// and a write moves a key back to the class it asks for.
func TestPoolClasses(t *testing.T) {
	ctx := context.Background()
	c, sets := twoPools(t)
	if err := c.MakeBucket(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	if err := c.UpdateBucketConfig(ctx, "b", func(cfg *storage.BucketConfig) error {
		cfg.Versioning = storage.VersioningEnabled
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	put := func(key, body, class string) (storage.ObjectInfo, error) {
		return c.PutObject(ctx, "b", key, bytes.NewReader([]byte(body)), storage.PutOptions{StorageClass: class})
	}
	// Without classes, any class is accepted (and ignored), as before.
	if _, err := put("any", "x", "GLACIER"); err != nil {
		t.Fatalf("a class before pools had classes: %v", err)
	}
	c.SetClass(1, "COLD")
	if c.Class(0) != "STANDARD" || c.Class(1) != "COLD" {
		t.Fatalf("classes %s %s", c.Class(0), c.Class(1))
	}
	for i := 0; i < 20; i++ {
		k := fmt.Sprintf("k%02d", i)
		if _, err := put(k, "v1-"+k, ""); err != nil {
			t.Fatal(err)
		}
		if !sets[0].Contains("b", k) {
			t.Fatalf("%s went to the COLD pool", k)
		}
	}
	oi, err := put("cold", "frozen", "COLD")
	if err != nil || oi.StorageClass != "COLD" || !sets[1].Contains("b", "cold") {
		t.Fatalf("put COLD: %+v %v", oi, err)
	}
	if oi, err := c.StatObject(ctx, "b", "cold", ""); err != nil || oi.StorageClass != "COLD" {
		t.Fatalf("stat COLD: %q %v", oi.StorageClass, err)
	}
	if oi, err := c.StatObject(ctx, "b", "k00", ""); err != nil || oi.StorageClass != "" {
		t.Fatalf("stat STANDARD: %q %v", oi.StorageClass, err)
	}
	if _, err := put("x", "x", "GLACIER"); !errors.Is(err, storage.ErrInvalidStorageClass) {
		t.Fatalf("a class no pool has: %v", err)
	}
	if !c.HasClass("COLD") || !c.HasClass("STANDARD") || c.HasClass("GLACIER") {
		t.Fatal("HasClass")
	}
	res, err := c.ListObjects(ctx, "b", "", "", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range res.Objects {
		if o.Key == "any" {
			continue // in either pool
		}
		if want := map[bool]string{true: "COLD"}[o.Key == "cold"]; o.StorageClass != want {
			t.Fatalf("listing: %s class %q", o.Key, o.StorageClass)
		}
	}

	// A key with two versions, tags and Object Lock moves whole.
	if _, err := put("k00", "v2-k00", ""); err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Second)
	if err := c.PutObjectLock(ctx, "b", "k00", "", storage.LockUpdate{Retention: &storage.Retention{Mode: storage.LockGovernance, Until: until}, SetRetention: true}); err != nil {
		t.Fatal(err)
	}
	if err := c.PutObjectTags(ctx, "b", "k00", "", map[string]string{"t": "1"}); err != nil {
		t.Fatal(err)
	}
	before := versionIDs(t, c, "k00", "")
	n, moved, err := c.TransitionKey(ctx, "b", "k00", "COLD")
	if err != nil || !moved || n == 0 {
		t.Fatalf("transition: %d %v %v", n, moved, err)
	}
	if sets[0].Contains("b", "k00") || !sets[1].Contains("b", "k00") {
		t.Fatal("the key did not move")
	}
	if after := versionIDs(t, c, "k00", "COLD"); strings.Join(after, ",") != strings.Join(before, ",") {
		t.Fatalf("versions %v, want %v", after, before)
	}
	oi, err = c.StatObject(ctx, "b", "k00", "")
	if err != nil || oi.Tags["t"] != "1" || oi.Retention == nil || !oi.Retention.Until.Equal(until) {
		t.Fatalf("after the move: %+v %v", oi, err)
	}
	if body := readAll(t, c, "b", "k00", before[1]); string(body) != "v1-k00" {
		t.Fatalf("old version: %q", body)
	}
	o, err := c.OpenObject(ctx, "b", "k00", "")
	if err != nil || o.Info().StorageClass != "COLD" {
		t.Fatalf("open: %v", err)
	}
	o.Close()
	if _, moved, err := c.TransitionKey(ctx, "b", "k00", "COLD"); moved || err != nil {
		t.Fatalf("moved again: %v %v", moved, err)
	}
	// A delete marker leaves the key where it is.
	if _, err := c.DeleteObject(ctx, "b", "k00", storage.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if !sets[1].Contains("b", "k00") || sets[0].Contains("b", "k00") {
		t.Fatal("a delete marker moved the key")
	}
	// A new version moves the key back to STANDARD first.
	if oi, err := put("k00", "v3-k00", ""); err != nil || oi.StorageClass != "" {
		t.Fatalf("write back: %+v %v", oi, err)
	}
	if sets[1].Contains("b", "k00") || !sets[0].Contains("b", "k00") {
		t.Fatal("writing to a COLD key did not move it back")
	}
	if ids := versionIDs(t, c, "k00", ""); len(ids) != 4 || ids[2] != before[0] || ids[3] != before[1] {
		t.Fatalf("versions after the write: %v (before %v)", ids, before)
	}
	// A multipart upload asking for COLD moves the key there.
	up, err := c.NewMultipartUpload(ctx, "b", "k01", storage.PutOptions{StorageClass: "COLD"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := c.PutObjectPart(ctx, "b", "k01", up.UploadID, 1, bytes.NewReader([]byte("parts")), storage.PartOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if oi, err := c.CompleteMultipartUpload(ctx, "b", "k01", up.UploadID, []storage.CompletePart{{Number: 1, ETag: p.ETag}}, storage.PutOptions{}); err != nil || oi.StorageClass != "COLD" {
		t.Fatalf("complete: %+v %v", oi, err)
	}
	if len(versionIDs(t, c, "k01", "COLD")) != 2 {
		t.Fatal("the multipart version did not join the key")
	}

	// Decommissioning the COLD pool moves its keys to the STANDARD pool
	// (no other COLD pool).
	c.SetDraining(1, true)
	dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if pr, err := c.DrainPool(dctx, 1, storage.DrainProgress{}, func(storage.DrainProgress) error { return nil }); err != nil || pr.Failed != 0 {
		t.Fatalf("drain: %+v %v", pr, err)
	}
	if !sets[0].Contains("b", "cold") || !sets[0].Contains("b", "k01") {
		t.Fatal("the COLD keys were not moved")
	}
}

// A move interrupted after the copy leaves the key in two pools: reads
// work, and the next write or transition removes one copy (the one whose
// versions the other includes); copies that differ otherwise are left for
// a person.
func TestPoolClassesInterruptedMove(t *testing.T) {
	ctx := context.Background()
	c, sets := twoPools(t)
	if err := c.MakeBucket(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	if err := c.UpdateBucketConfig(ctx, "b", func(cfg *storage.BucketConfig) error {
		cfg.Versioning = storage.VersioningEnabled
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	c.SetClass(1, "COLD")
	put := func(key, body string) {
		t.Helper()
		if _, err := c.PutObject(ctx, "b", key, bytes.NewReader([]byte(body)), storage.PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	split := func(key string) {
		t.Helper()
		put(key, "a-"+key)
		testAfterCopy = func(string, string) error { return errors.New("stopped") }
		_, _, err := c.TransitionKey(ctx, "b", key, "COLD")
		testAfterCopy = nil
		if err == nil || !sets[0].Contains("b", key) || !sets[1].Contains("b", key) {
			t.Fatalf("%s: interrupted move: %v", key, err)
		}
		if body := readAll(t, c, "b", key, ""); string(body) != "a-"+key {
			t.Fatalf("%s: read during the split: %q", key, body)
		}
	}
	only := func(key string, pool int) {
		t.Helper()
		if !sets[pool].Contains("b", key) || sets[1-pool].Contains("b", key) {
			t.Fatalf("%s: in pool 0 %v, pool 1 %v; want only pool %d", key, sets[0].Contains("b", key), sets[1].Contains("b", key), pool)
		}
	}
	// The next transition settles and moves the key.
	split("t")
	if _, moved, err := c.TransitionKey(ctx, "b", "t", "COLD"); err != nil || !moved {
		t.Fatalf("transition after the split: %v %v", moved, err)
	}
	only("t", 1)
	// A write settles first: one copy stays, with the new version.
	split("w")
	put("w", "b-w")
	only("w", 0)
	if len(versionIDs(t, c, "w", "")) != 2 {
		t.Fatal("versions after the write")
	}
	// A delete marker too.
	split("d")
	if _, err := c.DeleteObject(ctx, "b", "d", storage.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if sets[0].Contains("b", "d") == sets[1].Contains("b", "d") {
		t.Fatal("the delete marker did not settle the key")
	}
	// A copy that gained a version (written below the cluster layer)
	// includes the other: it stays (and moves back to STANDARD for the
	// write).
	split("s")
	if _, err := sets[1].PutObject(ctx, "b", "s", bytes.NewReader([]byte("b-s")), storage.PutOptions{}); err != nil {
		t.Fatal(err)
	}
	put("s", "c-s")
	if ids := versionIDs(t, c, "s", ""); len(ids) != 3 {
		t.Fatalf("versions of the larger copy: %v", ids)
	}
	only("s", 0)
	// Copies that each gained a version are left alone.
	split("x")
	for i, s := range sets {
		if _, err := s.PutObject(ctx, "b", "x", bytes.NewReader([]byte(fmt.Sprint(i))), storage.PutOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.PutObject(ctx, "b", "x", bytes.NewReader([]byte("y")), storage.PutOptions{}); err == nil || !strings.Contains(err.Error(), "different versions") {
		t.Fatalf("write to diverged copies: %v", err)
	}
	if _, _, err := c.TransitionKey(ctx, "b", "x", "COLD"); err == nil {
		t.Fatal("transition of diverged copies")
	}
	if !sets[0].Contains("b", "x") || !sets[1].Contains("b", "x") {
		t.Fatal("a diverged copy was removed")
	}
}

type eventLog struct {
	mu sync.Mutex
	ev []ext.Event
}

func (l *eventLog) Emit(_ context.Context, e ext.Event) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ev = append(l.ev, e)
}

// The lifecycle scanner moves keys whose current version a Transition is
// due for, waits for replication, and reports the moves.
func TestLifecycleTransition(t *testing.T) {
	ctx := context.Background()
	c, sets := twoPools(t)
	if err := c.MakeBucket(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	c.SetClass(1, "COLD")
	lc := `<LifecycleConfiguration><Rule><ID>cold</ID><Status>Enabled</Status><Filter><Prefix>logs/</Prefix></Filter>` +
		`<Transition><Days>30</Days><StorageClass>COLD</StorageClass></Transition></Rule>` +
		`<Rule><ID>gone</ID><Status>Enabled</Status><Filter><Prefix>logs/old</Prefix></Filter><Expiration><Days>30</Days></Expiration>` +
		`<Transition><Days>10</Days><StorageClass>COLD</StorageClass></Transition></Rule></LifecycleConfiguration>`
	cfg, err := lifecycle.Parse([]byte(lc))
	if err != nil {
		t.Fatal(err)
	}
	repl := `<ReplicationConfiguration><Rule><Status>Enabled</Status><Filter><Prefix>logs/repl</Prefix></Filter>` +
		`<Destination><Bucket>arn:pinion:replication::dr:b</Bucket></Destination></Rule></ReplicationConfiguration>`
	if err := c.UpdateBucketConfig(ctx, "b", func(bc *storage.BucketConfig) error {
		bc.Versioning = storage.VersioningEnabled
		bc.Lifecycle = cfg.Marshal()
		bc.Replication = []byte(repl)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	put := func(key, status string) {
		t.Helper()
		if _, err := c.PutObject(ctx, "b", key, bytes.NewReader([]byte("data of "+key)), storage.PutOptions{ReplicationStatus: status}); err != nil {
			t.Fatal(err)
		}
	}
	put("logs/a", "")
	put("logs/a", "")
	put("logs/old", "")
	put("logs/repl", "PENDING")
	put("docs/b", "")
	events := &eventLog{}
	sc := &lifecycle.Scanner{Layer: c, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Events: events}
	if st := sc.ScanOnce(ctx, time.Now().Add(5*24*time.Hour)); st.Transitioned != 0 {
		t.Fatalf("moved too early: %+v", st)
	}
	st := sc.ScanOnce(ctx, time.Now().Add(32*24*time.Hour))
	if st.Transitioned != 1 || st.TransitionedBytes == 0 || st.Unreplicated != 1 || st.ExpiredObjects != 1 || st.Errors != 0 {
		t.Fatalf("scan: %+v", st)
	}
	if !sets[1].Contains("b", "logs/a") || sets[0].Contains("b", "logs/a") {
		t.Fatal("logs/a did not move")
	}
	if len(versionIDs(t, c, "logs/a", "COLD")) != 2 {
		t.Fatal("logs/a lost versions")
	}
	if !sets[0].Contains("b", "logs/repl") || !sets[0].Contains("b", "docs/b") {
		t.Fatal("moved a key it should not")
	}
	// logs/old expired (a delete marker) rather than moved.
	if !sets[0].Contains("b", "logs/old") {
		t.Fatal("logs/old moved")
	}
	if len(events.ev) != 2 {
		t.Fatalf("events: %+v", events.ev)
	}
	var names []string
	for _, e := range events.ev {
		names = append(names, e.Name+" "+e.Key)
	}
	if got := strings.Join(names, ","); !strings.Contains(got, "s3:LifecycleTransition logs/a") {
		t.Fatalf("events: %s", got)
	}
	// Once replicated, logs/repl moves too.
	oi, err := c.StatObject(ctx, "b", "logs/repl", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SetReplicationStatus(ctx, "b", "logs/repl", oi.VersionID, "COMPLETED"); err != nil {
		t.Fatal(err)
	}
	if st := sc.ScanOnce(ctx, time.Now().Add(32*24*time.Hour)); st.Transitioned != 1 || st.Unreplicated != 0 {
		t.Fatalf("scan after replication: %+v", st)
	}
	if !sets[1].Contains("b", "logs/repl") {
		t.Fatal("logs/repl did not move")
	}
	// A class no pool has any longer: one error per scan and bucket.
	c.SetClass(1, "")
	put("logs/c", "")
	put("logs/d", "")
	if st := sc.ScanOnce(ctx, time.Now().Add(32*24*time.Hour)); st.Errors != 1 || st.Transitioned != 0 {
		t.Fatalf("scan without the class: %+v", st)
	}
}
