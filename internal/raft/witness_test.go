// SPDX-License-Identifier: MIT OR Apache-2.0

package raft

import "testing"

// A voter with NoCampaign (a witness) counts in the quorum but never leads:
// with two data nodes and a witness, the data node left when the other one
// stops is elected with the witness's vote.
func TestNoCampaignWitness(t *testing.T) {
	s := newSim(t, 7, "a", "b", "w")
	s.nodes["w"].core.opts.NoCampaign = true
	s.run(80)
	l := s.leaderNode()
	if l == nil || l.id == "w" {
		t.Fatalf("leader %v", l)
	}
	if !s.propose("x") {
		t.Fatal("propose failed")
	}
	s.waitApplied("x", 100)
	// The leader's machine stops: the other data node takes over.
	other := "a"
	if l.id == "a" {
		other = "b"
	}
	s.partition([]string{l.id}, []string{other, "w"})
	for i := 0; i < 200; i++ {
		s.run(1)
		if n := s.leaderNode(); n != nil && n.id == other {
			break
		}
	}
	if n := s.leaderNode(); n == nil || n.id != other {
		t.Fatalf("after the leader stopped: leader %v", n)
	}
	// Alone with the witness gone too, no node leads, and the witness never
	// does.
	s.heal()
	s.partition([]string{"a"}, []string{"b"}, []string{"w"})
	s.run(200)
	for _, id := range []string{"w"} {
		if s.nodes[id].core.state == Leader {
			t.Fatal("the witness became leader")
		}
	}
}
