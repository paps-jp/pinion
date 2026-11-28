// SPDX-License-Identifier: MIT OR Apache-2.0

package raft

import (
	"bytes"
	"fmt"
	"math/rand"
	"testing"
)

// simNode is a node with simulated stable storage.
type simNode struct {
	id      string
	core    *Core
	hard    HardState
	snap    *Snapshot
	stable  []Entry // after snap
	applied []Entry // state machine
	up      bool
}

type sim struct {
	t      *testing.T
	r      *rand.Rand
	nodes  map[string]*simNode
	order  []string
	net    []Message
	cut    map[[2]string]bool // dropped links
	drop   float64
	leader map[uint64]string // term -> leader (election safety)
	boot   Config
}

func newSim(t *testing.T, seed int64, ids ...string) *sim {
	s := &sim{t: t, r: rand.New(rand.NewSource(seed)), nodes: map[string]*simNode{}, cut: map[[2]string]bool{},
		leader: map[uint64]string{}, boot: Config{Voters: ids}}
	for _, id := range ids {
		s.add(id, s.boot)
	}
	return s
}

func (s *sim) add(id string, boot Config) *simNode {
	n := &simNode{id: id, up: true}
	n.core = NewCore(id, Restore{Bootstrap: boot}, Options{ElectionTicks: 10, HeartbeatTicks: 2, Rand: rand.New(rand.NewSource(s.r.Int63()))})
	s.nodes[id] = n
	s.order = append(s.order, id)
	return n
}

func (s *sim) restart(id string) {
	n := s.nodes[id]
	n.core = NewCore(id, Restore{Hard: n.hard, Snapshot: n.snap, Entries: append([]Entry(nil), n.stable...), Bootstrap: s.boot},
		Options{ElectionTicks: 10, HeartbeatTicks: 2, Rand: rand.New(rand.NewSource(s.r.Int63()))})
	// The state machine is rebuilt from the snapshot and the log on restart.
	n.applied = nil
	if n.snap != nil {
		n.applied = decodeApplied(n.snap.Data)
	}
	n.up = true
}

func encodeApplied(es []Entry) []byte {
	var b bytes.Buffer
	for _, e := range es {
		b.Write(EncodeMessage(Message{Entries: []Entry{e}}))
		b.WriteByte(0xff)
	}
	return b.Bytes()
}

func decodeApplied(b []byte) []Entry {
	var out []Entry
	for _, part := range bytes.Split(b, []byte{0xff}) {
		if len(part) == 0 {
			continue
		}
		m, _ := DecodeMessage(part)
		out = append(out, m.Entries...)
	}
	return out
}

func (s *sim) process(n *simNode) {
	for n.core.HasReady() {
		rd := n.core.Ready()
		if rd.Snapshot != nil {
			n.snap = rd.Snapshot
			n.stable = nil
			n.applied = decodeApplied(rd.Snapshot.Data)
		}
		n.hard = rd.Hard
		for _, e := range rd.Entries {
			// Replace stored entries with the same or higher index.
			base := uint64(0)
			if n.snap != nil {
				base = n.snap.Index
			}
			if k := int(e.Index - base - 1); k < len(n.stable) {
				n.stable = n.stable[:k]
			}
			n.stable = append(n.stable, e)
		}
		for _, m := range rd.Messages {
			if !s.cut[[2]string{m.From, m.To}] && s.r.Float64() >= s.drop {
				// Round-trip through the wire format.
				m2, err := DecodeMessage(EncodeMessage(m))
				if err != nil {
					s.t.Fatal(err)
				}
				s.net = append(s.net, m2)
			}
		}
		for _, e := range rd.Committed {
			if e.Type == EntryNormal {
				n.applied = append(n.applied, e)
			}
		}
		n.core.Advance(rd)
		st := n.core.Status()
		if st.State == "leader" {
			if prev, ok := s.leader[st.Term]; ok && prev != n.id {
				s.t.Fatalf("two leaders in term %d: %s and %s", st.Term, prev, n.id)
			}
			s.leader[st.Term] = n.id
		}
	}
}

