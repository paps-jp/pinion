// SPDX-License-Identifier: MIT OR Apache-2.0

package erasure

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/paps-jp/pinion/internal/storage"
)

// A cold pool takes no new key while another pool can; a Transition moves a
// key there with its versions, and reads find it.
func TestColdTier(t *testing.T) {
	ctx := context.Background()
	c, sets := twoPools(t)
	c.SetCold(1, true)
	if err := c.MakeBucket(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	if err := c.UpdateBucketConfig(ctx, "b", func(cfg *storage.BucketConfig) error {
		cfg.Versioning = storage.VersioningEnabled
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 30; i++ {
		for v := 0; v < 2; v++ {
			if _, err := c.PutObject(ctx, "b", fmt.Sprintf("k%02d", i), bytes.NewReader([]byte(fmt.Sprintf("body %d %d", i, v))), storage.PutOptions{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	inSet := func(s *Set, key string) bool {
		vs, err := s.ListVersions(ctx, "b", key)
		return err == nil && len(vs) > 0
	}
	for i := 0; i < 30; i++ {
		if inSet(sets[1], fmt.Sprintf("k%02d", i)) {
			t.Fatalf("k%02d went to the cold pool", i)
		}
	}
	n, err := c.TransitionKey(ctx, "b", "k07")
	if err != nil || n == 0 {
		t.Fatalf("transition: %d %v", n, err)
	}
	if !inSet(sets[1], "k07") || inSet(sets[0], "k07") {
		t.Fatal("k07 is not in the cold pool only")
	}
	if sc := c.StorageClass(ctx, "b", "k07"); sc != storage.StorageClassCold {
		t.Fatalf("storage class %q", sc)
	}
	if sc := c.StorageClass(ctx, "b", "k08"); sc != "" {
		t.Fatalf("k08 storage class %q", sc)
	}
	if got := readAll(t, c, "b", "k07", ""); string(got) != "body 7 1" {
		t.Fatalf("k07 reads %q", got)
	}
	vs, err := c.ListVersions(ctx, "b", "k07")
	if err != nil || len(vs) != 2 {
		t.Fatalf("k07 versions after the move: %+v %v", vs, err)
	}
	// Moving it again does nothing.
	if n, err := c.TransitionKey(ctx, "b", "k07"); err != nil || n != 0 {
		t.Fatalf("second transition: %d %v", n, err)
	}
	// With the other pool draining, new keys go to the cold pool rather
	// than nowhere.
	c.SetDraining(0, true)
	if _, err := c.PutObject(ctx, "b", "late", bytes.NewReader([]byte("x")), storage.PutOptions{}); err != nil {
		t.Fatalf("put with only the cold pool: %v", err)
	}
}

// A Transition that stops after the copy leaves the key in both pools. The
// next change of the key settles the copies first, so that nothing written
// or deleted since is lost or comes back.
func TestInterruptedTransition(t *testing.T) {
	ctx := context.Background()
	c, sets := twoPools(t)
	c.SetCold(1, true)
	for _, b := range []string{"v", "u"} {
		if err := c.MakeBucket(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.UpdateBucketConfig(ctx, "v", func(cfg *storage.BucketConfig) error {
		cfg.Versioning = storage.VersioningEnabled
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	put := func(bucket, key, body string) string {
		t.Helper()
		info, err := c.PutObject(ctx, bucket, key, bytes.NewReader([]byte(body)), storage.PutOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return info.VersionID
	}
	in := func(s *Set, bucket, key string) int {
		vs, err := s.ListVersions(ctx, bucket, key)
		if err != nil {
			t.Fatal(err)
		}
		return len(vs)
	}
	stop := errors.New("stopped after the copy")
	interrupt := func(bucket, key string) {
		t.Helper()
		testAfterCopy = func() error { return stop }
		_, err := c.TransitionKey(ctx, bucket, key)
		testAfterCopy = nil
		if !errors.Is(err, stop) {
			t.Fatalf("interrupted transition: %v", err)
		}
		if in(sets[0], bucket, key) == 0 || in(sets[1], bucket, key) == 0 {
			t.Fatalf("%s/%s is not in both pools after the interrupted move", bucket, key)
		}
	}
	transition := func(bucket, key string) {
		t.Helper()
		if _, err := c.TransitionKey(ctx, bucket, key); err != nil {
			t.Fatalf("transition %s/%s: %v", bucket, key, err)
		}
		if in(sets[0], bucket, key) != 0 || c.StorageClass(ctx, bucket, key) != storage.StorageClassCold {
			t.Fatalf("%s/%s is not in the cold pool only", bucket, key)
		}
	}

	// A version written after the stop survives the next Transition.
	put("v", "a", "a1")
	put("v", "a", "a2")
	interrupt("v", "a")
	put("v", "a", "a3")
	if in(sets[1], "v", "a") != 0 {
		t.Fatal("the stale copy in the cold pool was kept")
	}
	transition("v", "a")
	if got := readAll(t, c, "v", "a", ""); string(got) != "a3" {
		t.Fatalf("a reads %q", got)
	}
	if vs, _ := c.ListVersions(ctx, "v", "a"); len(vs) != 3 {
		t.Fatalf("a has %d versions", len(vs))
	}

	// A version deleted after the stop does not come back.
	v1 := put("v", "d", "d1")
	put("v", "d", "d2")
	interrupt("v", "d")
	if _, err := c.DeleteObject(ctx, "v", "d", storage.DeleteOptions{VersionID: v1}); err != nil {
		t.Fatal(err)
	}
	transition("v", "d")
	if vs, _ := c.ListVersions(ctx, "v", "d"); len(vs) != 1 || vs[0].VersionID == v1 {
		t.Fatalf("d versions: %+v", vs)
	}

	// An unversioned key overwritten after the stop keeps the new body.
	put("u", "o", "old")
	interrupt("u", "o")
	put("u", "o", "new")
	transition("u", "o")
	if got := readAll(t, c, "u", "o", ""); string(got) != "new" {
		t.Fatalf("o reads %q", got)
	}

	// Copies that differ both ways (left by a server without this check):
	// the move refuses, and the copy read from stays as it is.
	w1 := put("v", "x", "x1")
	put("v", "x", "x2")
	interrupt("v", "x")
	if _, err := sets[0].DeleteObject(ctx, "v", "x", storage.DeleteOptions{VersionID: w1}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.TransitionKey(ctx, "v", "x"); err == nil {
		t.Fatal("a move over differing copies went through")
	}
	if in(sets[0], "v", "x") != 1 || in(sets[1], "v", "x") != 2 {
		t.Fatal("a differing copy was removed")
	}
	if got := readAll(t, c, "v", "x", ""); string(got) != "x2" {
		t.Fatalf("x reads %q", got)
	}
}
