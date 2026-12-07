// SPDX-License-Identifier: MIT OR Apache-2.0

package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"net"
	"net/url"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/discover"
	"github.com/paps-jp/pinion/internal/lifecycle"
	"github.com/paps-jp/pinion/internal/metrics"
	"github.com/paps-jp/pinion/internal/replication"
	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/version"
)

// The topology (GET /topology) is this server's view of itself and of the
// servers it replicates with. It is put together, on every call, from what
// the server already knows: the replication targets with their queues, the
// replication rules of the buckets, and the backup links of both sides
// (backup.go). Nothing is stored and no other server is asked, so what only
// the other server knows (its version, its free space, the settings of its
// buckets) is not in it: info is null for every peer.
//
// In a distributed deployment the queues and the time of the last replica
// are those of the node that answers.

// States of a peer and of a flow.
const (
	stateOK       = "ok"
	stateDegraded = "degraded"
	stateDown     = "down"
	stateUnknown  = "unknown"
)

// States of a check.
const (
	checkOK      = "ok"
	checkWarn    = "warn"
	checkFail    = "fail"
	checkUnknown = "unknown"
)

// Limits of the rules below.
const (
	// lagLimit is the replication lag (the age of the oldest version that
	// waits to be sent) from which a flow is degraded. A flow this server
	// receives is ok while the last replica arrived within it.
	lagLimit = time.Hour
	// downAfter: a flow with versions that fail is down once the oldest
	// version has waited this long. Before that the target may only be
	// restarting, and the flow is degraded.
	downAfter = 10 * time.Minute
	// minRetentionDays is the shortest time old versions should be kept.
	minRetentionDays = 7
	// checkBucketsMax is the most bucket names a check lists.
	checkBucketsMax = 20
)

// sendState derives the state of a flow this server sends from the counters
// of its replication target and the last resync of the source bucket:
//
//	down      versions are set aside after a failure (retrying > 0) and the
//	          oldest version has waited downAfter or longer: the failures go on
//	degraded  versions are set aside after a failure, or the lag is lagLimit
//	          or more, or the resync of the bucket failed
//	ok        none of these
//
// reason says which of them it was.
func sendState(st replication.TargetStatus, resync *replication.ResyncStatus) (state, reason string) {
	lag := time.Duration(st.OldestSeconds * float64(time.Second))
	switch {
	case st.Retrying > 0 && lag >= downAfter:
		return stateDown, "failing"
	case st.Retrying > 0:
		return stateDegraded, "retrying"
	case lag >= lagLimit:
		return stateDegraded, "lag"
	case resync != nil && resync.State == replication.ResyncFailed:
		return stateDegraded, "resync-failed"
	}
	return stateOK, ""
}

// receiveState derives the state of a flow this server receives. All it
// knows is when the link's user last wrote a replica (since the server
// started): the flow is ok while that is less than lagLimit ago, else
// unknown. The sender may simply have nothing new, so there is no down. A
// server that just started has seen nothing yet, which the reason tells
// apart from a sender that went quiet.
func receiveState(stopped string, last, now time.Time) (state, reason string) {
	switch {
	case stopped != "":
		return stateUnknown, "stopped"
	case last.IsZero():
		return stateUnknown, "no-replica-yet"
	case now.Sub(last) < lagLimit:
		return stateOK, ""
	}
	return stateUnknown, "no-recent-replica"
}

// worse returns the more serious of two states (down, degraded, ok, unknown).
func worse(a, b string) string {
	rank := func(s string) int {
		return slices.Index([]string{stateUnknown, stateOK, stateDegraded, stateDown}, s)
	}
	if rank(b) > rank(a) {
		return b
	}
	return a
}

type topologyView struct {
	Generated time.Time   `json:"generated"`
	Self      topoSelf    `json:"self"`
	Peers     []*topoPeer `json:"peers"`
	Checks    []topoCheck `json:"checks"`
}