// step runs one round: tick everybody, deliver a random subset of messages.
func (s *sim) step() {
	for _, id := range s.order {
		n := s.nodes[id]
		if n.up {
			n.core.Tick()
			s.process(n)
		}
	}
	s.r.Shuffle(len(s.net), func(i, j int) { s.net[i], s.net[j] = s.net[j], s.net[i] })
	msgs := s.net
	s.net = nil
	for _, m := range msgs {
		n := s.nodes[m.To]
		if n == nil || !n.up || s.cut[[2]string{m.From, m.To}] {
			continue
		}
		n.core.Step(m)
		s.process(n)
	}
}

func (s *sim) leaderNode() *simNode {
	for _, id := range s.order {
		n := s.nodes[id]
		if n.up && n.core.Status().State == "leader" {
			return n
		}
	}
	return nil
}

func (s *sim) partition(groups ...[]string) {
	s.cut = map[[2]string]bool{}
	in := map[string]int{}
	for g, ids := range groups {
		for _, id := range ids {
			in[id] = g
		}
	}
	for _, a := range s.order {
		for _, b := range s.order {
			if in[a] != in[b] {
				s.cut[[2]string{a, b}] = true
			}
		}
	}
}

func (s *sim) heal() { s.cut = map[[2]string]bool{} }

// checkSafety verifies that applied logs are prefixes of each other.
func (s *sim) checkSafety() {
	var longest []Entry
	for _, id := range s.order {
		a := s.nodes[id].applied
		if len(a) > len(longest) {
			longest = a
		}
	}
	for _, id := range s.order {
		for i, e := range s.nodes[id].applied {
			if e.Index != longest[i].Index || e.Term != longest[i].Term || !bytes.Equal(e.Data, longest[i].Data) {
				s.t.Fatalf("node %s applied %d:%d %q but another node applied %d:%d %q",
					id, e.Index, e.Term, e.Data, longest[i].Index, longest[i].Term, longest[i].Data)
			}
		}
	}
}

func (s *sim) propose(data string) bool {
	l := s.leaderNode()
	if l == nil {
		return false
	}
	_, err := l.core.Propose([]byte(data))
	s.process(l)
	return err == nil
}

func (s *sim) run(rounds int) {
	for i := 0; i < rounds; i++ {
		s.step()
		s.checkSafety()
	}
}

func (s *sim) waitApplied(data string, rounds int) {
	s.t.Helper()
	for i := 0; i < rounds; i++ {
		ok := true
		for _, id := range s.order {
			n := s.nodes[id]
			if !n.up || !n.core.conf.IsMember(id) {
				continue
			}
			found := false
			for _, e := range n.applied {
				if string(e.Data) == data {
					found = true
				}
			}
			ok = ok && found
		}
		if ok {
			return
		}
		s.step()
		s.checkSafety()
	}
	s.t.Fatalf("%q was not applied on every node", data)
}

func TestElectionAndReplication(t *testing.T) {
	s := newSim(t, 1, "a", "b", "c")
	s.run(60)
	if s.leaderNode() == nil {
		t.Fatal("no leader elected")
	}
	for i := 0; i < 20; i++ {
		if !s.propose(fmt.Sprintf("v%d", i)) {
			t.Fatal("propose failed")
		}
		s.run(3)
	}
	s.waitApplied("v19", 100)
}

func TestSingleNode(t *testing.T) {
	s := newSim(t, 2, "solo")
	s.run(30)
	if s.leaderNode() == nil || !s.propose("x") {
		t.Fatal("single node did not become leader")
	}
	s.waitApplied("x", 10)
}

