// SPDX-License-Identifier: MIT OR Apache-2.0

package storage

import (
	"context"
	"testing"
	"time"
)

func TestRateLimit(t *testing.T) {
	var r rateLimit
	ctx := context.Background()
	// Unlimited: no wait.
	start := time.Now()
	for i := 0; i < 100; i++ {
		if err := r.wait(ctx, 1<<20); err != nil {
			t.Fatal(err)
		}
	}
	if time.Since(start) > 100*time.Millisecond {
		t.Fatal("an unlimited rate waited")
	}
	// 1 MB/s: 300 KB take about 0.3 s.
	r.set(1 << 20)
	start = time.Now()
	for i := 0; i < 3; i++ {
		if err := r.wait(ctx, 100<<10); err != nil {
			t.Fatal(err)
		}
	}
	if d := time.Since(start); d < 250*time.Millisecond || d > 2*time.Second {
		t.Fatalf("300 KB at 1 MB/s took %v", d)
	}
	// A canceled context stops the wait.
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := r.wait(ctx, 10<<20); err == nil {
		t.Fatal("a canceled wait returned no error")
	}
}
