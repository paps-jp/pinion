// SPDX-License-Identifier: MIT OR Apache-2.0

package dlock

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// down is a node that cannot be reached.
type down struct{}

func (down) Lock(context.Context, string, string, time.Duration) (bool, error) {
	return false, errors.New("unreachable")
}
func (down) Refresh(context.Context, string, string, time.Duration) (bool, error) {
	return false, errors.New("unreachable")
}
func (down) Unlock(context.Context, string, string) error { return errors.New("unreachable") }

func TestMutualExclusion(t *testing.T) {
	nodes := []Node{NewTable(), NewTable(), NewTable(), down{}}
	var inside, max atomic.Int32
	var total atomic.Int32
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		l := &Locker{Nodes: nodes, Timeout: 10 * time.Second}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				unlock, err := l.Lock(context.Background(), "bucket/key")
				if err != nil {
					t.Error(err)
					return
				}
				n := inside.Add(1)
				if n > max.Load() {
					max.Store(n)
				}
				time.Sleep(100 * time.Microsecond)
				inside.Add(-1)
				total.Add(1)
				unlock()
			}
		}()
	}
	wg.Wait()
	if max.Load() != 1 || total.Load() != 100 {
		t.Fatalf("max inside %d, total %d", max.Load(), total.Load())
	}
}

// While the lock service moves from nodes {a, b} to {a, b, c}, a lock needs
// a majority of both groups. a and b are in both: they grant it once, and
// it excludes the lockers of either group alone.
func TestOverlappingGroups(t *testing.T) {
	ctx := context.Background()
	a, b, c := NewTable(), NewTable(), NewTable()
	joint := &Locker{Nodes: []Node{a, b, c}, Groups: [][]int{{0, 1}, {0, 1, 2}}, Timeout: 2 * time.Second}
	start := time.Now()
	unlock, err := joint.Lock(ctx, "r")
	if err != nil || time.Since(start) > time.Second {
		t.Fatalf("joint lock: %v after %v", err, time.Since(start))
	}
	old := &Locker{Nodes: []Node{a, b}, Timeout: 100 * time.Millisecond}
	next := &Locker{Nodes: []Node{a, b, c}, Timeout: 100 * time.Millisecond}
	for name, l := range map[string]*Locker{"old": old, "new": next} {
		if _, err := l.Lock(ctx, "r"); !errors.Is(err, ErrTimeout) {
			t.Fatalf("%s group took the lock the joint holder has: %v", name, err)
		}
	}
	unlock()
	for name, l := range map[string]*Locker{"old": old, "new": next} {
		u, err := l.Lock(ctx, "r")
		if err != nil {
			t.Fatalf("%s group after the release: %v", name, err)
		}
		u()
	}
	// A majority of the new group alone (a and c, with b held by another
	// owner) is not enough: the old group has only a.
	_, _ = b.Lock(ctx, "s", "x", time.Minute)
	short := &Locker{Nodes: joint.Nodes, Groups: joint.Groups, Timeout: 100 * time.Millisecond}
	if _, err := short.Lock(ctx, "s"); !errors.Is(err, ErrTimeout) {
		t.Fatalf("joint lock with one node of the old group: %v", err)
	}
}

func TestNoQuorumTimesOut(t *testing.T) {
	l := &Locker{Nodes: []Node{NewTable(), down{}, down{}}, Timeout: 100 * time.Millisecond}
	if _, err := l.Lock(context.Background(), "r"); !errors.Is(err, ErrTimeout) {
		t.Fatalf("want timeout, got %v", err)
	}
}

func TestLeaseExpires(t *testing.T) {
	tb := NewTable()
	now := time.Now()
	tb.now = func() time.Time { return now }
	if ok, _ := tb.Lock(context.Background(), "r", "a", time.Second); !ok {
		t.Fatal("first lock")
	}
	if ok, _ := tb.Lock(context.Background(), "r", "b", time.Second); ok {
		t.Fatal("second owner got the lock")
	}
	now = now.Add(2 * time.Second) // the holder crashed and stopped refreshing
	if ok, _ := tb.Lock(context.Background(), "r", "b", time.Second); !ok {
		t.Fatal("expired lease was not taken over")
	}
	if ok, _ := tb.Refresh(context.Background(), "r", "a", time.Second); ok {
		t.Fatal("old owner refreshed a lease it lost")
	}
}