// topoSelf describes this server.
type topoSelf struct {
	Name     string `json:"name"`
	Hostname string `json:"hostname,omitempty"`
	// Container: the server runs in a container. Its host name is then the
	// id the runtime gave it, unless a name was set, and the listen
	// addresses are those inside the container.
	Container    bool   `json:"container,omitempty"`
	Version      string `json:"version"`
	DeploymentID string `json:"deploymentId"`
	// Nodes is the number of nodes of a distributed deployment.
	Nodes     int           `json:"nodes,omitempty"`
	TLS       bool          `json:"tls"`
	Endpoints topoEndpoints `json:"endpoints"`
	// Capacity is nil when the drives cannot be asked.
	Capacity        *topoCapacity `json:"capacity"`
	ProtectionLevel int           `json:"protectionLevel"`
	Protection      string        `json:"protection"`
	Buckets         []topoBucket  `json:"buckets"`
}

type topoEndpoints struct {
	S3      []string `json:"s3"`
	Console []string `json:"console"`
	// Configured: S3 is the configured endpoint (Config.ServerURL), not the
	// listen addresses.
	Configured bool `json:"configured,omitempty"`
}

// topoCapacity is the sum over the drives that answer (erasure coding's
// parity is not taken off).
type topoCapacity struct {
	TotalBytes    uint64 `json:"totalBytes"`
	FreeBytes     uint64 `json:"freeBytes"`
	Drives        int    `json:"drives"`
	DrivesOffline int    `json:"drivesOffline"`
}

type topoBucket struct {
	Name       string `json:"name"`
	Versioning string `json:"versioning"` // Enabled, Suspended or ""
	// TrashDays is the retention of the trash preset (0: none).
	TrashDays int `json:"trashDays"`
	// NoncurrentDays is the shortest time a lifecycle rule keeps old
	// versions (0: no rule removes them).
	NoncurrentDays int `json:"noncurrentDays"`
	// ObjectLock is nil for a bucket without Object Lock.
	ObjectLock *topoLock `json:"objectLock"`
	Lifecycle  bool      `json:"lifecycle"`
	TextIndex  bool      `json:"textIndex"`
	// Replicated: an enabled rule sends the bucket to a registered target.
	Replicated bool `json:"replicated"`
	// Receiving: the bucket holds replicas of a backup link.
	Receiving bool `json:"receiving"`
}

// topoLock is the default retention of a bucket with Object Lock (Mode ""
// and Days 0: none).
type topoLock struct {
	Mode string `json:"mode"`
	Days int    `json:"days"`
}

// topoPeer is another server: one this server sends replicas to (one entry
// for an endpoint), or one that sends its backups here (one entry for a
// link).
type topoPeer struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Kind is "pinion" for the peer of a backup link, else "s3": a target
	// registered by hand may be any S3 server, a Pinion too.
	Kind  string   `json:"kind"`
	Roles []string `json:"roles"` // replication-target, replication-source
	// Endpoints are the S3 endpoints this server reaches the peer at.
	Endpoints []string `json:"endpoints"`
	// From is the address a sender set its link up from.
	From  string     `json:"from,omitempty"`
	State string     `json:"state"`
	Links []topoLink `json:"links,omitempty"`
	Flows []topoFlow `json:"flows"`
	// LastReceived is when a sender's link last wrote a replica here.
	LastReceived time.Time `json:"lastReceived,omitzero"`
	// Info is what the peer says about itself: nil, no peer is asked yet.
	Info any `json:"info"`
}

// topoLink is a backup link with the peer.
type topoLink struct {
	ID      string    `json:"id"`
	Pinned  bool      `json:"pinned,omitempty"`
	Future  bool      `json:"future,omitempty"`
	Deletes bool      `json:"deletes"`
	Created time.Time `json:"created"`
	// Stopped: "here" or "sender" (the receiving side).
	Stopped   string    `json:"stopped,omitempty"`
	StoppedAt time.Time `json:"stoppedAt,omitzero"`
}

