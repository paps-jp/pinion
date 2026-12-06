// SPDX-License-Identifier: MIT OR Apache-2.0

// Package raft implements the Raft consensus algorithm (Ongaro & Ousterhout,
// "In Search of an Understandable Consensus Algorithm", and the PreVote,
// CheckQuorum and single-server membership change extensions from Ongaro's
// thesis). Pinion uses it for small, strongly consistent cluster metadata
// (members, IAM, cluster settings), not for object data.
//
// Core is a deterministic state machine without goroutines, clocks or I/O:
// the caller feeds it ticks and messages and handles its Ready output
// (persist the hard state and new entries, send messages, apply committed
// entries). Node wraps a Core with persistence, a transport and a clock.
package raft

import (
	"errors"
	"math/rand"
	"slices"
	"sort"
)

// EntryType distinguishes log entries.
type EntryType uint8

// Entry types.
const (
	EntryNormal EntryType = iota
	EntryConfig           // Data is an encoded Config
	EntryNoop             // appended by a new leader
)

// Entry is one log entry.
type Entry struct {
	Index, Term uint64
	Type        EntryType
	Data        []byte
}

// Config is the cluster membership: voters elect the leader and count for
// commitment, learners only receive the log.
type Config struct {
	Voters   []string
	Learners []string
}

// IsVoter reports whether id votes.
func (c Config) IsVoter(id string) bool { return slices.Contains(c.Voters, id) }

// IsMember reports whether id is a voter or a learner.
func (c Config) IsMember(id string) bool { return c.IsVoter(id) || slices.Contains(c.Learners, id) }

// Members returns voters and learners.
func (c Config) Members() []string { return append(append([]string(nil), c.Voters...), c.Learners...) }

func (c Config) clone() Config {
	return Config{Voters: append([]string(nil), c.Voters...), Learners: append([]string(nil), c.Learners...)}
}

// MsgType is the type of a message.
type MsgType uint8

// Message types.
const (
	MsgVote MsgType = iota + 1
	MsgVoteResp
	MsgPreVote
	MsgPreVoteResp
	MsgApp // also the heartbeat
	MsgAppResp
	MsgSnap
	// MsgTimeoutNow tells a follower to stand for election at once: the
	// leader hands its role over (it is stopping). Builds without it ignore
	// it, and the follower takes over once the leader is gone, as before.
	MsgTimeoutNow
)

// Message is exchanged between nodes.
type Message struct {
	Type     MsgType
	From, To string
	Term     uint64
	// MsgApp: index and term of the entry before Entries.
	// MsgVote/MsgPreVote: last index and term of the candidate's log.
	// MsgAppResp: the follower's last matching index (or, on reject, a hint).
	Index, LogTerm uint64
	Entries        []Entry
	Commit         uint64
	Reject         bool
	Snapshot       *Snapshot
	// Transfer marks the MsgVote of a node the leader handed its role to:
	// voters grant it even though they heard from that leader recently.
	Transfer bool
}

// Snapshot is the state machine state up to Index.
type Snapshot struct {
	Index, Term uint64
	Config      Config
	Data        []byte
}

// HardState must be persisted before messages are sent.
type HardState struct {
	Term   uint64
	Vote   string
	Commit uint64
}

// State is a node's role.
type State uint8

// Roles.
const (
	Follower State = iota
	PreCandidate
	Candidate
	Leader
)

func (s State) String() string {
	return [...]string{"follower", "pre-candidate", "candidate", "leader"}[s]
}

// Errors.
var (
	ErrNotLeader     = errors.New("raft: not the leader")
	ErrConfigPending = errors.New("raft: a membership change is still in progress")
	ErrInvalidConfig = errors.New("raft: membership changes must add or remove one voter at a time")
	ErrNotVoter      = errors.New("raft: leadership can only go to another voter")
)

type progress struct {
	match, next  uint64
	recentActive bool
}

