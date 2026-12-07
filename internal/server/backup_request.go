// SPDX-License-Identifier: MIT OR Apache-2.0

package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/admin"
	"github.com/paps-jp/pinion/internal/pairing"
	"github.com/paps-jp/pinion/internal/version"
)

// Backups set up from the Topology map: the sending server asks the
// receiving one (a request), both show the same six-digit number, and an
// administrator of the receiving server approves it. Then the sender's
// hello and accept go on as with a receiving code, sealed with the keys the
// two agreed on (internal/pairing, request.go).

// Limits of the requests a server keeps waiting.
const (
	maxRequests      = 8
	declinedCooldown = time.Minute
)

// incomingRequest is a server that asked to send its backups here.
type incomingRequest struct {
	ID         string    `json:"id"`
	KeyID      string    `json:"keyId"`
	Secret     string    `json:"secret"` // the agreed keys (pairing.Keys.Export)
	Number     string    `json:"number"`
	Name       string    `json:"name"`
	Version    string    `json:"version,omitempty"`
	Deployment string    `json:"deployment,omitempty"`
	From       string    `json:"from"`
	Created    time.Time `json:"created"`
	Expires    time.Time `json:"expires"`
	// Approved is set once an administrator approved; the request is
	// removed when the link exists or it is declined.
	Approved bool `json:"approved,omitempty"`
}

// requestState keeps what is not stored with the requests.
type requestState struct {
	mu sync.Mutex
	// declined holds when a request from an address was last declined.
	declined map[string]time.Time
	// nonces seen per request key (a nonce is accepted once).
	nonces map[string]map[string]bool
	// out holds the requests this server made, by ID.
	out map[string]*outgoingRequest
}

func (b *backupService) incoming() ([]incomingRequest, error) {
	var rs []incomingRequest
	err := b.reqs.load(&rs)
	return rs, err
}

// liveRequests drops the expired requests.
func liveRequests(rs []incomingRequest, now time.Time) []incomingRequest {
	return slices.DeleteFunc(rs, func(r incomingRequest) bool { return !now.Before(r.Expires) })
}

func newRequestID() string { return newLinkID()[:12] }

// openRequest takes a request to send backups here (not signed).
func (b *backupService) openRequest(ctx context.Context, start pairing.RequestStart, from string) (pairing.RequestReply, error) {
	name := strings.TrimSpace(start.Name)
	if name == "" || len(name) > 63 || len(start.Version) > 64 || len(start.Deployment) > 64 {
		return pairing.RequestReply{}, backupErr(http.StatusBadRequest, "BadInput", "malformed request")
	}
	now := time.Now().UTC()
	b.rs.mu.Lock()
	if t, ok := b.rs.declined[from]; ok && now.Sub(t) < declinedCooldown {
		b.rs.mu.Unlock()
		return pairing.RequestReply{}, backupErr(http.StatusTooManyRequests, pairing.CodeDeclined,
			"a request from this address was declined a moment ago: try again in a minute")
	}
	b.rs.mu.Unlock()
	priv, err := pairing.NewKey()
	if err != nil {
		return pairing.RequestReply{}, err
	}
	pub := pairing.PubOf(priv)
	k, number, err := pairing.Agree(priv, start.Pub, start.Pub, pub, b.fp)
	if err != nil {
		return pairing.RequestReply{}, backupErr(http.StatusBadRequest, "BadInput", "%v", err)
	}
	b.reqMu.Lock()
	defer b.reqMu.Unlock()
	rs, err := b.incoming()
	if err != nil {
		return pairing.RequestReply{}, err
	}
	rs = liveRequests(rs, now)
	if slices.ContainsFunc(rs, func(r incomingRequest) bool { return r.From == from && !r.Approved }) {
		return pairing.RequestReply{}, backupErr(http.StatusTooManyRequests, "Busy",
			"a request from this address is waiting already: cancel it first")
	}
	if len(rs) >= maxRequests {
		return pairing.RequestReply{}, backupErr(http.StatusTooManyRequests, "Busy",
			"this server has too many requests waiting: try again later")
	}
	r := incomingRequest{ID: newRequestID(), KeyID: k.ID, Secret: k.Export(), Number: number, Name: name,
		Version: start.Version, Deployment: start.Deployment, From: from, Created: now, Expires: now.Add(pairing.RequestTTL)}
	if err := b.reqs.save(ctx, append(rs, r)); err != nil {
		return pairing.RequestReply{}, err
	}
	b.log().Info("a server asks to send its backups here; approve it in the Console (Topology)", "from", name, "address", from, "number", number)
	return pairing.RequestReply{Req: r.ID, Pub: pub, Name: b.in.name(), Version: version.Version,
		Deployment: b.deployment(), FP: b.fp}, nil
}

