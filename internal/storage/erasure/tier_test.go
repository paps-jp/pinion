// SPDX-License-Identifier: MIT OR Apache-2.0

package erasure

import (
	"bytes"
	"context"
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
