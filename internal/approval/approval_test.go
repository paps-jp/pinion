// SPDX-License-Identifier: MIT OR Apache-2.0

package approval

import (
	"context"
	"errors"
	"maps"
	"sync"
	"testing"
	"time"
)

type memBackend struct {
	mu sync.Mutex
	m  map[string][]byte
}

func (b *memBackend) Load() (map[string][]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return maps.Clone(b.m), nil
}
func (b *memBackend) Put(id string, v []byte) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.m[id] = v
	return nil
}
func (b *memBackend) Delete(id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.m, id)
	return nil
}

func TestLifecycle(t *testing.T) {
	now := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	var ran []string
	var events []string
	m := &Manager{Backend: &memBackend{m: map[string][]byte{}}, Now: func() time.Time { return now },
		Exec: func(_ context.Context, r Request) (string, error) {
			ran = append(ran, r.ID+":"+r.Token)
			if r.Tool == "fail" {
				return "", errors.New("boom")
			}
			return "ok", nil
		},
		Audit: func(e string, r Request) {
			if r.Token != "" {
				t.Errorf("audit sees the token")
			}
			events = append(events, e)
		}}
	ctx := context.Background()
	a, err := m.Create(Request{Tool: "put", Requester: "agent", Token: "secret-token", Summary: "write x"})
	if err != nil {
		t.Fatal(err)
	}
	if a.Status != Pending || a.Expires.Sub(a.Created) != time.Hour {
		t.Fatalf("created: %+v", a)
	}
	if _, err := m.Decide(ctx, a.ID, "agent", "", true); !errors.Is(err, ErrSelfApprove) {
		t.Fatalf("self approval: %v", err)
	}
	if len(ran) != 0 {
		t.Fatal("ran before approval")
	}
	d, err := m.Decide(ctx, a.ID, "alice", "", true)
	if err != nil || d.Status != Done || d.Result != "ok" || d.Approver != "alice" || d.Token != "" {
		t.Fatalf("approve: %+v %v", d, err)
	}
	if len(ran) != 1 || ran[0] != a.ID+":secret-token" {
		t.Fatalf("exec: %v", ran)
	}
	if _, err := m.Decide(ctx, a.ID, "alice", "", true); !errors.Is(err, ErrDecided) {
		t.Fatalf("second approval: %v", err)
	}
	got, _ := m.Get(a.ID)
	if got.Token != "" {
		t.Fatal("token kept after execution")
	}

	f, _ := m.Create(Request{Tool: "fail", Requester: "agent"})
	if d, _ := m.Decide(ctx, f.ID, "alice", "", true); d.Status != Failed || d.Error != "boom" {
		t.Fatalf("failed exec: %+v", d)
	}
	rj, _ := m.Create(Request{Tool: "put", Requester: "agent"})
	if d, _ := m.Decide(ctx, rj.ID, "alice", "", false); d.Status != Rejected || len(ran) != 2 {
		t.Fatalf("reject: %+v %v", d, ran)
	}
	ex, _ := m.Create(Request{Tool: "put", Requester: "agent"})
	now = now.Add(61 * time.Minute)
	if _, err := m.Decide(ctx, ex.ID, "alice", "", true); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired: %v", err)
	}
	if g, _ := m.Get(ex.ID); g.Status != Expired {
		t.Fatalf("expired status: %s", g.Status)
	}
	if _, err := m.Decide(ctx, "apr-none", "alice", "", true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
	want := []string{"created", "approved", "done", "created", "approved", "failed", "created", "rejected", "created"}
	if len(events) != len(want) {
		t.Fatalf("events %v", events)
	}
	for i := range want {
		if events[i] != want[i] {
			t.Fatalf("events %v", events)
		}
	}
	// Old decided requests are forgotten.
	now = now.Add(8 * 24 * time.Hour)
	if l, _ := m.List(); len(l) != 0 {
		t.Fatalf("old requests kept: %d", len(l))
	}
}

func TestRateLimits(t *testing.T) {
	now := time.Now()
	m := &Manager{Backend: &memBackend{m: map[string][]byte{}}, Now: func() time.Time { return now }, MaxPerMinute: 3, MaxPending: 4,
		Exec: func(context.Context, Request) (string, error) { return "", nil }}
	for i := 0; i < 3; i++ {
		if _, err := m.Create(Request{Requester: "a"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.Create(Request{Requester: "a"}); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("per minute: %v", err)
	}
	if _, err := m.Create(Request{Requester: "b"}); err != nil {
		t.Fatalf("other requester limited: %v", err)
	}
	now = now.Add(2 * time.Minute)
	if _, err := m.Create(Request{Requester: "a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Create(Request{Requester: "a"}); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("pending limit: %v", err)
	}
}

func TestSealed(t *testing.T) {
	b := &memBackend{m: map[string][]byte{}}
	m := &Manager{Backend: b, Seal: func(p []byte) ([]byte, error) { return append([]byte("S"), p...), nil },
		Open: func(c []byte) ([]byte, error) { return c[1:], nil }}
	r, _ := m.Create(Request{Requester: "a", Token: "tok"})
	if raw := b.m[r.ID]; raw[0] != 'S' {
		t.Fatal("not sealed")
	}
	if g, err := m.Get(r.ID); err != nil || g.Token != "tok" {
		t.Fatalf("open: %+v %v", g, err)
	}
}
