// SPDX-License-Identifier: MIT OR Apache-2.0

package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/paps-jp/pinion/internal/clusterdir"
	"github.com/paps-jp/pinion/internal/dlock"
	"github.com/paps-jp/pinion/internal/proto"
	"github.com/paps-jp/pinion/internal/raft"
	"github.com/paps-jp/pinion/internal/rpc"
	"github.com/paps-jp/pinion/internal/storage/drive"
	"github.com/paps-jp/pinion/internal/storage/erasure"
)

// ---------------------------------------------------------------- gate

// Gate is the HTTP handler of the S3 port. Internal RPC calls are served as
// soon as the node starts (other nodes need its drives to agree on the pool
// format); everything else answers 503 until the server is ready.
type Gate struct {
	rpc   atomic.Pointer[http.Handler]
	ready atomic.Pointer[http.Handler]
	join  atomic.Pointer[http.Handler]
	// RequireClientCert rejects internal RPC calls without a verified client
	// certificate (clusters created with `pinion cluster init`).
	RequireClientCert bool
}

// SetJoin installs the handler of `pinion cluster join` requests.
func (g *Gate) SetJoin(h http.Handler) { g.join.Store(&h) }

// NewGate returns a gate that is not ready yet.
func NewGate() *Gate { return &Gate{} }

// SetRPC installs the internal RPC handler.
func (g *Gate) SetRPC(h http.Handler) { g.rpc.Store(&h) }

// Ready installs the S3 handler.
func (g *Gate) Ready(h http.Handler) { g.ready.Store(&h) }

func (g *Gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == clusterdir.JoinPath {
		if h := g.join.Load(); h != nil {
			(*h).ServeHTTP(w, r)
			return
		}
	}
	if rpc.IsRPC(r) {
		if g.RequireClientCert && (r.TLS == nil || len(r.TLS.VerifiedChains) == 0) {
			http.Error(w, "internal RPC requires a cluster node certificate", http.StatusForbidden)
			return
		}
		if h := g.rpc.Load(); h != nil {
			(*h).ServeHTTP(w, r)
			return
		}
		http.Error(w, "this node does not accept internal RPC", http.StatusNotFound)
		return
	}
	if h := g.ready.Load(); h != nil {
		(*h).ServeHTTP(w, r)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/health/live") {
		w.WriteHeader(http.StatusOK)
		return
	}
	w.Header().Set("Retry-After", "1")
	http.Error(w, "Pinion is starting (waiting for the other nodes and drives)", http.StatusServiceUnavailable)
}

// ConfigureHTTP2 enables HTTP/2 (TLS) and cleartext HTTP/2 (h2c, used by the
// internal RPC without TLS) on a server, next to HTTP/1.1.
func ConfigureHTTP2(hs *http.Server) {
	hs.Protocols = new(http.Protocols)
	hs.Protocols.SetHTTP1(true)
	hs.Protocols.SetHTTP2(true)
	hs.Protocols.SetUnencryptedHTTP2(true)
}

// ---------------------------------------------------------------- endpoints

// endpoint is one drive of a distributed pool.
type endpoint struct {
	url  string // as given
	node int    // index into cluster.nodes
	path string // URL path (the drive's name on its node)
	dir  string // local directory (local endpoints only)
}

// IsDistributed reports whether the drive arguments name remote nodes.
func IsDistributed(drives []string) bool {
	for _, d := range drives {
		if strings.HasPrefix(d, "http://") || strings.HasPrefix(d, "https://") {
			return true
		}
	}
	return false
}

