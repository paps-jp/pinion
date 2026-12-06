// SPDX-License-Identifier: MIT OR Apache-2.0

package server_test

import (
	"testing"
	"time"
)

// leaderOf returns the index of the node that reports itself as the
// metadata leader (-1: none).
func leaderOf(nodes []*testNode) int {
	for i, nd := range nodes {
		for _, st := range nd.inst.Nodes() {
			if st.Self && st.Raft == "leader" {
				return i
			}
		}
	}
	return -1
}

func TestHandOverMovesTheMetadataLeader(t *testing.T) {
	nodes := startCluster(t, 3, 2)
	li := -1
	for deadline := time.Now().Add(20 * time.Second); li < 0; {
		if li = leaderOf(nodes); li < 0 {
			if time.Now().After(deadline) {
				t.Fatal("no metadata leader")
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	// The leader keeps running: only the hand-over can move the role.
	nodes[li].inst.HandOver()
	for deadline := time.Now().Add(5 * time.Second); ; {
		if n := leaderOf(nodes); n >= 0 && n != li {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the leader is still node %d", leaderOf(nodes)+1)
		}
		time.Sleep(50 * time.Millisecond)
	}
	// A node that does not lead does nothing.
	other := (li + 1) % len(nodes)
	if leaderOf(nodes) == other {
		other = (other + 1) % len(nodes)
	}
	before := leaderOf(nodes)
	nodes[other].inst.HandOver()
	if after := leaderOf(nodes); after != before {
		t.Fatalf("a follower's hand-over moved the leader from node %d to %d", before+1, after+1)
	}
}
