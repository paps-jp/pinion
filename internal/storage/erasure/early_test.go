// SPDX-License-Identifier: MIT OR Apache-2.0

package erasure

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"reflect"
	"testing"
	"time"
)

// metaCopies returns the meta.json of key after each of the given puts.
func metaCopies(t *testing.T, r *rig, key string, values ...string) [][]byte {
	t.Helper()
	ctx := context.Background()
	path := objDir("b", key) + "/" + metaFile
	var out [][]byte
	for _, v := range values {
		r.put("b", key, []byte(v))
		raw, err := r.drives[0].Drive.ReadFile(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, raw)
	}
	return out
}

// TestReadMetaEarlyMatchesVote: whatever the drives hold and whatever order
// they answer in, the early answer is the full vote's answer.
func TestReadMetaEarlyMatchesVote(t *testing.T) {
	for _, tc := range []struct{ n, parity int }{{4, 2}, {4, 1}, {5, 2}, {6, 2}, {8, 4}} {
		t.Run(fmt.Sprintf("%d+%d", tc.n-tc.parity, tc.parity), func(t *testing.T) {
			r := newRig(t, tc.n, tc.parity)
			ctx := context.Background()
			if err := r.set.MakeBucket(ctx, "b"); err != nil {
				t.Fatal(err)
			}
			copies := metaCopies(t, r, "k", "one", "two", "three")
			path := objDir("b", "k") + "/" + metaFile
			rnd := rand.New(rand.NewSource(int64(tc.n*10 + tc.parity)))
			outcomes := map[string]int{}
			for trial := 0; trial < 200; trial++ {
				for _, f := range r.drives {
					f.off.Store(false)
					f.slow.Store(int64(rnd.Intn(300)) * int64(time.Microsecond))
					// Mostly the first copy, so quorums are common.
					switch c := rnd.Intn(8); {
					case c < 4:
						f.Drive.WriteFile(ctx, path, copies[0])
					case c < 6:
						f.Drive.WriteFile(ctx, path, copies[1+rnd.Intn(2)])
					case c == 6:
						f.Drive.Remove(ctx, path)
					default:
						f.Drive.WriteFile(ctx, path, copies[0])
						f.off.Store(true)
					}
				}
				st, werr := r.set.readMeta(ctx, "b", "k")
				m, gerr := r.set.readMetaEarly(ctx, "b", "k")
				if !errors.Is(gerr, werr) && !(werr == nil && gerr == nil) {
					t.Fatalf("trial %d: early error %v, full vote %v", trial, gerr, werr)
				}
				switch {
				case werr != nil:
					outcomes["quorum error"]++
				case len(st.m.Versions) == 0:
					outcomes["not found"]++
				default:
					outcomes["found"]++
				}
				if werr == nil && !reflect.DeepEqual(st.m, m) {
					t.Fatalf("trial %d: early answer %+v, full vote %+v", trial, m, st.m)
				}
			}
			for _, f := range r.drives {
				f.off.Store(false)
				f.slow.Store(0)
			}
			t.Logf("outcomes: %v", outcomes)
		})
	}
}

// TestReadMetaEarlySlowDrive: a slow drive does not hold up a HEAD, and the
// stale copy it holds is still queued for healing once it answers.
func TestReadMetaEarlySlowDrive(t *testing.T) {
	r := newRig(t, 4, 2)
	ctx := context.Background()
	if err := r.set.MakeBucket(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	copies := metaCopies(t, r, "k", "old", "new")
	// Drive 3 missed the last write and is slow.
	path := objDir("b", "k") + "/" + metaFile
	if err := r.drives[3].Drive.WriteFile(ctx, path, copies[0]); err != nil {
		t.Fatal(err)
	}
	healed := make(chan struct{}, 1)
	r.set.opts.OnPartial = func(b, k string) {
		if b == "b" && k == "k" {
			select {
			case healed <- struct{}{}:
			default:
			}
		}
	}
	const slow = 500 * time.Millisecond
	r.drives[3].slow.Store(int64(slow))
	start := time.Now()
	oi, err := r.set.StatObject(ctx, "b", "k", "")
	took := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	if oi.Size != int64(len("new")) {
		t.Fatalf("stat returned size %d, want the new version", oi.Size)
	}
	if took >= slow {
		t.Fatalf("stat waited %v for the slow drive", took)
	}
	select {
	case <-healed:
		t.Fatal("queued for healing before the slow drive answered")
	default:
	}
	select {
	case <-healed:
	case <-time.After(5 * time.Second):
		t.Fatal("the stale copy was not queued for healing")
	}
	r.drives[3].slow.Store(0)
}

// TestReadMetaEarlyCancelled: a cancelled request returns at once; its
// reads still finish.
func TestReadMetaEarlyCancelled(t *testing.T) {
	r := newRig(t, 4, 2)
	ctx := context.Background()
	if err := r.set.MakeBucket(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	r.put("b", "k", []byte("v"))
	for _, f := range r.drives {
		f.slow.Store(int64(200 * time.Millisecond))
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := r.set.StatObject(cctx, "b", "k", "")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("stat of a cancelled request: %v", err)
	}
	if time.Since(start) >= 200*time.Millisecond {
		t.Fatal("the cancelled stat waited for the drives")
	}
	for _, f := range r.drives {
		f.slow.Store(0)
	}
	if _, err := r.set.StatObject(ctx, "b", "k", ""); err != nil {
		t.Fatal(err)
	}
}