func localHost(host string) bool {
	switch strings.ToLower(host) {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	if hn, err := os.Hostname(); err == nil && strings.EqualFold(hn, host) {
		return true
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	ips, _ := net.LookupIP(host)
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		for _, ip := range ips {
			if ipn.IP.Equal(ip) {
				return true
			}
		}
	}
	return false
}

// pathDir converts an endpoint URL path to a local directory.
func pathDir(p string) string {
	if runtime.GOOS == "windows" && len(p) >= 3 && p[0] == '/' && p[2] == ':' {
		return p[1:] // /C:/data -> C:/data
	}
	return p
}

func parseEndpoints(args []string, self string) ([]endpoint, []string, int, error) {
	_, selfPort, err := net.SplitHostPort(self)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("listen address %q: %w", self, err)
	}
	var eps []endpoint
	var nodes []string
	index := map[string]int{}
	selfNode := -1
	for _, a := range args {
		u, err := url.Parse(a)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Path == "" || u.Path == "/" {
			return nil, nil, 0, fmt.Errorf("endpoint %q: use http(s)://host:port/path for every drive", a)
		}
		host, port, err := net.SplitHostPort(u.Host)
		if err != nil {
			host, port = u.Host, "9000"
			if u.Scheme == "https" {
				port = "443"
			}
		}
		base := u.Scheme + "://" + net.JoinHostPort(host, port)
		n, ok := index[base]
		if !ok {
			n = len(nodes)
			index[base] = n
			nodes = append(nodes, base)
			if port == selfPort && localHost(host) {
				if selfNode >= 0 && selfNode != n {
					return nil, nil, 0, fmt.Errorf("endpoints %s and %s both resolve to this node", nodes[selfNode], base)
				}
				selfNode = n
			}
		}
		e := endpoint{url: a, node: n, path: u.Path}
		eps = append(eps, e)
	}
	if selfNode < 0 {
		return nil, nil, 0, fmt.Errorf("none of the endpoints is this node (listening on %s); give this node's own address in the list", self)
	}
	for i := range eps {
		if eps[i].node == selfNode {
			eps[i].dir = pathDir(eps[i].path)
		}
	}
	return eps, nodes, selfNode, nil
}

// ---------------------------------------------------------------- cluster

// cluster is this node's view of a distributed deployment.
type cluster struct {
	nodes   []string
	self    int
	eps     []endpoint
	hash    string // of the endpoint list, must match on every node
	key     []byte
	log     *slog.Logger
	srv     *rpc.Server
	clients []*rpc.Client // nil for self
	svc     *drive.Service
	locks   *dlock.Table
	locker  *dlock.Locker

	// Filled once the instance exists.
	inst atomic.Pointer[Instance]

	mu     sync.Mutex
	online []bool
	extra  map[string]*rpc.Client // members outside the endpoint list

	// Cluster metadata (Raft).
	raft      *raft.Node
	meta      *metaFSM
	transport *raftTransport
}

type change struct {
	set         int
	bucket, key string
}

const (
	mPing    = "/pinion.peer.v1.Peer/Ping"
	mChanged = "/pinion.peer.v1.Peer/Changed"
	mChaos   = "/pinion.peer.v1.Peer/Chaos"
)

func newCluster(cfg Config, gate *Gate) (*cluster, error) {
	eps, nodes, self, err := parseEndpoints(cfg.Drives, cfg.Address)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(strings.Join(cfg.Drives, "\n")))
	c := &cluster{nodes: nodes, self: self, eps: eps, hash: hex.EncodeToString(sum[:8]), log: cfg.Log,
		key: rpc.Key(cfg.RootUser, cfg.RootPassword), locks: dlock.NewTable(), online: make([]bool, len(nodes)),
		extra: map[string]*rpc.Client{}}
	if c.log == nil {
		c.log = slog.New(slog.DiscardHandler)
	}
	c.srv = rpc.NewServer(c.key)
	t := rpc.NewTransport(cfg.RPCTLS)
	locks := []dlock.Node{c.locks}
	for i, n := range nodes {
		if i == self {
			c.clients = append(c.clients, nil)
			c.online[i] = true
			continue
		}
		cl := rpc.NewClient(n, c.key, t)
		c.clients = append(c.clients, cl)
		locks = append(locks, dlock.Remote{C: cl})
	}
	c.locker = &dlock.Locker{Nodes: locks, OnLost: func(res string) {
		c.log.Warn("lost the distributed lock quorum while holding a lock", "resource", res)
	}}
	c.svc = drive.NewService(map[string]drive.Drive{})
	c.svc.Register(c.srv)
	c.locks.Register(c.srv)
	c.registerPeer()
	gate.SetRPC(c.srv)
	return c, nil
}

func (c *cluster) peers(fn func(i int, cl *rpc.Client)) {
	var wg sync.WaitGroup
	for i, cl := range c.clients {
		if cl == nil {
			continue
		}
		wg.Add(1)
		go func(i int, cl *rpc.Client) {
			defer wg.Done()
			fn(i, cl)
		}(i, cl)
	}
	wg.Wait()
}

