// SPDX-License-Identifier: MIT OR Apache-2.0

package server

import (
	"testing"

	"github.com/paps-jp/pinion/internal/storage/erasure"
)

func TestWeakestPool(t *testing.T) {
	// One pool: its own shape, no note.
	if size, parity, note := weakestPool(&ErasureInfo{SetSize: 6, Parity: 3}); size != 6 || parity != 3 || note != "" {
		t.Fatalf("one pool: %d %d %q", size, parity, note)
	}
	// The protection summary names the pool with the lowest parity, not the
	// first; a decommissioned pool holds no data and does not count.
	e := &ErasureInfo{SetSize: 6, Parity: 3, Pools: []PoolInfo{
		{Index: 0, SetSize: 6, Parity: 3, State: erasure.PoolActive},
		{Index: 1, SetSize: 4, Parity: 2, State: erasure.PoolActive},
		{Index: 2, SetSize: 2, Parity: 1, State: erasure.PoolDecommissioned},
		{Index: 3, SetSize: 8, Parity: 2, State: erasure.PoolAdding},
	}}
	if size, parity, note := weakestPool(e); size != 8 || parity != 2 || note != " in 3 pools, the weakest" {
		t.Fatalf("pools: %d %d %q", size, parity, note)
	}
	// A first pool that is decommissioned does not count either.
	e.Pools = []PoolInfo{
		{Index: 0, SetSize: 6, Parity: 3, State: erasure.PoolDecommissioned},
		{Index: 1, SetSize: 4, Parity: 2, State: erasure.PoolActive},
	}
	if size, parity, note := weakestPool(e); size != 4 || parity != 2 || note != "" {
		t.Fatalf("after a decommission: %d %d %q", size, parity, note)
	}
}
