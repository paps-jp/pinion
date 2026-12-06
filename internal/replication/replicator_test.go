// SPDX-License-Identifier: MIT OR Apache-2.0

package replication

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A task file that cannot be read for a moment (another process holds it:
// an antivirus scanner on Windows) stays in the queue for a later try; a
// file that is not a task is removed.
func TestUnreadableTaskStays(t *testing.T) {
	dir := t.TempDir()
	r := New(Options{Dir: dir, Targets: &memTargets{}})
	s := &sender{r: r, c: r.prepare("t1"), dir: dir, held: map[string][]parkedTask{}, retryAt: map[string]time.Time{},
		parked: map[string]bool{}, unreadable: map[string]time.Time{}}
	// A directory where the task file should be: reading it fails, and not
	// because it is missing.
	held := filepath.Join(dir, "00000000000000000001-aa.json")
	if err := os.Mkdir(held, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.load(held); ok {
		t.Fatal("an unreadable task loaded")
	}
	if _, err := os.Stat(held); err != nil {
		t.Fatalf("the unreadable task was removed: %v", err)
	}
	if p, ok := s.next(); ok && p == held {
		t.Fatal("the unreadable task comes up again at once")
	}
	bad := filepath.Join(dir, "00000000000000000002-bb.json")
	if err := os.WriteFile(bad, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.load(bad); ok {
		t.Fatal("a file that is not a task loaded")
	}
	if _, err := os.Stat(bad); !os.IsNotExist(err) {
		t.Fatalf("a file that is not a task stayed: %v", err)
	}
}

type memTargets struct{ ts []Target }

func (m *memTargets) Targets() ([]Target, error)    { return m.ts, nil }
func (m *memTargets) SaveTargets(ts []Target) error { m.ts = ts; return nil }

// writeTask puts a task file where a replicator with the given number of
// shards would have queued it.
func writeTask(t *testing.T, dir string, shards, seq int, key string) {
	t.Helper()
	old := New(Options{Dir: dir, Shards: shards, Targets: &memTargets{}})
	sdir := old.queueDir("dr", old.shard(key))
	if err := os.MkdirAll(sdir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(Task{Target: "dr", Bucket: "b", Key: key, VersionID: fmt.Sprint(seq), Op: "put", DestBkt: "d"})
	if err := os.WriteFile(filepath.Join(sdir, fmt.Sprintf("%020d-aabbcc.json", seq)), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// queued returns, per key, the version IDs in queue order and the shard
// directory that holds them.
func queued(t *testing.T, r *Replicator) (map[string][]string, map[string]string) {
	t.Helper()
	order, where := map[string][]string{}, map[string]string{}
	subs, _ := os.ReadDir(filepath.Join(r.o.Dir, "dr"))
	for _, sub := range subs {
		if !sub.IsDir() {
			continue
		}
		sdir := filepath.Join(r.o.Dir, "dr", sub.Name())
		for _, p := range listTasks(sdir) {
			var task Task
			raw, err := os.ReadFile(p)
			if err != nil || json.Unmarshal(raw, &task) != nil {
				t.Fatalf("%s: %v", p, err)
			}
			if prev, ok := where[task.Key]; ok && prev != sdir {
				t.Fatalf("key %s is queued in %s and %s", task.Key, prev, sdir)
			}
			where[task.Key] = sdir
			order[task.Key] = append(order[task.Key], task.VersionID)
		}
	}
	return order, where
}

// A queue written with another number of shards is moved before any worker
// runs: every key ends up in the one shard it hashes to now, its versions
// still in order.
func TestQueueFollowsTheNumberOfShards(t *testing.T) {
	dir := t.TempDir()
	const keys, versions = 60, 3
	seq := 0
	for v := 0; v < versions; v++ {
		for k := 0; k < keys; k++ {
			seq++
			writeTask(t, dir, legacyShards, seq, fmt.Sprintf("face/%03d.jpg", k))
		}
	}
	// A write that never finished is not a task.
	stale := filepath.Join(dir, "dr", "00", "00000000000000000001-ffffff.json.tmp")
	if err := os.WriteFile(stale, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	r := New(Options{Dir: dir, Shards: 16, Targets: &memTargets{}})
	c := r.prepare("dr")
	if got := c.queued.Load(); got != keys*versions {
		t.Fatalf("counted %d tasks, want %d", got, keys*versions)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("unfinished write kept: %v", err)
	}
	order, where := queued(t, r)
	if len(order) != keys {
		t.Fatalf("%d keys queued, want %d", len(order), keys)
	}
	used := map[string]bool{}
	for key, vs := range order {
		if want := r.queueDir("dr", r.shard(key)); where[key] != want {
			t.Fatalf("%s is in %s, want %s", key, where[key], want)
		}
		used[where[key]] = true
		if len(vs) != versions {
			t.Fatalf("%s: %d versions queued", key, len(vs))
		}
		for i := 1; i < len(vs); i++ {
			if len(vs[i-1]) > len(vs[i]) || len(vs[i-1]) == len(vs[i]) && vs[i-1] > vs[i] {
				t.Fatalf("%s: versions out of order: %v", key, vs)
			}
		}
	}
	if len(used) <= legacyShards {
		t.Fatalf("tasks use %d shards after the move, want more than %d", len(used), legacyShards)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "dr", layoutFile))
	if err != nil || strings.TrimSpace(string(raw)) != "16" {
		t.Fatalf("layout file: %q %v", raw, err)
	}

	// The same number of shards: nothing moves, the count is the same.
	r2 := New(Options{Dir: dir, Shards: 16, Targets: &memTargets{}})
	if got := r2.prepare("dr").queued.Load(); got != keys*versions {
		t.Fatalf("second start counted %d", got)
	}
	_, where2 := queued(t, r2)
	for key := range where {
		if where[key] != where2[key] {
			t.Fatalf("%s moved on a start with the same number of shards", key)
		}
	}

	// Fewer shards again: everything comes back into range.
	r3 := New(Options{Dir: dir, Shards: 2, Targets: &memTargets{}})
	r3.prepare("dr")
	order3, where3 := queued(t, r3)
	for key := range order {
		if want := r3.queueDir("dr", r3.shard(key)); where3[key] != want || len(order3[key]) != versions {
			t.Fatalf("%s: in %s with %d versions after shrinking", key, where3[key], len(order3[key]))
		}
	}
}

func TestOptionsBounds(t *testing.T) {
	r := New(Options{Dir: t.TempDir(), Targets: &memTargets{}})
	if r.o.Shards != DefaultShards || r.o.QueueLimit != DefaultQueueLimit {
		t.Fatalf("defaults: %d shards, limit %d", r.o.Shards, r.o.QueueLimit)
	}
	if r = New(Options{Dir: t.TempDir(), Targets: &memTargets{}, Shards: 100000}); r.o.Shards != MaxShards {
		t.Fatalf("shards not capped: %d", r.o.Shards)
	}
}

// A target that changes gets a new client; an unchanged one keeps its
// client (and with it the open connections).
func TestClientIsReused(t *testing.T) {
	r := New(Options{Dir: t.TempDir(), Targets: &memTargets{}})
	tg := Target{ID: "dr", Endpoint: "http://127.0.0.1:9", Bucket: "b", AccessKey: "ak", SecretKey: "sk"}
	a, err := r.client(tg)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := r.client(tg); a != b {
		t.Fatal("a new client for an unchanged target")
	}
	tg.SecretKey = "rotated"
	if b, _ := r.client(tg); a == b {
		t.Fatal("the old client is used after the credentials changed")
	}
}