func (c *cluster) registerPeer() {
	c.srv.Unary(mPing, func(ctx context.Context, _ []byte) ([]byte, error) {
		e := proto.NewEncoder(32)
		e.String(1, c.hash)
		e.Int64(2, int64(c.self))
		return e.Bytes(), nil
	})
	c.srv.Unary(mChanged, func(ctx context.Context, b []byte) ([]byte, error) {
		var ch change
		proto.Decode(b, func(f proto.Field) error {
			switch f.Num {
			case 1:
				ch.set = int(f.Int64())
			case 2:
				ch.bucket = f.String()
			case 3:
				ch.key = f.String()
			}
			return nil
		})
		in := c.inst.Load()
		if in == nil || ch.set < 0 || ch.set >= len(in.sets) {
			return nil, nil
		}
		if ch.key == "" {
			for _, s := range in.sets { // bucket metadata lives on every set
				s.ReloadBucket(ctx, ch.bucket)
			}
		} else {
			in.sets[ch.set].ReloadKey(ctx, ch.bucket, ch.key)
		}
		return nil, nil
	})
	c.srv.Unary(mText, func(ctx context.Context, b []byte) ([]byte, error) {
		in := c.inst.Load()
		if in == nil || in.textDuty == nil {
			return json.Marshal(textReply{Err: "no text search on this node", Kind: "noplugin"})
		}
		return in.textDuty.serve(ctx, b)
	})
	c.srv.Unary(mChaos, func(ctx context.Context, b []byte) ([]byte, error) {
		in := c.inst.Load()
		if in == nil || in.chaosCtl == nil {
			return nil, rpc.Errorf(rpc.PermissionDenied, "fault injection is disabled on node %d", c.self+1)
		}
		var req struct {
			Action, Drive string
			Delay         time.Duration
			Count         int
		}
		if err := json.Unmarshal(b, &req); err != nil {
			return nil, rpc.Errorf(rpc.InvalidArgument, "%v", err)
		}
		res, err := in.chaosCtl.Apply(ctx, req.Action, req.Drive, req.Delay, req.Count)
		if err != nil {
			return nil, rpc.Errorf(rpc.InvalidArgument, "%v", err)
		}
		return json.Marshal(res)
	})
}

// checkPeers pings every peer; it fails when one runs with another
// endpoint list.
func (c *cluster) checkPeers(ctx context.Context) error {
	var mu sync.Mutex
	var bad error
	c.peers(func(i int, cl *rpc.Client) {
		cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		resp, err := cl.Unary(cctx, mPing, nil)
		mu.Lock()
		defer mu.Unlock()
		c.online[i] = err == nil
		if err != nil {
			return
		}
		var hash string
		var node int64
		proto.Decode(resp, func(f proto.Field) error {
			switch f.Num {
			case 1:
				hash = f.String()
			case 2:
				node = f.Int64()
			}
			return nil
		})
		if hash != c.hash || int(node) != i {
			bad = fmt.Errorf("node %s was started with a different endpoint list; give every node the same arguments in the same order", c.nodes[i])
		}
	})
	return bad
}

// drives builds the pool's drives: local directories (registered with the
// drive service) and remote drives.
func (c *cluster) drives(cfg Config) ([]drive.Drive, []string, []*drive.Chaos, error) {
	out := make([]drive.Drive, len(c.eps))
	var roots []string
	var chaos []*drive.Chaos
	for i, e := range c.eps {
		if e.node != c.self {
			out[i] = drive.NewRemote(c.clients[e.node], e.path)
			continue
		}
		l, err := drive.NewLocal(e.dir, cfg.Fsync)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("drive %s: %w", e.url, err)
		}
		var d drive.Drive = l
		if cfg.Chaos {
			ch := drive.NewChaos(l)
			chaos = append(chaos, ch)
			d = ch
		}
		c.svc.Set(e.path, d)
		out[i] = d
		roots = append(roots, l.Root())
	}
	return out, roots, chaos, nil
}