// Options tune a Core.
type Options struct {
	// ElectionTicks is the minimum election timeout (randomized up to 2x).
	ElectionTicks int
	// HeartbeatTicks is the heartbeat interval.
	HeartbeatTicks int
	// MaxBatch bounds the entries per append message.
	MaxBatch int
	Rand     *rand.Rand
	// NoCampaign makes a voter that never starts an election: it votes and
	// counts in the quorum but never leads (a witness that holds no data).
	NoCampaign bool
}

// Core is the Raft state machine of one node.
type Core struct {
	id    string
	opts  Options
	state State
	term  uint64
	vote  string
	lead  string
	conf  Config

	// Log: entries after the snapshot.
	snap    *Snapshot
	snapIdx uint64
	snapTrm uint64
	ents    []Entry
	stabled uint64 // last index persisted
	commit  uint64
	applied uint64
	// pendingSnap must be persisted and applied by the caller.
	pendingSnap *Snapshot
	confIndex   uint64 // index of the latest config entry

	prs        map[string]*progress
	votes      map[string]bool
	elapsed    int
	hbElapsed  int
	timeout    int
	msgs       []Message
	prevHard   HardState
	checkCount int
	// transferee is the voter the leader hands its role to ("": none);
	// transferElapsed counts the ticks since, to give up after an election
	// timeout.
	transferee      string
	transferElapsed int
}

// Restore is the persisted state a Core starts from.
type Restore struct {
	Hard     HardState
	Snapshot *Snapshot
	Entries  []Entry // after the snapshot
	// Bootstrap is the initial membership of a brand new cluster (used when
	// neither the snapshot nor the log has a config).
	Bootstrap Config
}

// NewCore returns a core for node id.
func NewCore(id string, r Restore, o Options) *Core {
	if o.ElectionTicks <= 0 {
		o.ElectionTicks = 10
	}
	if o.HeartbeatTicks <= 0 {
		o.HeartbeatTicks = 2
	}
	if o.MaxBatch <= 0 {
		o.MaxBatch = 256
	}
	if o.Rand == nil {
		// The global source is seeded randomly, never from the clock.
		o.Rand = rand.New(rand.NewSource(rand.Int63()))
	}
	c := &Core{id: id, opts: o, term: r.Hard.Term, vote: r.Hard.Vote, conf: r.Bootstrap.clone()}
	if r.Snapshot != nil {
		c.snap = r.Snapshot
		c.snapIdx, c.snapTrm = r.Snapshot.Index, r.Snapshot.Term
		c.conf = r.Snapshot.Config.clone()
		c.applied = r.Snapshot.Index
		c.commit = r.Snapshot.Index
		c.confIndex = r.Snapshot.Index
	}
	for _, e := range r.Entries {
		if e.Index <= c.snapIdx {
			continue
		}
		c.ents = append(c.ents, e)
		if e.Type == EntryConfig {
			if cf, err := DecodeConfig(e.Data); err == nil {
				c.conf, c.confIndex = cf, e.Index
			}
		}
	}
	c.stabled = c.lastIndex()
	if r.Hard.Commit > c.commit && r.Hard.Commit <= c.lastIndex() {
		c.commit = r.Hard.Commit
	}
	c.prevHard = c.hardState()
	c.becomeFollower(c.term, "")
	return c
}

// ---------------------------------------------------------------- log helpers

func (c *Core) lastIndex() uint64 { return c.snapIdx + uint64(len(c.ents)) }

func (c *Core) lastTerm() uint64 {
	if len(c.ents) == 0 {
		return c.snapTrm
	}
	return c.ents[len(c.ents)-1].Term
}

// termAt returns the term of entry i; ok is false when i is unknown
// (compacted away or beyond the log).
func (c *Core) termAt(i uint64) (uint64, bool) {
	switch {
	case i == c.snapIdx:
		return c.snapTrm, true
	case i < c.snapIdx || i > c.lastIndex():
		return 0, false
	}
	return c.ents[i-c.snapIdx-1].Term, true
}

