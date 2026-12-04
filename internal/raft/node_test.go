// SPDX-License-Identifier: MIT OR Apache-2.0

package raft

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type listFSM struct {
	mu   sync.Mutex
	vals []string
}

func (f *listFSM) Apply(e Entry) {
	f.mu.Lock()
	f.vals = append(f.vals, string(e.Data))
	f.mu.Unlock()
}
func (f *listFSM) Snapshot() ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return []byte(strings.Join(f.vals, "\n")), nil
}
func (f *listFSM) Restore(b []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.vals = nil
	if len(b) > 0 {
		f.vals = strings.Split(string(b), "\n")
	}
	return nil
}
func (f *listFSM) get() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.vals...)
}

type memNet struct {
	mu    sync.Mutex
	nodes map[string]*Node
	down  map[string]bool
}

type memTransport struct {
	net  *memNet
	from string
}

func (t memTransport) Send(m Message) {
	t.net.mu.Lock()
	n := t.net.nodes[m.To]
	blocked := t.net.down[m.To] || t.net.down[t.from]
	t.net.mu.Unlock()
	if n != nil && !blocked {
		m2, _ := DecodeMessage(EncodeMessage(m))
		n.Step(m2)
	}
}

func startTestNode(t *testing.T, net *memNet, dir, id string, boot Config) (*Node, *listFSM) {
	fsm := &listFSM{}
	n, err := StartNode(NodeConfig{ID: id, Dir: filepath.Join(dir, id), Bootstrap: boot, FSM: fsm,
		Transport: memTransport{net: net, from: id}, Tick: 5 * time.Millisecond, SnapshotEvery: 20})
	if err != nil {
		t.Fatal(err)
	}
	net.mu.Lock()
	net.nodes[id] = n
	net.mu.Unlock()
	return n, fsm
}

func leaderOf(nodes map[string]*Node) *Node {
	for _, n := range nodes {
		if n.Status().State == "leader" {
			return n
		}
	}
	return nil
}

func proposeRetry(t *testing.T, net *memNet, data string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		net.mu.Lock()
		live := map[string]*Node{}
		for id, n := range net.nodes {
			if !net.down[id] {
				live[id] = n
			}
		}
		net.mu.Unlock()
		if l := leaderOf(live); l != nil {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			_, err := l.Propose(ctx, []byte(data))
			cancel()
			if err == nil {
				return
			}
			if !errors.Is(err, ErrNotLeader) && !errors.Is(err, ErrDropped) && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal(err)
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("could not commit %q", data)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// Nodes started at the same moment must not draw the same election
// timeouts: with one seed for all of them they time out together, every
// one votes for itself, and no leader is elected for as long as their
// clocks stay in step (seen with in-process clusters on Windows, whose clock
// is coarse).
func TestNodesStartedTogetherDrawDifferentTimeouts(t *testing.T) {
	dir := t.TempDir()
	const n = 8
	nodes := make([]*Node, n)
	var wg sync.WaitGroup
	for i := range nodes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := fmt.Sprintf("n%d", i)
			nd, err := StartNode(NodeConfig{ID: id, Dir: filepath.Join(dir, id), FSM: &listFSM{}, Transport: memTransport{net: &memNet{}}})
			if err != nil {
				t.Error(err)
				return
			}
			nodes[i] = nd
		}(i)
	}
	wg.Wait()
	for _, nd := range nodes {
		if nd != nil {
			nd.Stop() // the draws below must not race with the node's loop
		}
	}
	if t.Failed() {
		return
	}
	seen := map[string]int{}
	for i, nd := range nodes {
		var draws []int
		for range 8 {
			draws = append(draws, nd.core.opts.Rand.Intn(1<<30))
		}
		k := fmt.Sprint(draws)
		if j, ok := seen[k]; ok {
			t.Fatalf("nodes %d and %d draw the same election timeouts", j, i)
		}
		seen[k] = i
	}
}

func TestNodesReplicateRestartAndSnapshot(t *testing.T) {
	dir := t.TempDir()
	net := &memNet{nodes: map[string]*Node{}, down: map[string]bool{}}
	boot := Config{Voters: []string{"a", "b", "c"}}
	fsms := map[string]*listFSM{}
	for _, id := range boot.Voters {
		_, fsms[id] = startTestNode(t, net, dir, id, boot)
	}
	defer func() {
		for _, n := range net.nodes {
			n.Stop()
		}
	}()
	for i := 0; i < 50; i++ {
		proposeRetry(t, net, fmt.Sprintf("v%d", i))
	}
	// A retried proposal may be committed twice (the first attempt timed
	// out but still went through), so compare logs instead of lengths.
	last := func(id, want string) bool {
		v := fsms[id].get()
		return len(v) > 0 && v[len(v)-1] == want
	}
	for _, id := range boot.Voters {
		waitFor(t, id+" applies v49", func() bool { return last(id, "v49") })
	}
	// Stop c, keep writing (the others compact their logs), restart c from
	// its own disk: it catches up through a snapshot.
	net.mu.Lock()
	net.down["c"] = true
	c := net.nodes["c"]
	net.mu.Unlock()
	c.Stop()
	for i := 50; i < 100; i++ {
		proposeRetry(t, net, fmt.Sprintf("v%d", i))
	}
	net.mu.Lock()
	delete(net.down, "c")
	net.mu.Unlock()
	_, fsms["c"] = startTestNode(t, net, dir, "c", boot)
	waitFor(t, "a and b apply v99", func() bool { return last("a", "v99") && last("b", "v99") })
	waitFor(t, "c catches up", func() bool { return last("c", "v99") })
	if a, c := fsms["a"].get(), fsms["c"].get(); strings.Join(a, ",") != strings.Join(c, ",") {
		t.Fatalf("c's state differs from a's: %d vs %d entries", len(c), len(a))
	}
	// Restart everyone from disk: the state comes back.
	for _, id := range boot.Voters {
		net.nodes[id].Stop()
	}
	for _, id := range boot.Voters {
		_, fsms[id] = startTestNode(t, net, dir, id, boot)
	}
	proposeRetry(t, net, "after-restart")
	for _, id := range boot.Voters {
		waitFor(t, id+" after restart", func() bool { return last(id, "after-restart") })
	}
}