// loadPool waits until the pool format can be read or created. Only the
// first node formats a fresh pool; the others wait for it.
func (c *cluster) loadPool(ctx context.Context, drives []drive.Drive, setSize, parity int) (*erasure.PoolFormat, error) {
	last := time.Time{}
	for {
		if err := c.checkPeers(ctx); err != nil {
			return nil, err
		}
		pf, err := erasure.LoadPoolOptions(ctx, drives, setSize, parity, erasure.PoolOptions{CanFormat: c.self == 0})
		if err == nil {
			return pf, nil
		}
		if !errors.Is(err, erasure.ErrWaitForDrives) {
			return nil, err
		}
		if time.Since(last) > 5*time.Second {
			last = time.Now()
			c.log.Info("waiting for the other nodes", "reason", err.Error())
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// notify tells the other nodes that a bucket or key changed.
func (c *cluster) notify(set int, bucket, key string) {
	e := proto.NewEncoder(len(bucket) + len(key) + 16)
	e.Int64(1, int64(set))
	e.String(2, bucket)
	e.String(3, key)
	msg := e.Bytes()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	c.peers(func(i int, cl *rpc.Client) {
		if _, err := cl.Unary(ctx, mChanged, msg); err != nil {
			c.log.Debug("change notification failed", "node", c.nodes[i], "err", err)
		}
	})
}

// watch pings the peers; when a node comes back after being unreachable,
// this node may have missed change notifications, so it reloads its caches
// (IAM and other cluster metadata catch up through the Raft log).
func (c *cluster) watch(ctx context.Context, in *Instance) {
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		c.mu.Lock()
		before := append([]bool(nil), c.online...)
		c.mu.Unlock()
		_ = c.checkPeers(ctx)
		c.mu.Lock()
		after := append([]bool(nil), c.online...)
		c.mu.Unlock()
		for i := range after {
			if after[i] && !before[i] {
				c.log.Info("node is back online; refreshing caches", "node", c.nodes[i])
				for _, s := range in.sets {
					if err := s.ReloadAll(ctx); err != nil {
						c.log.Warn("cache reload failed", "err", err)
					}
					s.Kick() // heal what was written while the node was away
				}
				break
			}
		}
	}
}

// raftDir is where this node keeps its metadata log: the first local drive.
func (c *cluster) raftDir() string {
	for _, e := range c.eps {
		if e.node == c.self {
			if abs, err := filepath.Abs(e.dir); err == nil {
				return abs
			}
			return e.dir
		}
	}
	return "."
}

// joinHandler serves `pinion cluster join` (CA node only).
func (c *cluster) joinHandler(d clusterdir.Dir) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "use POST", http.StatusMethodNotAllowed)
			return
		}
		var req clusterdir.JoinRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			http.Error(w, "invalid request: "+err.Error(), http.StatusBadRequest)
			return
		}
		resp, err := d.HandleJoin(req)
		if err != nil {
			c.log.Warn("join refused", "node", req.Node, "remote", r.RemoteAddr, "err", err)
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		base, _ := clusterdir.NodeBase(req.Node)
		if err := c.addMember(r.Context(), base); err != nil {
			http.Error(w, "could not add the node to the cluster metadata: "+err.Error(), http.StatusServiceUnavailable)
			return
		}
		c.log.Info("node joined the cluster", "node", base)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})
}

// NodeStatus describes one node.
type NodeStatus struct {
	URL    string `json:"url"`
	Online bool   `json:"online"`
	Self   bool   `json:"self,omitempty"`
	// Role in the metadata Raft group: leader, voter, learner or "".
	Raft string `json:"raft,omitempty"`
}

// Nodes returns the nodes of a distributed pool (nil on a single node).
func (in *Instance) Nodes() []NodeStatus {
	if in.cluster == nil {
		return nil
	}
	return in.cluster.status()
}

func (c *cluster) status() []NodeStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]NodeStatus, len(c.nodes))
	var st raft.Status
	if c.raft != nil {
		st = c.raft.Status()
	}
	for i, n := range c.nodes {
		out[i] = NodeStatus{URL: n, Online: c.online[i], Self: i == c.self}
		switch {
		case st.Leader == n:
			out[i].Raft = "leader"
		case st.Config.IsVoter(n):
			out[i].Raft = "voter"
		case st.Config.IsMember(n):
			out[i].Raft = "learner"
		}
	}
	return out
}

// forwardChaos runs a chaos action on another node.
func (c *cluster) forwardChaos(ctx context.Context, node int, action, spec string, delay time.Duration, count int) (map[string]any, error) {
	raw, _ := json.Marshal(struct {
		Action, Drive string
		Delay         time.Duration
		Count         int
	}{action, spec, delay, count})
	resp, err := c.clients[node].Unary(ctx, mChaos, raw)
	if err != nil {
		var e *rpc.Error
		if errors.As(err, &e) {
			return nil, errors.New(e.Msg)
		}
		return nil, err
	}
	var out map[string]any
	err = json.Unmarshal(resp, &out)
	return out, err
}
