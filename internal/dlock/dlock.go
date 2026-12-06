// SPDX-License-Identifier: MIT OR Apache-2.0

// Package dlock implements distributed exclusive locks for multi-node
// deployments. A lock is held when a majority of the nodes granted it; every
// grant is a lease that expires unless the holder refreshes it, so a crashed
// holder never blocks a key forever.
package dlock

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"math/big"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/proto"
	"github.com/paps-jp/pinion/internal/rpc"
)

// Defaults.
const (
	DefaultTTL     = 30 * time.Second
	refreshEvery   = DefaultTTL / 3
	DefaultTimeout = 30 * time.Second
)

// ErrTimeout is returned when a lock could not be acquired in time.
var ErrTimeout = errors.New("timed out waiting for a distributed lock (another writer holds it, or too few nodes are reachable)")

// Node grants leases on one node.
type Node interface {
	Lock(ctx context.Context, resource, owner string, ttl time.Duration) (bool, error)
	Refresh(ctx context.Context, resource, owner string, ttl time.Duration) (bool, error)
	Unlock(ctx context.Context, resource, owner string) error
}

// ---------------------------------------------------------------- lease table

// Table is the lease table of one node. It implements Node.
type Table struct {
	mu  sync.Mutex
	m   map[string]lease
	now func() time.Time
}

type lease struct {
	owner   string
	expires time.Time
}

// NewTable returns an empty table.
func NewTable() *Table { return &Table{m: map[string]lease{}, now: time.Now} }

func (t *Table) Lock(_ context.Context, res, owner string, ttl time.Duration) (bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	if l, ok := t.m[res]; ok && l.owner != owner && now.Before(l.expires) {
		return false, nil
	}
	t.m[res] = lease{owner: owner, expires: now.Add(ttl)}
	if len(t.m) > 4096 {
		for k, l := range t.m {
			if now.After(l.expires) {
				delete(t.m, k)
			}
		}
	}
	return true, nil
}

func (t *Table) Refresh(_ context.Context, res, owner string, ttl time.Duration) (bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	l, ok := t.m[res]
	if !ok || l.owner != owner {
		return false, nil
	}
	l.expires = t.now().Add(ttl)
	t.m[res] = l
	return true, nil
}

func (t *Table) Unlock(_ context.Context, res, owner string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if l, ok := t.m[res]; ok && l.owner == owner {
		delete(t.m, res)
	}
	return nil
}

// ---------------------------------------------------------------- RPC

const (
	mLock    = "/pinion.lock.v1.Locker/Lock"
	mRefresh = "/pinion.lock.v1.Locker/Refresh"
	mUnlock  = "/pinion.lock.v1.Locker/Unlock"
)

func encode(res, owner string, ttl time.Duration) []byte {
	e := proto.NewEncoder(len(res) + len(owner) + 16)
	e.String(1, res)
	e.String(2, owner)
	e.Int64(3, int64(ttl/time.Millisecond))
	return e.Bytes()
}

func decode(b []byte) (res, owner string, ttl time.Duration, err error) {
	err = proto.Decode(b, func(f proto.Field) error {
		switch f.Num {
		case 1:
			res = f.String()
		case 2:
			owner = f.String()
		case 3:
			ttl = time.Duration(f.Int64()) * time.Millisecond
		}
		return nil
	})
	if ttl <= 0 || ttl > 10*time.Minute {
		ttl = DefaultTTL
	}
	return
}

func granted(ok bool) []byte {
	e := proto.NewEncoder(2)
	e.Bool(1, ok)
	return e.Bytes()
}

// Register serves t over RPC.
func (t *Table) Register(srv *rpc.Server) {
	srv.Unary(mLock, func(ctx context.Context, b []byte) ([]byte, error) {
		res, owner, ttl, err := decode(b)
		if err != nil {
			return nil, rpc.Errorf(rpc.InvalidArgument, "%v", err)
		}
		ok, _ := t.Lock(ctx, res, owner, ttl)
		return granted(ok), nil
	})
	srv.Unary(mRefresh, func(ctx context.Context, b []byte) ([]byte, error) {
		res, owner, ttl, err := decode(b)
		if err != nil {
			return nil, rpc.Errorf(rpc.InvalidArgument, "%v", err)
		}
		ok, _ := t.Refresh(ctx, res, owner, ttl)
		return granted(ok), nil
	})
	srv.Unary(mUnlock, func(ctx context.Context, b []byte) ([]byte, error) {
		res, owner, _, err := decode(b)
		if err != nil {
			return nil, rpc.Errorf(rpc.InvalidArgument, "%v", err)
		}
		return nil, t.Unlock(ctx, res, owner)
	})
}

