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
