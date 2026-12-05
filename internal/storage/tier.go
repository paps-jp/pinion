// SPDX-License-Identifier: MIT OR Apache-2.0

package storage

import (
	"context"
	"errors"
)

// StorageClassCold is the storage class of keys in a cold pool, as S3
// clients see it and as lifecycle Transition rules name it.
const StorageClassCold = "COLD"

// ErrNoColdPool is returned by TransitionKey when no cold pool takes data.
var ErrNoColdPool = errors.New("no pool of the cold tier takes data")

// TransitionKey moves key, with all its versions, to a pool of the cold
// tier (a lifecycle Transition). It returns the bytes moved; a key that is
// in a cold pool already, or gone, moves nothing.
func (c *ClusterLayer) TransitionKey(ctx context.Context, bucket, key string) (int64, error) {
	if !c.multi() || !c.HasCold() {
		return 0, ErrNoColdPool
	}
	unlock, err := c.lockKey(ctx, bucket, key)
	if err != nil {
		return 0, err
	}
	defer unlock()
	if err := c.settleLocked(ctx, bucket, key); err != nil {
		return 0, err
	}
	p := c.where(ctx, bucket, key)
	if p < 0 || c.view().pools[p].cold.Load() {
		return 0, nil
	}
	t, err := c.placeIn(ctx, bucket, key, p, true)
	if err != nil {
		return 0, ErrNoColdPool
	}
	n, err := c.moveKeyLocked(ctx, bucket, key, p, t)
	if err != nil {
		return 0, err
	}
	c.freeMu.Lock()
	c.free = nil // the free space of both pools changed
	c.freeMu.Unlock()
	return n, nil
}

// StorageClass returns the storage class of key: StorageClassCold in a cold
// pool, "" otherwise (STANDARD).
func (c *ClusterLayer) StorageClass(ctx context.Context, bucket, key string) string {
	if !c.multi() || !c.anyCold() {
		return ""
	}
	if p := c.where(ctx, bucket, key); p >= 0 && c.view().pools[p].cold.Load() {
		return StorageClassCold
	}
	return ""
}

func (c *ClusterLayer) anyCold() bool {
	for _, p := range c.view().pools {
		if p.cold.Load() {
			return true
		}
	}
	return false
}