func (c *Core) entry(i uint64) Entry { return c.ents[i-c.snapIdx-1] }

// truncateFrom removes entries with index >= i.
func (c *Core) truncateFrom(i uint64) {
	if i <= c.snapIdx {
		return
	}
	c.ents = c.ents[:i-c.snapIdx-1]
	if c.stabled >= i {
		c.stabled = i - 1
	}
	// Re-derive the config if a config entry was removed.
	if c.confIndex >= i {
		c.confIndex = 0
		if c.snap != nil {
			c.conf, c.confIndex = c.snap.Config.clone(), c.snapIdx
		}
		for _, e := range c.ents {
			if e.Type == EntryConfig {
				if cf, err := DecodeConfig(e.Data); err == nil {
					c.conf, c.confIndex = cf, e.Index
				}
			}
		}
		c.resetProgress()
	}
}

func (c *Core) appendEntries(es ...Entry) {
	for _, e := range es {
		c.ents = append(c.ents, e)
		if e.Type == EntryConfig {
			if cf, err := DecodeConfig(e.Data); err == nil {
				c.conf, c.confIndex = cf, e.Index
				c.resetProgress()
			}
		}
	}
}

func (c *Core) upToDate(index, term uint64) bool {
	lt := c.lastTerm()
	return term > lt || term == lt && index >= c.lastIndex()
}

func (c *Core) quorum() int { return len(c.conf.Voters)/2 + 1 }

// ---------------------------------------------------------------- roles

func (c *Core) resetTimeout() {
	c.elapsed = 0
	c.hbElapsed = 0
	c.timeout = c.opts.ElectionTicks + c.opts.Rand.Intn(c.opts.ElectionTicks)
}

func (c *Core) becomeFollower(term uint64, lead string) {
	if term > c.term {
		c.term = term
		c.vote = ""
	}
	c.state = Follower
	c.lead = lead
	c.votes = nil
	c.transferee = ""
	c.resetTimeout()
}

func (c *Core) resetProgress() {
	if c.state != Leader {
		return
	}
	old := c.prs
	c.prs = map[string]*progress{}
	for _, id := range c.conf.Members() {
		if p, ok := old[id]; ok {
			c.prs[id] = p
		} else {
			c.prs[id] = &progress{next: c.lastIndex() + 1}
		}
	}
	if p, ok := c.prs[c.id]; ok {
		p.match, p.next = c.lastIndex(), c.lastIndex()+1
	}
}

func (c *Core) becomeLeader() {
	c.state = Leader
	c.lead = c.id
	c.votes = nil
	c.transferee = ""
	c.resetTimeout()
	c.prs = map[string]*progress{}
	for _, id := range c.conf.Members() {
		c.prs[id] = &progress{next: c.lastIndex() + 1, recentActive: true}
	}
	c.appendEntries(Entry{Index: c.lastIndex() + 1, Term: c.term, Type: EntryNoop})
	if p, ok := c.prs[c.id]; ok {
		p.match, p.next = c.lastIndex(), c.lastIndex()+1
	}
	c.maybeCommit()
	c.broadcastAppend()
}

func (c *Core) campaign(pre bool) { c.campaignAs(pre, false) }

// campaignAs starts an election; transfer marks the votes of a node the
// leader handed its role to (no pre-vote).
func (c *Core) campaignAs(pre, transfer bool) {
	if !c.conf.IsVoter(c.id) {
		c.resetTimeout()
		return
	}
	term := c.term + 1
	typ := MsgPreVote
	if pre {
		c.state = PreCandidate
	} else {
		c.term++
		c.vote = c.id
		c.state = Candidate
		term = c.term
		typ = MsgVote
	}
	c.lead = ""
	c.resetTimeout()
	c.votes = map[string]bool{c.id: true}
	if c.tally() >= c.quorum() {
		if pre {
			c.campaign(false)
		} else {
			c.becomeLeader()
		}
		return
	}
	for _, id := range c.conf.Voters {
		if id != c.id {
			c.send(Message{Type: typ, To: id, Term: term, Index: c.lastIndex(), LogTerm: c.lastTerm(), Transfer: transfer})
		}
	}
}

