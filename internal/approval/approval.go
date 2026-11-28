// SPDX-License-Identifier: MIT OR Apache-2.0

// Package approval keeps the human approvals that gate the write tools of
// AI agents (pinion mcp --allow-write). An agent's tool call only records a
// plan; a person approves it (pinion mcp approve, the console or the admin
// API) and the server then runs it with the agent's own credentials, so the
// agent's IAM policy still applies. Requests expire, are rate limited and
// every step is written to the audit log.
package approval

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// Status of a request.
const (
	Pending  = "pending"
	Approved = "approved" // running
	Rejected = "rejected"
	Expired  = "expired"
	Done     = "done"
	Failed   = "failed"
)

// Request is one planned action awaiting a decision.
type Request struct {
	ID      string          `json:"id"`
	Tool    string          `json:"tool"`
	Args    json.RawMessage `json:"args"`
	Summary string          `json:"summary"`
	// Requester is the access key that asked; RequesterName its user name.
	Requester     string `json:"requester"`
	RequesterName string `json:"requesterName,omitempty"`
	// Session is the X-Pinion-Agent-Session of the agent.
	Session string `json:"session,omitempty"`
	// Token is the requester's session token (temporary credentials); it
	// is stored sealed and never returned by the API.
	Token    string    `json:"token,omitempty"`
	Created  time.Time `json:"created"`
	Expires  time.Time `json:"expires"`
	Status   string    `json:"status"`
	Approver string    `json:"approver,omitempty"`
	Decided  time.Time `json:"decided,omitzero"`
	Result   string    `json:"result,omitempty"`
	Error    string    `json:"error,omitempty"`
}

// Public returns the request without secrets.
func (r Request) Public() Request {
	r.Token = ""
	return r
}

// Backend stores sealed requests by ID (a directory, or the cluster's
// metadata log).
type Backend interface {
	Load() (map[string][]byte, error)
	Put(id string, val []byte) error
	Delete(id string) error
}

// Errors.
var (
	ErrNotFound    = errors.New("no such approval request")
	ErrDecided     = errors.New("the request was already decided")
	ErrExpired     = errors.New("the request expired")
	ErrSelfApprove = errors.New("the requester cannot approve its own request")
	ErrRateLimited = errors.New("too many approval requests")
)

// Manager creates and decides requests.
type Manager struct {
	Backend Backend
	// Seal and Open protect stored requests (they carry session tokens).
	Seal func([]byte) ([]byte, error)
	Open func([]byte) ([]byte, error)
	// Exec runs an approved request with the requester's credentials.
	Exec func(ctx context.Context, r Request) (string, error)
	// Audit is told about every step ("created", "approved", "rejected",
	// "done", "failed").
	Audit func(event string, r Request)
	// TTL is how long a request waits for a decision (default 1 hour).
	TTL time.Duration
	// MaxPending limits the open requests of one requester (default 50) and
	// MaxPerMinute the requests it creates per minute (default 30).
	MaxPending, MaxPerMinute int
	// Keep is how long decided requests stay listed (default 7 days).
	Keep time.Duration
	Now  func() time.Time

	mu     sync.Mutex
	recent map[string][]time.Time
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Manager) ttl() time.Duration {
	if m.TTL > 0 {
		return m.TTL
	}
	return time.Hour
}

func (m *Manager) audit(event string, r Request) {
	if m.Audit != nil {
		m.Audit(event, r.Public())
	}
}

func newID() string {
	var b [10]byte
	_, _ = rand.Read(b[:])
	return "apr-" + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b[:]))
}

func (m *Manager) save(r Request) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if m.Seal != nil {
		if raw, err = m.Seal(raw); err != nil {
			return err
		}
	}
	return m.Backend.Put(r.ID, raw)
}

func (m *Manager) decode(raw []byte) (Request, error) {
	var err error
	if m.Open != nil {
		if raw, err = m.Open(raw); err != nil {
			return Request{}, err
		}
	}
	var r Request
	return r, json.Unmarshal(raw, &r)
}

// effective returns the status at now (pending requests past their expiry
// are expired).
func (m *Manager) effective(r Request) Request {
	if r.Status == Pending && !m.now().Before(r.Expires) {
		r.Status = Expired
	}
	return r
}