func (b *backupService) deployment() string { return b.in.Layer.Topology().DeploymentID }

// requestOf finds the request whose keys sealed an envelope.
func (b *backupService) requestOf(keyID string) (incomingRequest, bool) {
	rs, err := b.incoming()
	if err != nil {
		return incomingRequest{}, false
	}
	for _, r := range liveRequests(rs, time.Now()) {
		if r.KeyID == keyID {
			return r, true
		}
	}
	return incomingRequest{}, false
}

// seenNonce records a nonce of a request's keys; false if it was seen.
func (b *backupService) seenNonce(keyID, nonce string) bool {
	b.rs.mu.Lock()
	defer b.rs.mu.Unlock()
	m := b.rs.nonces[keyID]
	if m == nil {
		m = map[string]bool{}
		b.rs.nonces[keyID] = m
	}
	if nonce == "" || m[nonce] {
		return false
	}
	m[nonce] = true
	return true
}

// servePairingRequest serves a hello or accept sealed with the keys of a
// request. handled is false when the envelope is not one of a request.
func (b *backupService) servePairingRequest(w http.ResponseWriter, r *http.Request, env pairing.Envelope, fail func(int, string, error), ok func(any)) (handled bool) {
	req, found := b.requestOf(env.ID)
	if !found {
		return false
	}
	if !req.Approved {
		fail(http.StatusConflict, pairing.CodePending, errors.New("waiting for an administrator of "+b.in.name()+" to approve the request"))
		return true
	}
	k, err := pairing.KeysOf(req.KeyID, req.Secret)
	if err != nil {
		fail(http.StatusInternalServerError, "", err)
		return true
	}
	if r.URL.Path == pairing.PathHello {
		hr, err := pairing.OpenHelloWith(k, env)
		if err != nil || !b.seenNonce(k.ID, hr.Nonce) {
			fail(http.StatusForbidden, "", pairing.ErrBadCode)
			return true
		}
		out, err := pairing.SealHelloReply(k, hr, pairing.HelloReply{Name: b.in.name(), Version: version.Version, FP: b.fp, Deployment: b.deployment()})
		if err != nil {
			fail(http.StatusInternalServerError, "", err)
			return true
		}
		ok(out)
		return true
	}
	ar, err := pairing.OpenAcceptWith(k, env)
	if err != nil || !b.seenNonce(k.ID, ar.Nonce) {
		fail(http.StatusForbidden, "", pairing.ErrBadCode)
		return true
	}
	from, _, _ := net.SplitHostPort(r.RemoteAddr)
	rep, err := b.accept(r.Context(), k, ar, from, func() error {
		if cur, found := b.requestOf(k.ID); !found || !cur.Approved {
			return pairing.ErrNoCode
		}
		return nil
	}, func() { b.dropRequest(context.WithoutCancel(r.Context()), req.ID) })
	if err != nil {
		b.log().Warn("could not set up receiving backups", "from", ar.Source, "err", err)
		fail(http.StatusBadRequest, "", err)
		return true
	}
	out, err := pairing.SealAcceptReply(k, ar, rep)
	if err != nil {
		fail(http.StatusInternalServerError, "", err)
		return true
	}
	ok(out)
	return true
}

