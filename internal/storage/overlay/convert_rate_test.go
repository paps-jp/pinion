// SPDX-License-Identifier: MIT OR Apache-2.0

package overlay

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestConvertRate(t *testing.T) {
	now := time.Now()
	c := &converter{path: filepath.Join(t.TempDir(), "convert.json"), st: ConvertStatus{Buckets: map[string]*ConvertBucket{}}}
	if r := c.rateLocked(now); r != 0 {
		t.Fatalf("no keys: rate %v, want 0", r)
	}
	for i := 0; i <= 100; i++ { // 100 intervals over 2 s
		c.recent = append(c.recent, now.Add(-2*time.Second+time.Duration(i)*20*time.Millisecond))
	}
	if r := c.rateLocked(now); math.Abs(r-50) > 0.01 {
		t.Fatalf("rate %v, want 50", r)
	}

	// The saved status carries the rate too.
	c.mu.Lock()
	err := c.saveLocked()
	c.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(c.path)
	if err != nil {
		t.Fatal(err)
	}
	var saved ConvertStatus
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if math.Abs(saved.KeysPerS-50) > 1 {
		t.Fatalf("saved rate %v, want about 50", saved.KeysPerS)
	}

	// Idle (paused, or stuck on a slow key): the rate drops to 0.
	if r := c.rateLocked(now.Add(rateIdle + time.Second)); r != 0 {
		t.Fatalf("idle rate %v, want 0", r)
	}
}
