// SPDX-License-Identifier: MIT OR Apache-2.0

package raft

import (
	"errors"
	"fmt"
	"testing"
)

func TestTransferLeadership(t *testing.T) {
	s := newSim(t, 7, "a", "b", "c")
	s.run(60)
	l := s.leaderNode()
	if l == nil {
		t.Fatal("no leader elected")
	}
	var to string
	for _, id := range s.order {
		if id != l.id {
			to = id
			break
		}
	}
	// The target misses some entries first: the leader brings it up to date
	// before it hands over.
	s.partition([]string{l.id}, []string{to})
	for i := 0; i < 5; i++ {
		if !s.propose(fmt.Sprintf("v%d", i)) {
			t.Fatal("propose failed")
		}
		s.run(1)
	}
	s.heal()
	if err := l.core.TransferLeadership(l.id); !errors.Is(err, ErrNotVoter) {
		t.Fatalf("transfer to itself: %v", err)
	}
	if err := s.nodes[to].core.TransferLeadership(l.id); !errors.Is(err, ErrNotLeader) {
		t.Fatalf("transfer from a follower: %v", err)
	}
	if err := l.core.TransferLeadership(to); err != nil {
		t.Fatal(err)
	}
	s.process(l)
	// Well within an election timeout (10 ticks), while the old leader still
	// sends heartbeats: only the hand-over can elect another node.
	for i := 0; i < 9; i++ {
		s.step()
		s.checkSafety()
		if n := s.leaderNode(); n != nil && n.id == to {
			break
		}
	}
	if n := s.leaderNode(); n == nil || n.id != to {
		t.Fatalf("leader after the hand-over: %v", n)
	}
	if !s.propose("after") {
		t.Fatal("the new leader does not take proposals")
	}
	s.waitApplied("after", 100)
	s.waitApplied("v4", 100)
}

func TestTransferLeadershipGivesUp(t *testing.T) {
	s := newSim(t, 8, "a", "b", "c")
	s.run(60)
	l := s.leaderNode()
	if l == nil {
		t.Fatal("no leader elected")
	}
	var to string
	for _, id := range s.order {
		if id != l.id {
			to = id
			break
		}
	}
	// The target is unreachable: the leader leads on.
	s.nodes[to].up = false
	if err := l.core.TransferLeadership(to); err != nil {
		t.Fatal(err)
	}
	s.process(l)
	s.run(30)
	if n := s.leaderNode(); n == nil || n.id != l.id {
		t.Fatalf("leader after a failed hand-over: %v", n)
	}
	if l.core.transferee != "" {
		t.Fatal("the hand-over was not given up")
	}
}