func (b *backupService) dropRequest(ctx context.Context, id string) {
	b.reqMu.Lock()
	defer b.reqMu.Unlock()
	rs, err := b.incoming()
	if err != nil {
		return
	}
	n := len(rs)
	rs = slices.DeleteFunc(liveRequests(rs, time.Now()), func(r incomingRequest) bool { return r.ID == id })
	if len(rs) != n {
		_ = b.reqs.save(ctx, rs)
	}
}

// requestView is a request as the Console shows it.
type requestView struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Version    string    `json:"version,omitempty"`
	Deployment string    `json:"deployment,omitempty"`
	From       string    `json:"from"`
	Number     string    `json:"number"`
	Created    time.Time `json:"created"`
	Expires    time.Time `json:"expires"`
	Approved   bool      `json:"approved"`
}

// Incoming lists the requests to send backups here.
func (b *backupService) Incoming(context.Context) (any, error) {
	rs, err := b.incoming()
	if err != nil {
		return nil, err
	}
	out := []requestView{}
	for _, r := range liveRequests(rs, time.Now()) {
		out = append(out, requestView{ID: r.ID, Name: r.Name, Version: r.Version, Deployment: r.Deployment, From: r.From,
			Number: r.Number, Created: r.Created, Expires: r.Expires, Approved: r.Approved})
	}
	return map[string]any{"requests": out}, nil
}

// WaitingRequests counts the requests no administrator answered yet (the
// Console's badge).
func (b *backupService) WaitingRequests() int {
	rs, err := b.incoming()
	if err != nil {
		return 0
	}
	n := 0
	for _, r := range liveRequests(rs, time.Now()) {
		if !r.Approved {
			n++
		}
	}
	return n
}

// Answer approves or declines a request.
func (b *backupService) Answer(ctx context.Context, id string, approve bool) error {
	b.reqMu.Lock()
	defer b.reqMu.Unlock()
	rs, err := b.incoming()
	if err != nil {
		return err
	}
	rs = liveRequests(rs, time.Now())
	i := slices.IndexFunc(rs, func(r incomingRequest) bool { return r.ID == id })
	if i < 0 {
		return backupErr(http.StatusNotFound, "NotFound", "the request is gone: it was answered, or it expired")
	}
	if approve {
		rs[i].Approved = true
		b.log().Info("a request to send backups here was approved", "from", rs[i].Name, "address", rs[i].From)
	} else {
		b.rs.mu.Lock()
		b.rs.declined[rs[i].From] = time.Now()
		b.rs.mu.Unlock()
		b.log().Info("a request to send backups here was declined", "from", rs[i].Name, "address", rs[i].From)
		rs = slices.Delete(rs, i, i+1)
	}
	return b.reqs.save(ctx, rs)
}

// ---------------------------------------------------------------- sending side

// outgoingRequest is a request this server made; it waits for approval and
// then sets the link up on its own, so the Console may close.
type outgoingRequest struct {
	ID         string    `json:"id"`
	Peer       string    `json:"peer"`
	URL        string    `json:"url"`
	Deployment string    `json:"deployment,omitempty"`
	Number     string    `json:"number"`
	Buckets    []string  `json:"buckets"`
	Future     bool      `json:"future"`
	Deletes    bool      `json:"deletes"`
	Created    time.Time `json:"created"`
	Expires    time.Time `json:"expires"`
	// State: waiting, linking, done, declined, expired, failed or canceled.
	State     string `json:"state"`
	LastError string `json:"lastError,omitempty"`
	Link      string `json:"link,omitempty"`
	cancel    context.CancelFunc
}

// pollEvery is how often a waiting request asks the receiver.
var pollEvery = 2 * time.Second