// topoFlow is the replication of one bucket to another.
type topoFlow struct {
	Direction string `json:"direction"` // send, receive
	// SourceBucket is on the sending server ("" for a target no bucket
	// replicates to), TargetBucket on the receiving one.
	SourceBucket string `json:"sourceBucket"`
	TargetBucket string `json:"targetBucket"`
	Target       string `json:"target,omitempty"` // replication target (send)
	Link         string `json:"link,omitempty"`
	// Rule: enabled, disabled or none (send).
	Rule string `json:"rule,omitempty"`
	// Rules is the number of rules that send the source bucket to this
	// target, when there are several: they are shown as one flow.
	Rules int `json:"rules,omitempty"`
	// Deletes: deletions are sent too.
	Deletes bool   `json:"deletes"`
	State   string `json:"state"`
	Reason  string `json:"reason,omitempty"`
	// The counters of the target (send, once the target is registered).
	// Buckets that share a target share them (SharedTarget).
	*flowCounters
	// Pending is why a bucket of a link is not set up yet.
	Pending      string                    `json:"pending,omitempty"`
	Resync       *replication.ResyncStatus `json:"resync,omitempty"`
	SharedTarget bool                      `json:"sharedTarget,omitempty"`
	// LastReceived is that of the link (receive): it is not kept per bucket.
	LastReceived time.Time `json:"lastReceived,omitzero"`
}

type flowCounters struct {
	Queued        int       `json:"queued"`
	Completed     int64     `json:"completed"`
	Failed        int64     `json:"failed"` // failed attempts
	Retrying      int       `json:"retrying"`
	LagSeconds    float64   `json:"lagSeconds"`
	Workers       int       `json:"workers"`
	AvgSendMs     float64   `json:"avgSendMs"`
	LastError     string    `json:"lastError,omitempty"`
	LastErrorTime time.Time `json:"lastErrorTime,omitzero"`
}

// topoCheck is one item of the protection checklist.
type topoCheck struct {
	N     int    `json:"n"`
	ID    string `json:"id"`
	State string `json:"state"` // ok, warn, fail, unknown
	// Reason says what is wrong, or why the check cannot be judged here.
	Reason string `json:"reason,omitempty"`
	// Buckets are the buckets that do not pass (at most checkBucketsMax),
	// Count how many there are.
	Buckets []string `json:"buckets,omitempty"`
	Count   int      `json:"count,omitempty"`
	// Partial: only this server's side was checked.
	Partial          bool    `json:"partial,omitempty"`
	Days             int     `json:"days,omitempty"`
	ThresholdDays    int     `json:"thresholdDays,omitempty"`
	LagSeconds       float64 `json:"lagSeconds,omitempty"`
	ThresholdSeconds float64 `json:"thresholdSeconds,omitempty"`
}

func (c *topoCheck) set(state, reason string, buckets []string) {
	c.State, c.Reason, c.Count = state, reason, len(buckets)
	c.Buckets = buckets[:min(len(buckets), checkBucketsMax)]
}

// topologyAdmin adapts the topology to the admin API.
type topologyAdmin struct{ in *Instance }

func (t topologyAdmin) Topology(ctx context.Context) (any, error) { return t.in.topology(ctx) }

// SetConsoleAddress records the listen address of the web console, which
// the topology reports with the S3 endpoints.
func (in *Instance) SetConsoleAddress(addr string) { in.consoleAddr.Store(&addr) }

// listenURLs returns the URLs a listener at addr is reached at: the address
// itself, or every address of this machine when it listens on all of them.
func listenURLs(scheme, addr string) []string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return []string{}
	}
	one := func(h string) string { return scheme + "://" + net.JoinHostPort(h, port) }
	if ip := net.ParseIP(host); host != "" && (ip == nil || !ip.IsUnspecified()) {
		return []string{one(host)}
	}
	out := []string{}
	for _, a := range discover.Addresses() {
		out = append(out, one(a))
	}
	if len(out) == 0 {
		out = append(out, one("127.0.0.1"))
	}
	return out
}

func (in *Instance) capacity(ctx context.Context) *topoCapacity {
	if in.erasureInfo() == nil {
		total, free, err := metrics.DiskUsage(in.Drive)
		if err != nil {
			return nil
		}
		return &topoCapacity{TotalBytes: total, FreeBytes: free, Drives: 1}
	}
	c := &topoCapacity{}
	for _, ds := range in.DriveStatus(ctx) {
		c.Drives++
		if !ds.Online {
			c.DrivesOffline++
			continue
		}
		c.TotalBytes += ds.Total
		c.FreeBytes += ds.Free
	}
	return c
}