func TestRandomFaults(t *testing.T) {
	for seed := int64(1); seed <= 20; seed++ {
		s := newSim(t, seed, "n1", "n2", "n3", "n4", "n5")
		s.drop = 0.1
		next := 0
		for round := 0; round < 1500; round++ {
			switch s.r.Intn(60) {
			case 0: // random partition
				ids := append([]string(nil), s.order...)
				s.r.Shuffle(len(ids), func(i, j int) { ids[i], ids[j] = ids[j], ids[i] })
				k := 1 + s.r.Intn(len(ids)-1)
				s.partition(ids[:k], ids[k:])
			case 1:
				s.heal()
			case 2: // crash and restart a node
				id := s.order[s.r.Intn(len(s.order))]
				s.nodes[id].up = false
				s.restart(id)
			}
			if s.r.Intn(3) == 0 && s.propose(fmt.Sprintf("s%d-%d", seed, next)) {
				next++
			}
			s.step()
			s.checkSafety()
		}
		// Liveness after healing.
		s.heal()
		s.drop = 0
		s.run(80)
		final := fmt.Sprintf("final-%d", seed)
		for i := 0; i < 50 && !s.propose(final); i++ {
			s.run(5)
		}
		s.waitApplied(final, 300)
	}
}

func TestMembershipChange(t *testing.T) {
	s := newSim(t, 3, "a", "b", "c")
	s.run(60)
	l := s.leaderNode()
	// Two voters at once is refused.
	if _, err := l.core.ProposeConfig(Config{Voters: []string{"a", "b", "c", "d", "e"}}); err != ErrInvalidConfig {
		t.Fatalf("double change: %v", err)
	}
	// Add d as a learner first, then promote it.
	s.add("d", Config{})
	if _, err := l.core.ProposeConfig(Config{Voters: []string{"a", "b", "c"}, Learners: []string{"d"}}); err != nil {
		t.Fatal(err)
	}
	s.process(l)
	s.run(30)
	s.propose("after-learner")
	s.waitApplied("after-learner", 100)
	l = s.leaderNode()
	if _, err := l.core.ProposeConfig(Config{Voters: []string{"a", "b", "c", "d"}}); err != nil {
		t.Fatal(err)
	}
	s.process(l)
	s.run(30)
	// Remove the current leader: another node takes over.
	l = s.leaderNode()
	var keep []string
	for _, v := range []string{"a", "b", "c", "d"} {
		if v != l.id {
			keep = append(keep, v)
		}
	}
	if _, err := l.core.ProposeConfig(Config{Voters: keep}); err != nil {
		t.Fatal(err)
	}
	s.process(l)
	s.run(150)
	nl := s.leaderNode()
	if nl == nil || nl.id == l.id {
		t.Fatalf("removed leader still leads: %v", nl)
	}
	s.propose("after-removal")
	for i := 0; i < 200; i++ {
		ok := true
		for _, id := range keep {
			found := false
			for _, e := range s.nodes[id].applied {
				if string(e.Data) == "after-removal" {
					found = true
				}
			}
			ok = ok && found
		}
		if ok {
			return
		}
		s.step()
	}
	t.Fatal("after-removal not applied on the remaining voters")
}

func TestSnapshotCatchUp(t *testing.T) {
	s := newSim(t, 4, "a", "b", "c")
	s.run(60)
	// c is cut off while the others commit and compact their logs.
	s.partition([]string{"a", "b"}, []string{"c"})
	s.run(30)
	for i := 0; i < 30; i++ {
		s.propose(fmt.Sprintf("x%d", i))
		s.run(2)
	}
	s.waitAppliedOn("x29", []string{"a", "b"})
	for _, id := range []string{"a", "b"} {
		n := s.nodes[id]
		idx := n.core.applied
		if err := n.core.Compact(idx, encodeApplied(n.applied)); err != nil {
			t.Fatal(err)
		}
		n.snap = n.core.snap
		n.stable = append([]Entry(nil), n.core.ents...)
	}
	s.heal()
	s.waitApplied("x29", 200)
	if s.nodes["c"].snap == nil {
		t.Fatal("c caught up without a snapshot")
	}
	// c restarts from its snapshot.
	s.restart("c")
	s.propose("after-restart")
	s.waitApplied("after-restart", 200)
}

func (s *sim) waitAppliedOn(data string, ids []string) {
	for i := 0; i < 300; i++ {
		ok := true
		for _, id := range ids {
			found := false
			for _, e := range s.nodes[id].applied {
				if string(e.Data) == data {
					found = true
				}
			}
			ok = ok && found
		}
		if ok {
			return
		}
		s.step()
	}
	s.t.Fatalf("%q not applied on %v", data, ids)
}