// Request asks the server at in.Address to receive backups of in.Buckets.
func (b *backupService) Request(ctx context.Context, in admin.BackupRequest) (any, error) {
	if strings.TrimSpace(in.Address) == "" {
		return nil, backupErr(http.StatusBadRequest, "BadInput", "enter the address of the server to send backups to")
	}
	local, err := b.checkLocal(ctx, in.Buckets)
	if err != nil {
		return nil, err
	}
	p, err := pairing.Request(ctx, in.Address, pairing.RequestStart{Name: b.in.name(), Version: version.Version, Deployment: b.deployment()})
	if err != nil {
		var re *pairing.RemoteError
		if errors.As(err, &re) && re.Status == http.StatusTooManyRequests {
			return nil, backupErr(http.StatusConflict, "Busy", "%s", re.Message)
		}
		if errors.As(err, &re) && re.Status == http.StatusNotFound {
			return nil, backupErr(http.StatusBadGateway, "Refused", "%s is not a Pinion that takes backup requests (an older version?)", in.Address)
		}
		return nil, peerError(err)
	}
	if p.Deployment != "" && p.Deployment == b.deployment() {
		return nil, backupErr(http.StatusBadRequest, "BadInput", "that is this server")
	}
	wctx, cancel := context.WithTimeout(b.base(), pairing.RequestTTL)
	now := time.Now().UTC()
	o := &outgoingRequest{ID: newRequestID(), Peer: p.Peer.Hello.Name, URL: p.Peer.URL, Deployment: p.Deployment, Number: p.Number,
		Buckets: in.Buckets, Future: in.Future, Deletes: in.Deletes, Created: now, Expires: now.Add(pairing.RequestTTL),
		State: "waiting", cancel: cancel}
	b.rs.mu.Lock()
	for id, old := range b.rs.out { // keep the list short
		if old.State != "waiting" && old.State != "linking" && time.Since(old.Created) > time.Hour {
			delete(b.rs.out, id)
		}
	}
	b.rs.out[o.ID] = o
	view := *o
	b.rs.mu.Unlock()
	go b.await(wctx, o, p, local)
	return view, nil
}

// checkLocal checks the buckets to send exist here; it returns the buckets
// that can be sent.
func (b *backupService) checkLocal(ctx context.Context, buckets []string) ([]string, error) {
	if err := checkBuckets(buckets); err != nil {
		return nil, backupErr(http.StatusBadRequest, "BadInput", "%v", err)
	}
	local, err := b.localBuckets(ctx)
	if err != nil {
		return nil, err
	}
	for _, bk := range buckets {
		if !slices.Contains(local, bk) {
			return nil, backupErr(http.StatusBadRequest, "BadInput", "there is no bucket %s to send here", bk)
		}
	}
	return local, nil
}

func (b *backupService) setOut(o *outgoingRequest, f func(*outgoingRequest)) {
	b.rs.mu.Lock()
	f(o)
	b.rs.mu.Unlock()
}

// await asks the receiver until the request is approved, then sets the
// link up.
func (b *backupService) await(ctx context.Context, o *outgoingRequest, p pairing.Pending, local []string) {
	defer o.cancel()
	t := time.NewTicker(pollEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			b.setOut(o, func(o *outgoingRequest) {
				if o.State == "waiting" {
					o.State = "expired"
				}
			})
			return
		case <-t.C:
		}
		peer, err := pairing.Hello(ctx, p.Peer.URL, p.Keys)
		var re *pairing.RemoteError
		switch {
		case err == nil:
		case errors.As(err, &re) && re.Code == pairing.CodePending:
			continue
		case errors.As(err, &re) && re.Status == http.StatusForbidden:
			// Declined, or expired there: the keys no longer open.
			b.setOut(o, func(o *outgoingRequest) { o.State = "declined" })
			return
		case errors.Is(err, pairing.ErrCertificate):
			b.setOut(o, func(o *outgoingRequest) { o.State, o.LastError = "failed", err.Error() })
			return
		default:
			if ctx.Err() != nil {
				continue // ends above
			}
			b.setOut(o, func(o *outgoingRequest) { o.LastError = err.Error() })
			continue
		}
		b.setOut(o, func(o *outgoingRequest) { o.State, o.LastError = "linking", "" })
		lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		l, err := b.finishLink(lctx, peer, p.Keys, o.Buckets, o.Future, o.Deletes, local)
		cancel()
		if err != nil {
			b.log().Warn("an approved backup request could not be set up", "to", o.Peer, "err", err)
			b.setOut(o, func(o *outgoingRequest) { o.State, o.LastError = "failed", err.Error() })
			return
		}
		b.setOut(o, func(o *outgoingRequest) { o.State, o.Link = "done", l.ID })
		return
	}
}