// List returns all requests, newest first, and forgets old decided ones.
func (m *Manager) List() ([]Request, error) {
	all, err := m.Backend.Load()
	if err != nil {
		return nil, err
	}
	keep := m.Keep
	if keep <= 0 {
		keep = 7 * 24 * time.Hour
	}
	var out []Request
	for id, raw := range all {
		r, err := m.decode(raw)
		if err != nil {
			continue
		}
		r = m.effective(r)
		end := r.Decided
		if r.Status == Expired {
			end = r.Expires
		}
		if r.Status != Pending && r.Status != Approved && !end.IsZero() && m.now().Sub(end) > keep {
			_ = m.Backend.Delete(id)
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	return out, nil
}

// Get returns one request.
func (m *Manager) Get(id string) (Request, error) {
	all, err := m.Backend.Load()
	if err != nil {
		return Request{}, err
	}
	raw, ok := all[id]
	if !ok {
		return Request{}, ErrNotFound
	}
	r, err := m.decode(raw)
	if err != nil {
		return Request{}, err
	}
	return m.effective(r), nil
}

// Create records a request (Tool, Args, Summary, Requester and optional
// RequesterName, Session, Token are taken from r).
func (m *Manager) Create(r Request) (Request, error) {
	now := m.now()
	maxPer := m.MaxPerMinute
	if maxPer <= 0 {
		maxPer = 30
	}
	m.mu.Lock()
	if m.recent == nil {
		m.recent = map[string][]time.Time{}
	}
	ts := m.recent[r.Requester]
	for len(ts) > 0 && now.Sub(ts[0]) > time.Minute {
		ts = ts[1:]
	}
	if len(ts) >= maxPer {
		m.mu.Unlock()
		return Request{}, fmt.Errorf("%w: at most %d per minute", ErrRateLimited, maxPer)
	}
	m.recent[r.Requester] = append(ts, now)
	m.mu.Unlock()

	maxPending := m.MaxPending
	if maxPending <= 0 {
		maxPending = 50
	}
	all, err := m.List()
	if err != nil {
		return Request{}, err
	}
	n := 0
	for _, o := range all {
		if o.Requester == r.Requester && o.Status == Pending {
			n++
		}
	}
	if n >= maxPending {
		return Request{}, fmt.Errorf("%w: %d requests are already waiting for a decision", ErrRateLimited, n)
	}
	r.ID, r.Created, r.Expires, r.Status = newID(), now.UTC(), now.Add(m.ttl()).UTC(), Pending
	r.Approver, r.Decided, r.Result, r.Error = "", time.Time{}, "", ""
	if err := m.save(r); err != nil {
		return Request{}, err
	}
	m.audit("created", r)
	return r, nil
}

// Decide approves (and runs) or rejects a request. approverKey is the
// access key of the person deciding and approverName their user name.
func (m *Manager) Decide(ctx context.Context, id, approverKey, approverName string, approve bool) (Request, error) {
	r, err := m.Get(id)
	if err != nil {
		return Request{}, err
	}
	switch r.Status {
	case Pending:
	case Expired:
		return r.Public(), ErrExpired
	default:
		return r.Public(), ErrDecided
	}
	if approverKey == r.Requester {
		return r.Public(), ErrSelfApprove
	}
	if approverName == "" {
		approverName = approverKey
	}
	r.Approver, r.Decided = approverName, m.now().UTC()
	if !approve {
		r.Status = Rejected
		if err := m.save(r); err != nil {
			return Request{}, err
		}
		m.audit("rejected", r)
		return r.Public(), nil
	}
	r.Status = Approved
	if err := m.save(r); err != nil {
		return Request{}, err
	}
	m.audit("approved", r)
	res, err := m.Exec(ctx, r)
	if err != nil {
		r.Status, r.Error = Failed, err.Error()
	} else {
		r.Status, r.Result = Done, res
	}
	r.Token = "" // no longer needed
	if serr := m.save(r); serr != nil {
		return Request{}, serr
	}
	m.audit(r.Status, r)
	return r.Public(), nil
}