// lockOf reads the Object Lock configuration of a bucket (nil: none).
func lockOf(raw []byte) *topoLock {
	if len(raw) == 0 {
		return nil
	}
	var c struct {
		Enabled string `xml:"ObjectLockEnabled"`
		Rule    *struct {
			DefaultRetention *struct {
				Mode  string `xml:"Mode"`
				Days  int    `xml:"Days"`
				Years int    `xml:"Years"`
			} `xml:"DefaultRetention"`
		} `xml:"Rule"`
	}
	if err := xml.Unmarshal(raw, &c); err != nil || c.Enabled != "Enabled" {
		return nil
	}
	l := &topoLock{}
	if c.Rule != nil && c.Rule.DefaultRetention != nil {
		d := c.Rule.DefaultRetention
		l.Mode, l.Days = d.Mode, d.Days+365*d.Years
	}
	return l
}

// noncurrentDays returns the shortest time an enabled rule keeps old
// versions (0: no rule removes them).
func noncurrentDays(lc *lifecycle.Configuration) int {
	days := 0
	for _, r := range lc.Rules {
		if r.Status != "Enabled" || r.NoncurrentVersionExpiration == nil {
			continue
		}
		if d := r.NoncurrentVersionExpiration.NoncurrentDays; d > 0 && (days == 0 || d < days) {
			days = d
		}
	}
	return days
}

// pendingOf returns why buckets of a link are not sent yet.
func (b *backupService) pendingOf(link string) map[string]string {
	b.pendMu.Lock()
	defer b.pendMu.Unlock()
	out := map[string]string{}
	for k, v := range b.pending {
		if s, ok := strings.CutPrefix(k, link+"/"); ok {
			out[s] = v
		}
	}
	return out
}

func peerID(side, key string) string {
	sum := sha256.Sum256([]byte(side + "\x00" + key))
	return "p-" + hex.EncodeToString(sum[:6])
}

// endpointKey makes the endpoints of one server compare equal.
func endpointKey(endpoint string) string {
	return strings.TrimRight(strings.ToLower(strings.TrimSpace(endpoint)), "/")
}

// endpointHost is the name a target registered by hand is shown with.
func endpointHost(endpoint string) string {
	if u, err := url.Parse(endpoint); err == nil && u.Host != "" {
		return u.Host
	}
	return endpoint
}

// ruleRef is a replication rule of a bucket.
// ruleRef is the rules of a bucket for one target, taken together: enabled
// when one of them is, deletes as the enabled ones say.
type ruleRef struct {
	bucket           string
	enabled, deletes bool
	count            int
}

// addRule adds a rule to the rules of a target. Rules of the same bucket
// are one entry: they send the same versions to the same place.
func addRule(refs []ruleRef, bucket string, enabled, deletes bool) []ruleRef {
	for i := range refs {
		r := &refs[i]
		if r.bucket != bucket {
			continue
		}
		r.count++
		switch {
		case enabled && !r.enabled:
			r.enabled, r.deletes = true, deletes
		case enabled == r.enabled:
			r.deletes = r.deletes || deletes
		}
		return refs
	}
	return append(refs, ruleRef{bucket: bucket, enabled: enabled, deletes: deletes, count: 1})
}

// inContainer tells whether the server runs in a container (Docker, Podman,
// Kubernetes). A variable for tests.
var inContainer = func() bool {
	for _, p := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return os.Getenv("KUBERNETES_SERVICE_HOST") != ""
}

