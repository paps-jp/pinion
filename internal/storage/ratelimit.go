// SPDX-License-Identifier: MIT OR Apache-2.0

package storage

import (
	"context"
	"sync"
	"time"
)

// rateLimit spaces out work to a number of bytes per second. Moving data
// slower does not write less, but it keeps the drives cool and responsive and
// leaves consumer SSDs time to flush their write cache.
type rateLimit struct {
	mu    sync.Mutex
	rate  int64     // bytes per second (0: unlimited)
	until time.Time // when the bytes accounted so far are "paid"
}

// set changes the rate (0: unlimited).
func (r *rateLimit) set(bytesPerSec int64) {
	r.mu.Lock()
	r.rate = max(bytesPerSec, 0)
	r.until = time.Time{}
	r.mu.Unlock()
}

func (r *rateLimit) get() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rate
}

// wait accounts n bytes and sleeps until the rate allows them.
func (r *rateLimit) wait(ctx context.Context, n int64) error {
	r.mu.Lock()
	if r.rate <= 0 || n <= 0 {
		r.mu.Unlock()
		return nil
	}
	now := time.Now()
	if r.until.Before(now) {
		r.until = now
	}
	r.until = r.until.Add(time.Duration(float64(n) / float64(r.rate) * float64(time.Second)))
	d := r.until.Sub(now)
	r.mu.Unlock()
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// SetDrainRate bounds how fast decommissions move data, in bytes per second
// over every pool being drained (0: as fast as the drives allow).
func (c *ClusterLayer) SetDrainRate(bytesPerSec int64) { c.drainRate.set(bytesPerSec) }

// DrainRate returns the bound set with SetDrainRate.
func (c *ClusterLayer) DrainRate() int64 { return c.drainRate.get() }
