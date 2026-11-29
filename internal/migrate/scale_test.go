// SPDX-License-Identifier: MIT OR Apache-2.0

package migrate

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/paps-jp/pinion/internal/client"
)

// TestMigrateScale migrates PINION_SCALE small objects (e.g. 100000) spread
// over 100 top-level prefixes and reports the rates and the peak heap, which
// must not grow with the number of objects. Skipped unless PINION_SCALE is
// set.
//
//	PINION_SCALE=100000 go test -run TestMigrateScale -v -timeout 1h ./internal/migrate
func TestMigrateScale(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("PINION_SCALE"))
	if n <= 0 {
		t.Skip("set PINION_SCALE=N")
	}
	ctx := context.Background()
	src, dst := newServer(t), newServer(t)
	src.MakeBucket(ctx, "scale")

	start := time.Now()
	var wg sync.WaitGroup
	keys := make(chan int, 1024)
	for w := 0; w < 64; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range keys {
				k := fmt.Sprintf("site%03d/%06d/page.html", i%100, i)
				body := strings.Repeat("x", 100+i%900)
				if _, err := src.PutObject(ctx, "scale", k, strings.NewReader(body), int64(len(body)), client.PutOptions{}); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	for i := 0; i < n; i++ {
		keys <- i
	}
	close(keys)
	wg.Wait()
	seed := time.Since(start)
	t.Logf("seeded %d objects in %s (%.0f PUT/s)", n, seed.Round(time.Millisecond), float64(n)/seed.Seconds())

	var peak atomic.Uint64
	stop := make(chan struct{})
	go func() {
		var m runtime.MemStats
		for {
			select {
			case <-stop:
				return
			case <-time.After(200 * time.Millisecond):
				runtime.ReadMemStats(&m)
				if m.HeapInuse > peak.Load() {
					peak.Store(m.HeapInuse)
				}
			}
		}
	}()
	runtime.GC()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)

	start = time.Now()
	sum, err := Run(ctx, src, dst, RunOptions{Workers: 16, Parallel: 8, StateFile: t.TempDir() + "/state.json"}, nil)
	if err != nil || sum.Copied != int64(n) {
		t.Fatalf("run: %v %+v", err, sum)
	}
	runDur := time.Since(start)
	start = time.Now()
	sum, err = Run(ctx, src, dst, RunOptions{Workers: 16, Parallel: 8}, nil)
	if err != nil || sum.Skipped != int64(n) {
		t.Fatalf("rerun: %v %+v", err, sum)
	}
	cmpDur := time.Since(start)
	close(stop)
	// Both servers run in this process: the heap includes them.
	t.Logf("copied %d objects in %s (%.0f/s); compared %d up-to-date objects in %s (%.0f/s); heap before %d MiB, peak %d MiB",
		n, runDur.Round(time.Millisecond), float64(n)/runDur.Seconds(), n, cmpDur.Round(time.Millisecond), float64(n)/cmpDur.Seconds(),
		base.HeapInuse>>20, peak.Load()>>20)
}