func (in *Instance) topology(ctx context.Context) (*topologyView, error) {
	now := time.Now().UTC()
	bs, err := in.Layer.ListBuckets(ctx)
	if err != nil {
		return nil, err
	}
	var sends []sendLink
	var recvs []receiveLink
	if in.backup != nil {
		if sends, err = in.backup.sendLinks(); err != nil {
			return nil, err
		}
		if recvs, err = in.backup.receiveLinks(); err != nil {
			return nil, err
		}
	}
	receiving := map[string]bool{}
	for _, l := range recvs {
		for _, d := range l.Buckets {
			receiving[d] = true
		}
	}
	status := map[string]replication.TargetStatus{}
	var targets []string
	for _, st := range in.Replication.Status() {
		status[st.ID] = st
		targets = append(targets, st.ID)
	}
	resyncs := map[string]*replication.ResyncStatus{}
	for _, rs := range in.Replication.Resyncs() {
		resyncs[rs.Bucket] = &rs
	}

	// This server and its buckets.
	prot := in.Protection()
	scheme := "http"
	if len(in.cfg.TLSCert) > 0 {
		scheme = "https"
	}
	self := topoSelf{Name: in.name(), Container: inContainer(), Version: version.Version, DeploymentID: in.Layer.Topology().DeploymentID,
		TLS: scheme == "https", Capacity: in.capacity(ctx), ProtectionLevel: prot.Level, Protection: prot.Summary,
		Endpoints: topoEndpoints{S3: listenURLs(scheme, in.cfg.Address), Console: []string{}}, Buckets: []topoBucket{}}
	if h, err := os.Hostname(); err == nil {
		self.Hostname = h
	}
	if c := in.cluster; c != nil {
		self.Nodes = len(c.view().nodes)
		if c.selfURL != "" && !slices.Contains(self.Endpoints.S3, c.selfURL) {
			self.Endpoints.S3 = append([]string{c.selfURL}, self.Endpoints.S3...)
		}
	}
	if in.cfg.ServerURL != "" {
		self.Endpoints.S3, self.Endpoints.Configured = []string{in.cfg.ServerURL}, true
	}
	if a := in.consoleAddr.Load(); a != nil && *a != "" {
		self.Endpoints.Console = listenURLs(scheme, *a)
	}
	rules := map[string][]ruleRef{} // by target
	for _, b := range bs {
		cfg, err := in.Layer.GetBucketConfig(ctx, b.Name)
		if errors.Is(err, storage.ErrBucketNotFound) {
			continue // removed meanwhile
		}
		if err != nil {
			return nil, err
		}
		tb := topoBucket{Name: b.Name, Versioning: cfg.Versioning, ObjectLock: lockOf(cfg.ObjectLock),
			Lifecycle: len(cfg.Lifecycle) > 0, TextIndex: cfg.TextIndex != nil, Receiving: receiving[b.Name]}
		if len(cfg.Lifecycle) > 0 {
			if lc, err := lifecycle.Parse(cfg.Lifecycle); err == nil {
				tb.TrashDays, tb.NoncurrentDays = lc.TrashDays(), noncurrentDays(lc)
			}
		}
		if len(cfg.Replication) > 0 {
			if rc, err := replication.Parse(cfg.Replication, nil); err == nil {
				for _, r := range rc.Rules {
					id, _, _ := replication.ParseARN(r.Destination.Bucket)
					enabled := r.Status == "Enabled"
					rules[id] = addRule(rules[id], b.Name, enabled, r.ReplicatesDeleteMarkers())
					if _, known := status[id]; known && enabled {
						tb.Replicated = true
					}
				}
			}
		}
		self.Buckets = append(self.Buckets, tb)
	}

	// The servers this one sends to: one peer for an endpoint. The backup
	// links come first, so that a peer has the name its link gave it.
	peers := []*topoPeer{}
	byEndpoint := map[string]*topoPeer{}
	target := func(endpoint string) *topoPeer {
		key := endpointKey(endpoint)
		p := byEndpoint[key]
		if p == nil {
			p = &topoPeer{ID: peerID("to", key), Name: endpointHost(endpoint), Kind: "s3", Roles: []string{"replication-target"},
				Endpoints: []string{endpoint}, Flows: []topoFlow{}}
			byEndpoint[key] = p
			peers = append(peers, p)
		}
		return p
	}
	pinion := func(p *topoPeer, name string) {
		if p.Kind != "pinion" && name != "" {
			p.Name = name
		}
		p.Kind = "pinion"
	}
	for _, l := range sends {
		p := target(l.Endpoint)
		pinion(p, l.Peer)
		p.Links = append(p.Links, topoLink{ID: l.ID, Pinned: l.FP != "", Future: l.Future, Deletes: l.Deletes, Created: l.Created})
		// The buckets whose target is not registered yet; the others are
		// listed with their targets below.
		pending := in.backup.pendingOf(l.ID)
		waiting := func(src, dst, id string) {
			f := topoFlow{Direction: "send", SourceBucket: src, TargetBucket: dst, Target: id, Link: l.ID, Rule: "none", Deletes: l.Deletes,
				State: stateUnknown, Reason: "not-registered", Pending: pending[src]}
			if f.Pending != "" {
				f.State, f.Reason = stateDegraded, "pending"
			}
			p.Flows = append(p.Flows, f)
			delete(pending, src)
		}
		for _, src := range slices.Sorted(mapKeys(l.Buckets)) {
			t := l.target(src)
			if _, ok := status[t.ID]; !ok {
				waiting(src, l.Buckets[src], t.ID)
			} else {
				delete(pending, src)
			}
		}
		for _, src := range slices.Sorted(mapKeys(pending)) {
			waiting(src, "", "") // a bucket the receiver has not been asked for yet
		}
	}
	for _, id := range targets {
		st := status[id]
		p := target(st.Endpoint)
		if st.Link != "" {
			pinion(p, st.Peer)
		}
		counters := &flowCounters{Queued: st.Queued, Completed: st.Completed, Failed: st.Failed, Retrying: st.Retrying, LagSeconds: st.OldestSeconds,
			Workers: st.Workers, AvgSendMs: st.AvgSendMs, LastError: st.LastError, LastErrorTime: st.LastErrorTime}
		refs := rules[id]
		enabled := 0
		for _, r := range refs {
			if r.enabled {
				enabled++
			}
		}
		if len(refs) == 0 {
			p.Flows = append(p.Flows, topoFlow{Direction: "send", TargetBucket: st.Bucket, Target: id, Link: st.Link, Rule: "none",
				State: stateUnknown, Reason: "no-rule", flowCounters: counters})
		}
		for _, r := range refs {
			f := topoFlow{Direction: "send", SourceBucket: r.bucket, TargetBucket: st.Bucket, Target: id, Link: st.Link, Rule: "disabled",
				Deletes: r.deletes, State: stateUnknown, Reason: "rule-disabled", flowCounters: counters, Resync: resyncs[r.bucket]}
			if r.count > 1 {
				f.Rules = r.count
			}
			if r.enabled {
				f.Rule, f.SharedTarget = "enabled", enabled > 1
				f.State, f.Reason = sendState(st, f.Resync)
			}
			p.Flows = append(p.Flows, f)
		}
	}

	// The servers that send their backups here: one peer for a link.
	for _, l := range recvs {
		p := &topoPeer{ID: peerID("from", l.ID), Name: l.Source, Kind: "pinion", Roles: []string{"replication-source"}, Endpoints: []string{},
			From: l.From, Flows: []topoFlow{},
			Links: []topoLink{{ID: l.ID, Deletes: l.Deletes, Created: l.Created, Stopped: l.Stopped, StoppedAt: l.StoppedAt}}}
		if t, ok := in.backup.seen.Load(l.AccessKey); ok {
			p.LastReceived = t.(time.Time)
		}
		state, reason := receiveState(l.Stopped, p.LastReceived, now)
		for _, bp := range pairs(l.Buckets) {
			p.Flows = append(p.Flows, topoFlow{Direction: "receive", SourceBucket: bp.Source, TargetBucket: bp.Bucket, Link: l.ID, Deletes: l.Deletes,
				State: state, Reason: reason, LastReceived: p.LastReceived})
		}
		peers = append(peers, p)
	}
	for _, p := range peers {
		p.State = stateUnknown
		for _, f := range p.Flows {
			p.State = worse(p.State, f.State)
		}
		sort.SliceStable(p.Flows, func(i, j int) bool {
			a, b := p.Flows[i], p.Flows[j]
			if a.SourceBucket != b.SourceBucket {
				return a.SourceBucket < b.SourceBucket
			}
			return a.Target < b.Target
		})
	}
	sort.SliceStable(peers, func(i, j int) bool {
		a, b := peers[i], peers[j]
		if a.Roles[0] != b.Roles[0] {
			return a.Roles[0] == "replication-source" // senders first
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.ID < b.ID
	})
	return &topologyView{Generated: now, Self: self, Peers: peers, Checks: topologyChecks(self.Buckets, peers)}, nil
}

// topologyChecks judges the items of the protection checklist that this
// server can judge from what it knows. The others are unknown, with the
// reason: they need an answer of the other server (needs-peer-info), a
// feature that is not there yet (not-available), or a record that is not
// kept (not-recorded).
//
//  1. replica            every bucket of this server has an enabled rule to a
//     registered target, and a target of each is not down
//  2. versions           every bucket has versioning on and no lifecycle rule
//     removes old versions before minRetentionDays (this side only)
//  3. object-lock        unknown: the replica's bucket is on the other server
//  4. source-compromise  unknown: the rights of the target's keys are the
//     other server's
//  5. lag                no flow this server sends is degraded or down
//  6. expected           unknown: expected arrivals are not watched
//  7. config-backup      unknown: when the configuration was last backed up
//     is not recorded
func topologyChecks(buckets []topoBucket, peers []*topoPeer) []topoCheck {
	// The flows that send: per source bucket whether a target takes it, and
	// the worst of them.
	covered, reachable := map[string]bool{}, map[string]bool{}
	sending, lag := 0, 0.0
	worst, why := stateUnknown, ""
	for _, p := range peers {
		for _, f := range p.Flows {
			if f.Direction != "send" || f.Rule != "enabled" || f.flowCounters == nil {
				continue
			}
			sending++
			covered[f.SourceBucket] = true
			if f.State != stateDown {
				reachable[f.SourceBucket] = true
			}
			lag = max(lag, f.LagSeconds)
			if w := worse(worst, f.State); w != worst {
				worst, why = w, f.Reason
			}
		}
	}

	replica := topoCheck{N: 1, ID: "replica"}
	var own, uncovered, unreachable []string
	for _, b := range buckets {
		if b.Receiving {
			continue // a replica itself: it is not sent on
		}
		own = append(own, b.Name)
		switch {
		case !covered[b.Name]:
			uncovered = append(uncovered, b.Name)
		case !reachable[b.Name]:
			unreachable = append(unreachable, b.Name)
		}
	}
	switch {
	case len(own) == 0:
		replica.set(checkUnknown, "no-buckets", nil)
	case len(unreachable) > 0:
		replica.set(checkFail, "target-down", unreachable)
	case len(uncovered) == len(own):
		replica.set(checkFail, "no-replication", uncovered)
	case len(uncovered) > 0:
		replica.set(checkWarn, "some-buckets", uncovered)
	default:
		replica.set(checkOK, "", nil)
	}

	versions := topoCheck{N: 2, ID: "versions", ThresholdDays: minRetentionDays, Partial: sending > 0}
	var off, short []string
	for _, b := range buckets {
		switch d := b.NoncurrentDays; {
		case b.Versioning != storage.VersioningEnabled:
			off = append(off, b.Name)
		case d > 0:
			if versions.Days == 0 || d < versions.Days {
				versions.Days = d
			}
			if d < minRetentionDays {
				short = append(short, b.Name)
			}
		}
	}
	switch {
	case len(buckets) == 0:
		versions.set(checkUnknown, "no-buckets", nil)
	case len(off) > 0:
		versions.set(checkFail, "versioning-off", off)
	case len(short) > 0:
		versions.set(checkWarn, "short-retention", short)
	default:
		versions.set(checkOK, "", nil)
	}

	lagCheck := topoCheck{N: 5, ID: "lag", LagSeconds: lag, ThresholdSeconds: lagLimit.Seconds()}
	switch {
	case sending == 0:
		lagCheck.set(checkUnknown, "no-replication", nil)
	case worst == stateDown:
		lagCheck.set(checkFail, why, nil)
	case worst == stateDegraded:
		lagCheck.set(checkWarn, why, nil)
	default:
		lagCheck.set(checkOK, "", nil)
	}

	return []topoCheck{replica, versions,
		{N: 3, ID: "object-lock", State: checkUnknown, Reason: "needs-peer-info"},
		{N: 4, ID: "source-compromise", State: checkUnknown, Reason: "needs-peer-info"},
		lagCheck,
		{N: 6, ID: "expected", State: checkUnknown, Reason: "not-available"},
		{N: 7, ID: "config-backup", State: checkUnknown, Reason: "not-recorded"}}
}