func (c *Core) tally() int {
	n := 0
	for id, ok := range c.votes {
		if ok && c.conf.IsVoter(id) {
			n++
		}
	}
	return n
}

func (c *Core) send(m Message) {
	m.From = c.id
	if m.Term == 0 {
		m.Term = c.term
	}
	c.msgs = append(c.msgs, m)
}

// ---------------------------------------------------------------- replication

func (c *Core) sendAppend(to string) {
	p := c.prs[to]
	if p == nil || to == c.id {
		return
	}
	prev := p.next - 1
	prevTerm, ok := c.termAt(prev)
	if !ok {
		// The follower needs entries we compacted: send the snapshot.
		if c.snap != nil {
			c.send(Message{Type: MsgSnap, To: to, Snapshot: c.snap})
			p.next = c.snap.Index + 1
		}
		return
	}
	var es []Entry
	for i := p.next; i <= c.lastIndex() && len(es) < c.opts.MaxBatch; i++ {
		es = append(es, c.entry(i))
	}
	c.send(Message{Type: MsgApp, To: to, Index: prev, LogTerm: prevTerm, Entries: es, Commit: c.commit})
	if len(es) > 0 {
		p.next = es[len(es)-1].Index + 1 // optimistic pipelining
	}
}

func (c *Core) broadcastAppend() {
	for id := range c.prs {
		c.sendAppend(id)
	}
}