// Remote is a Node reached over RPC.
type Remote struct{ C *rpc.Client }

func (r Remote) call(ctx context.Context, m, res, owner string, ttl time.Duration) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	resp, err := r.C.Unary(ctx, m, encode(res, owner, ttl))
	if err != nil {
		return false, err
	}
	ok := false
	err = proto.Decode(resp, func(f proto.Field) error {
		if f.Num == 1 {
			ok = f.Bool()
		}
		return nil
	})
	return ok, err
}

func (r Remote) Lock(ctx context.Context, res, owner string, ttl time.Duration) (bool, error) {
	return r.call(ctx, mLock, res, owner, ttl)
}

func (r Remote) Refresh(ctx context.Context, res, owner string, ttl time.Duration) (bool, error) {
	return r.call(ctx, mRefresh, res, owner, ttl)
}

func (r Remote) Unlock(ctx context.Context, res, owner string) error {
	_, err := r.call(ctx, mUnlock, res, owner, 0)
	return err
}

// ---------------------------------------------------------------- locker

// Locker acquires locks on a majority of nodes.
type Locker struct {
	Nodes []Node
	// Groups, when set, are groups of Nodes (by index): a lock then needs a
	// majority of every group instead of a majority of Nodes. A node in
	// several groups grants the lock once, so the groups never compete
	// with each other for it (the lock service while it moves to other
	// nodes).
	Groups  [][]int
	TTL     time.Duration
	Timeout time.Duration
	// OnLost is called when a held lock can no longer be refreshed on a
	// majority (e.g. a network partition); it may be nil.
	OnLost func(resource string)
}

// quorate reports whether the grants in got make a majority of Nodes, or
// of every group.
func (l *Locker) quorate(got []bool) bool {
	if len(l.Groups) == 0 {
		return count(got) >= len(l.Nodes)/2+1
	}
	for _, g := range l.Groups {
		n := 0
		for _, i := range g {
			if i < len(got) && got[i] {
				n++
			}
		}
		if n < len(g)/2+1 {
			return false
		}
	}
	return true
}

func (l *Locker) ttl() time.Duration {
	if l.TTL > 0 {
		return l.TTL
	}
	return DefaultTTL
}

func newOwner() string {
	var b [12]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// each calls fn on every node in parallel and counts the grants.
func (l *Locker) each(fn func(Node) (bool, error)) []bool {
	out := make([]bool, len(l.Nodes))
	var wg sync.WaitGroup
	for i, n := range l.Nodes {
		wg.Add(1)
		go func(i int, n Node) {
			defer wg.Done()
			ok, err := fn(n)
			out[i] = ok && err == nil
		}(i, n)
	}
	wg.Wait()
	return out
}

func count(v []bool) int {
	n := 0
	for _, b := range v {
		if b {
			n++
		}
	}
	return n
}

// Lock acquires resource and returns the function that releases it.
func (l *Locker) Lock(ctx context.Context, resource string) (func(), error) {
	timeout := l.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	owner := newOwner()
	ttl := l.ttl()
	for attempt := 0; ; attempt++ {
		got := l.each(func(n Node) (bool, error) { return n.Lock(ctx, resource, owner, ttl) })
		if l.quorate(got) {
			return l.held(resource, owner), nil
		}
		// Release partial grants so another contender can win.
		l.release(resource, owner, got)
		wait := time.Duration(5+attempt*5) * time.Millisecond
		if wait > 250*time.Millisecond {
			wait = 250 * time.Millisecond
		}
		j, _ := rand.Int(rand.Reader, big.NewInt(int64(wait)))
		select {
		case <-ctx.Done():
			return nil, ErrTimeout
		case <-time.After(wait/2 + time.Duration(j.Int64())/2):
		}
	}
}

func (l *Locker) release(resource, owner string, which []bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i, n := range l.Nodes {
		if which != nil && !which[i] {
			continue
		}
		wg.Add(1)
		go func(n Node) {
			defer wg.Done()
			_ = n.Unlock(ctx, resource, owner)
		}(n)
	}
	wg.Wait()
}

// held keeps the leases alive until the returned function is called.
func (l *Locker) held(resource, owner string) func() {
	stop := make(chan struct{})
	done := make(chan struct{})
	ttl := l.ttl()
	go func() {
		defer close(done)
		t := time.NewTicker(ttl / 3)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				ctx, cancel := context.WithTimeout(context.Background(), ttl/3)
				ok := l.each(func(n Node) (bool, error) { return n.Refresh(ctx, resource, owner, ttl) })
				cancel()
				if !l.quorate(ok) && l.OnLost != nil {
					l.OnLost(resource)
				}
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			close(stop)
			<-done
			l.release(resource, owner, nil)
		})
	}
}