// Requests lists the requests this server made.
func (b *backupService) Requests(context.Context) (any, error) {
	b.rs.mu.Lock()
	out := []outgoingRequest{}
	for _, o := range b.rs.out {
		out = append(out, *o)
	}
	b.rs.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	return map[string]any{"requests": out}, nil
}

// CancelRequest stops waiting for a request (the receiver's request then
// expires).
func (b *backupService) CancelRequest(_ context.Context, id string) error {
	b.rs.mu.Lock()
	defer b.rs.mu.Unlock()
	o, ok := b.rs.out[id]
	if !ok {
		return backupErr(http.StatusNotFound, "NotFound", "no request %s", id)
	}
	if o.State == "waiting" {
		o.State = "canceled"
		o.cancel()
	}
	return nil
}

// ---------------------------------------------------------------- the network

// here is what this server answers when asked who is on the network.
func (b *backupService) here() *pairing.Here {
	h := &pairing.Here{Name: b.in.name(), Version: version.Version, Deployment: b.deployment(), Requests: true,
		URL: b.scheme() + "://" + answerHost(b.in.cfg.Address)}
	if b.in.cfg.ServerURL != "" {
		h.URL = b.in.cfg.ServerURL
	}
	if c := b.in.cluster; c != nil {
		h.Nodes = len(c.view().nodes)
	}
	if a := b.in.consoleAddr.Load(); a != nil && *a != "" {
		h.Console = b.scheme() + "://" + answerHost(*a)
	}
	return h
}

// answerHost is a listen address as this server states it on the network:
// a specific address as it is, else 0.0.0.0 with the port (the asker puts
// the address the answer came from in its place).
func answerHost(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "0.0.0.0"
	}
	return net.JoinHostPort(host, port)
}

// nearbyServer is a server found on the network.
type nearbyServer struct {
	pairing.Here
	// Linked: this server sends backups there; Receiving: it sends here.
	Linked    bool `json:"linked"`
	Receiving bool `json:"receiving"`
}

// scanWait is how long Nearby listens for answers.
var scanWait = 1500 * time.Millisecond

// Nearby lists the Pinion servers on this network (this one left out), one
// per deployment.
func (b *backupService) Nearby(ctx context.Context) (any, error) {
	out := []nearbyServer{}
	enabled := b.pairPort >= 0 && !b.in.cfg.NoLANDiscovery
	if enabled {
		mine := b.deployment()
		seen := map[string]int{}
		for _, h := range pairing.Scan(ctx, scanWait, b.scanAlso...) {
			if h.Deployment != "" && h.Deployment == mine {
				continue
			}
			key := h.Deployment
			if key == "" {
				key = h.URL
			}
			if i, ok := seen[key]; ok {
				if h.URL < out[i].URL { // the same server whichever node answers first
					out[i].Here = h
				}
				continue
			}
			seen[key] = len(out)
			out = append(out, nearbyServer{Here: h})
		}
	}
	links, _ := b.sendLinks()
	recv, _ := b.receiveLinks()
	for i := range out {
		h := out[i]
		host := hostOf(h.URL)
		for _, l := range links {
			if (l.Deployment != "" && l.Deployment == h.Deployment) || hostOf(l.Endpoint) == host {
				out[i].Linked = true
			}
		}
		for _, l := range recv {
			if l.Stopped == "" && ((l.Deployment != "" && l.Deployment == h.Deployment) || l.From == strings.Split(host, ":")[0]) {
				out[i].Receiving = true
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return map[string]any{"servers": out, "enabled": enabled}, nil
}

func hostOf(u string) string {
	_, rest, ok := strings.Cut(u, "://")
	if !ok {
		rest = u
	}
	rest, _, _ = strings.Cut(rest, "/")
	return strings.ToLower(rest)
}

// decodeLimited reads a small JSON body.
func decodeLimited(body io.Reader, limit int64, v any) error {
	return json.NewDecoder(io.LimitReader(body, limit)).Decode(v)
}