func (c *Core) maybeCommit() bool {
	var m []uint64
	for _, id := range c.conf.Voters {
		if p, ok := c.prs[id]; ok {
			m = append(m, p.match)
		} else {
			m = append(m, 0)
		}
	}
	if len(m) == 0 {
		return false
	}
	sort.Slice(m, func(i, j int) bool { return m[i] > m[j] })
	q := m[c.quorum()-1]
	if q > c.commit {
		if t, ok := c.termAt(q); ok && t == c.term {
			c.commit = q
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- inputs

// Tick advances the logical clock by one tick.
func (c *Core) Tick() {
	switch c.state {
	case Leader:
		c.hbElapsed++
		c.elapsed++
		if c.transferee != "" {
			c.transferElapsed++
			if c.transferElapsed >= c.opts.ElectionTicks {
				c.transferee = "" // the hand-over did not happen: lead on
			}
		}
		if c.hbElapsed >= c.opts.HeartbeatTicks {
			c.hbElapsed = 0
			c.broadcastAppend()
		}
		if c.elapsed >= c.opts.ElectionTicks {
			c.elapsed = 0
			// CheckQuorum: step down when a majority stopped answering
			// (this leader is probably partitioned away).
			active := 0
			for _, id := range c.conf.Voters {
				if p, ok := c.prs[id]; ok && (p.recentActive || id == c.id) {
					active++
				}
				if p, ok := c.prs[id]; ok && id != c.id {
					p.recentActive = false
				}
			}
			if active < c.quorum() {
				c.becomeFollower(c.term, "")
			}
		}
	default:
		c.elapsed++
		if c.elapsed >= c.timeout {
			if c.opts.NoCampaign {
				// The leader is gone as far as this node knows: it votes
				// for the node that stands, but does not stand itself.
				c.lead = ""
				c.elapsed = c.timeout
				return
			}
			c.campaign(true)
		}
	}
}

// Campaign starts an election now (tests and leadership hand-over).
func (c *Core) Campaign() { c.campaign(true) }

// TransferLeadership hands the leader's role to the voter to: once to's log
// is up to date it is told to stand for election at once, and wins it
// before the other voters would have noticed the leader is gone. The leader
// stays leader meanwhile and gives up after an election timeout.
func (c *Core) TransferLeadership(to string) error {
	if c.state != Leader {
		return ErrNotLeader
	}
	if to == c.id || !c.conf.IsVoter(to) {
		return ErrNotVoter
	}
	c.transferee, c.transferElapsed = to, 0
	if p := c.prs[to]; p != nil && p.match == c.lastIndex() {
		c.send(Message{Type: MsgTimeoutNow, To: to})
	} else {
		c.sendAppend(to)
	}
	return nil
}

// Propose appends data to the log (leader only) and returns its index.
func (c *Core) Propose(data []byte) (uint64, error) {
	return c.propose(EntryNormal, data)
}

// ProposeConfig proposes a membership that differs from the current one by
// a single voter (learners may change freely).
func (c *Core) ProposeConfig(cf Config) (uint64, error) {
	if c.state != Leader {
		return 0, ErrNotLeader
	}
	if c.confIndex > c.commit {
		return 0, ErrConfigPending
	}
	added, removed := 0, 0
	for _, v := range cf.Voters {
		if !c.conf.IsVoter(v) {
			added++
		}
	}
	for _, v := range c.conf.Voters {
		if !cf.IsVoter(v) {
			removed++
		}
	}
	if added+removed > 1 || len(cf.Voters) == 0 {
		return 0, ErrInvalidConfig
	}
	return c.propose(EntryConfig, EncodeConfig(cf))
}

func (c *Core) propose(t EntryType, data []byte) (uint64, error) {
	if c.state != Leader {
		return 0, ErrNotLeader
	}
	e := Entry{Index: c.lastIndex() + 1, Term: c.term, Type: t, Data: data}
	c.appendEntries(e)
	if p, ok := c.prs[c.id]; ok {
		p.match, p.next = e.Index, e.Index+1
	}
	c.maybeCommit()
	c.broadcastAppend()
	return e.Index, nil
}

// Step processes a message from another node.
func (c *Core) Step(m Message) {
	switch {
	case m.Term > c.term:
		if m.Type == MsgPreVote || m.Type == MsgPreVoteResp && !m.Reject {
			break // pre-votes never change terms
		}
		if (m.Type == MsgVote || m.Type == MsgPreVote) && !m.Transfer && c.lead != "" && c.elapsed < c.opts.ElectionTicks {
			// We heard from a leader recently: do not let a node that
			// merely lost contact disrupt the cluster (unless the leader
			// handed its role to it).
			return
		}
		lead := ""
		if m.Type == MsgApp || m.Type == MsgSnap {
			lead = m.From
		}
		c.becomeFollower(m.Term, lead)
	case m.Term < c.term:
		switch m.Type {
		case MsgApp, MsgSnap:
			// A stale leader: tell it about the newer term.
			c.send(Message{Type: MsgAppResp, To: m.From})
		case MsgPreVote:
			c.send(Message{Type: MsgPreVoteResp, To: m.From, Reject: true})
		}
		return
	}

	switch m.Type {
	case MsgVote, MsgPreVote:
		pre := m.Type == MsgPreVote
		can := c.vote == m.From || c.vote == "" && c.lead == "" || pre && m.Term > c.term
		grant := can && c.upToDate(m.Index, m.LogTerm)
		resp := MsgVoteResp
		if pre {
			resp = MsgPreVoteResp
		}
		if grant {
			if !pre {
				c.vote = m.From
				c.elapsed = 0
			}
			c.send(Message{Type: resp, To: m.From, Term: m.Term})
		} else {
			c.send(Message{Type: resp, To: m.From, Reject: true})
		}
	case MsgVoteResp, MsgPreVoteResp:
		want := Candidate
		if m.Type == MsgPreVoteResp {
			want = PreCandidate
		}
		if c.state != want {
			return
		}
		c.votes[m.From] = !m.Reject
		if c.tally() >= c.quorum() {
			if want == PreCandidate {
				c.campaign(false)
			} else {
				c.becomeLeader()
			}
			return
		}
		rejected := 0
		for id, ok := range c.votes {
			if !ok && c.conf.IsVoter(id) {
				rejected++
			}
		}
		if rejected >= c.quorum() {
			c.becomeFollower(c.term, "")
		}
	case MsgApp:
		if c.state != Follower {
			c.becomeFollower(m.Term, m.From)
		}
		c.lead = m.From
		c.elapsed = 0
		c.handleAppend(m)
	case MsgAppResp:
		if c.state != Leader {
			return
		}
		p := c.prs[m.From]
		if p == nil {
			return
		}
		p.recentActive = true
		if m.Reject {
			next := min(m.Index+1, p.next-1)
			if next <= p.match {
				next = p.match + 1
			}
			if next < 1 {
				next = 1
			}
			p.next = next
			c.sendAppend(m.From)
			return
		}
		if m.Index > p.match {
			p.match = m.Index
		}
		if p.next <= p.match {
			p.next = p.match + 1
		}
		if m.From == c.transferee && p.match == c.lastIndex() {
			c.send(Message{Type: MsgTimeoutNow, To: m.From})
		}
		if c.maybeCommit() {
			c.broadcastAppend()
		} else if p.next <= c.lastIndex() {
			c.sendAppend(m.From)
		}
	case MsgSnap:
		if c.state != Follower {
			c.becomeFollower(m.Term, m.From)
		}
		c.lead = m.From
		c.elapsed = 0
		c.handleSnapshot(m)
	case MsgTimeoutNow:
		// The leader of this term hands its role over.
		if c.state == Follower && m.From == c.lead && !c.opts.NoCampaign {
			c.campaignAs(false, true)
		}
	}
}

func (c *Core) handleAppend(m Message) {
	if m.Index < c.commit {
		c.send(Message{Type: MsgAppResp, To: m.From, Index: c.commit})
		return
	}
	t, ok := c.termAt(m.Index)
	if !ok || t != m.LogTerm {
		var hint uint64
		if !ok {
			hint = c.lastIndex() // our log is shorter
		} else {
			// The entry at m.Index conflicts: skip back over its whole term.
			hint = m.Index - 1
			for hint > c.commit {
				if ht, _ := c.termAt(hint); ht != t {
					break
				}
				hint--
			}
		}
		c.send(Message{Type: MsgAppResp, To: m.From, Index: hint, Reject: true})
		return
	}
	last := m.Index
	for _, e := range m.Entries {
		if e.Index <= c.snapIdx {
			last = e.Index
			continue
		}
		if et, ok := c.termAt(e.Index); ok {
			if et == e.Term {
				last = e.Index
				continue
			}
			c.truncateFrom(e.Index)
		}
		c.appendEntries(e)
		last = e.Index
	}
	if nc := min(m.Commit, last); nc > c.commit {
		c.commit = nc
	}
	c.send(Message{Type: MsgAppResp, To: m.From, Index: last})
}

func (c *Core) handleSnapshot(m Message) {
	s := m.Snapshot
	if s == nil || s.Index <= c.commit {
		c.send(Message{Type: MsgAppResp, To: m.From, Index: c.commit})
		return
	}
	if t, ok := c.termAt(s.Index); ok && t == s.Term {
		// We already have the log up to the snapshot: just commit.
		c.commit = s.Index
		c.send(Message{Type: MsgAppResp, To: m.From, Index: c.lastIndex()})
		return
	}
	c.restoreSnapshot(s)
	c.send(Message{Type: MsgAppResp, To: m.From, Index: s.Index})
}

func (c *Core) restoreSnapshot(s *Snapshot) {
	c.snap = s
	c.snapIdx, c.snapTrm = s.Index, s.Term
	c.ents = nil
	c.stabled = s.Index
	c.commit = s.Index
	c.applied = s.Index
	c.conf = s.Config.clone()
	c.confIndex = s.Index
	c.pendingSnap = s
}

// Compact records a snapshot of the state machine at index (which must be
// applied) and drops the log before it.
func (c *Core) Compact(index uint64, data []byte) error {
	if index > c.applied || index <= c.snapIdx {
		return errors.New("raft: invalid compaction index")
	}
	t, _ := c.termAt(index)
	conf := c.conf.clone()
	if c.confIndex > index {
		return ErrConfigPending
	}
	c.snap = &Snapshot{Index: index, Term: t, Config: conf, Data: data}
	c.ents = append([]Entry(nil), c.ents[index-c.snapIdx:]...)
	c.snapIdx, c.snapTrm = index, t
	return nil
}

// ---------------------------------------------------------------- output

func (c *Core) hardState() HardState { return HardState{Term: c.term, Vote: c.vote, Commit: c.commit} }

// Ready is the work the caller must do, in order: persist Snapshot, Hard and
// Entries; send Messages; apply Snapshot (if any) and Committed.
type Ready struct {
	Hard      HardState
	HardDirty bool
	Snapshot  *Snapshot
	// Entries must be appended to stable storage, replacing any stored
	// entries with the same or higher index.
	Entries   []Entry
	Messages  []Message
	Committed []Entry
}

// Ready returns pending work.
func (c *Core) Ready() Ready {
	rd := Ready{Hard: c.hardState(), Snapshot: c.pendingSnap, Messages: c.msgs}
	rd.HardDirty = rd.Hard != c.prevHard
	for i := c.stabled + 1; i <= c.lastIndex(); i++ {
		rd.Entries = append(rd.Entries, c.entry(i))
	}
	for i := max(c.applied, c.snapIdx) + 1; i <= c.commit; i++ {
		rd.Committed = append(rd.Committed, c.entry(i))
	}
	return rd
}

// HasReady reports whether Ready has work.
func (c *Core) HasReady() bool {
	return c.pendingSnap != nil || len(c.msgs) > 0 || c.hardState() != c.prevHard ||
		c.stabled < c.lastIndex() || c.applied < c.commit
}

// Advance acknowledges that rd was handled.
func (c *Core) Advance(rd Ready) {
	c.prevHard = rd.Hard
	if len(rd.Entries) > 0 {
		last := rd.Entries[len(rd.Entries)-1]
		if t, ok := c.termAt(last.Index); ok && t == last.Term && last.Index > c.stabled {
			c.stabled = last.Index
		}
	}
	if rd.Snapshot != nil && rd.Snapshot == c.pendingSnap {
		c.pendingSnap = nil
	}
	if len(rd.Committed) > 0 {
		c.applied = rd.Committed[len(rd.Committed)-1].Index
	}
	c.msgs = c.msgs[len(rd.Messages):]
	// A leader that removed itself from the voters steps down once the
	// change is committed.
	if c.state == Leader && !c.conf.IsVoter(c.id) && c.confIndex <= c.commit {
		c.becomeFollower(c.term, "")
	}
}

// Status describes the node.
type Status struct {
	ID      string `json:"id"`
	State   string `json:"state"`
	Term    uint64 `json:"term"`
	Leader  string `json:"leader"`
	Commit  uint64 `json:"commit"`
	Applied uint64 `json:"applied"`
	Last    uint64 `json:"lastIndex"`
	Config  Config `json:"config"`
}

// Status returns the current status.
func (c *Core) Status() Status {
	return Status{ID: c.id, State: c.state.String(), Term: c.term, Leader: c.lead, Commit: c.commit,
		Applied: c.applied, Last: c.lastIndex(), Config: c.conf.clone()}
}

// Progress returns the match index of every member (leader only).
func (c *Core) Progress() map[string]uint64 {
	out := map[string]uint64{}
	for id, p := range c.prs {
		out[id] = p.match
	}
	return out
}
