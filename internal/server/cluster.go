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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/paps-jp/pinion/internal/clusterdir"
	"github.com/paps-jp/pinion/internal/discover"
	"github.com/paps-jp/pinion/internal/dlock"
	"github.com/paps-jp/pinion/internal/proto"
	"github.com/paps-jp/pinion/internal/raft"
	"github.com/paps-jp/pinion/internal/rpc"
	"github.com/paps-jp/pinion/internal/storage/drive"
	"github.com/paps-jp/pinion/internal/storage/erasure"
	"github.com/paps-jp/pinion/internal/storage/objmeta"
	"github.com/paps-jp/pinion/internal/version"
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

// parseEndpointsOnly parses an endpoint list that does not name this node
// (a node waiting to be added).
func parseEndpointsOnly(args []string) ([]endpoint, []string, error) {
	var eps []endpoint
	var nodes []string
	index := map[string]int{}
	for _, a := range args {
		base, path, err := endpointBase(a)
		if err != nil {
			return nil, nil, err
		}
		n, ok := index[base]
		if !ok {
			n = len(nodes)
			index[base] = n
			nodes = append(nodes, base)
		}
		eps = append(eps, endpoint{url: a, node: n, path: path})
	}
	return eps, nodes, nil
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
	self    int    // index of this node in nodes
	selfURL string // this node's base URL
	key     []byte
	log     *slog.Logger
	srv     *rpc.Server
	rpcT    http.RoundTripper
	svc     *drive.Service
	locks   *dlock.Table
	locker  *lockSwitch
	// pv holds the nodes and drives. Nodes and drives are only appended (a
	// pool added while the deployment runs), so an index read from an older
	// view stays valid.
	pv atomic.Pointer[peerView]
	// rev is the revision of pools.json this node runs with (0: none).
	rev atomic.Int64

	// Filled once the instance exists.
	inst atomic.Pointer[Instance]

	// Change notifications go to noteSets; until the sets are loaded they
	// wait in notes.
	noteMu    sync.Mutex
	noteSets  []*erasure.Set
	notes     []change
	notesLost bool

	mu      sync.Mutex
	online  []bool                 // by node index; grows before the view does
	peerRev []int64                // the pools.json revision each node reported
	builds  []build                // the build each node reported (kept while it is offline)
	extra   map[string]*rpc.Client // members outside the endpoint list
	// olderNodes is set while nodes that answered read fewer formats than
	// this build (logged once).
	olderNodes bool

	// Cluster metadata (Raft).
	raft      *raft.Node
	meta      *metaFSM
	transport *raftTransport
	// static deployments take their members from the endpoint list (not
	// from `pinion cluster join`).
	static bool
	// dir is the cluster directory (`pinion cluster init/join`), nil for a
	// deployment started with its endpoint list.
	dir    *clusterdir.Dir
	sealer rootSealer
	// formErr is why the requested pool was not added yet.
	formErr atomic.Pointer[string]
	// driveOf holds the drive of every endpoint in the view (c.mu).
	driveOf map[string]drive.Drive
	// standby is this node's drives while it waits to be added to the
	// deployment as part of a new pool.
	standby []string
	// stateRoot is the directory of the metadata log in a cluster with a
	// cluster directory (metaDir); the node's own state lives there too.
	stateRoot string
	// found lists the new servers waiting on the network (clusters with a
	// cluster directory).
	found *discover.Listener
	// witness is set on a node that holds no drive: it votes in the
	// metadata group and holds locks, so that two machines keep a majority
	// when one stops.
	witness bool
	// converted is set on the first node of a cluster made from a server
	// that ran alone, until that server's configuration is in the metadata.
	converted atomic.Bool
}

// peerView is the nodes and drives of a deployment at one moment.
type peerView struct {
	nodes   []string
	clients []*rpc.Client // nil for self
	eps     []endpoint
	// list is the endpoint list, which every node must agree on (a node
	// may know more pools than another while one is being added).
	list []string
	// groups are the drive counts of the pools in list.
	groups []int
}

func (c *cluster) view() *peerView { return c.pv.Load() }

type change struct {
	set         int    // the sender's position of the set
	name        string // the set's name (the same on every node)
	bucket, key string
}

const (
	mPing    = "/pinion.peer.v1.Peer/Ping"
	mChanged = "/pinion.peer.v1.Peer/Changed"
	mChaos   = "/pinion.peer.v1.Peer/Chaos"
)

func newCluster(cfg Config, gate *Gate) (*cluster, error) {
	var eps []endpoint
	var nodes []string
	var self int
	var err error
	if len(cfg.Standby) > 0 || cfg.Witness != "" {
		// A node of a new pool, or a witness: it is not in the endpoint
		// list (yet).
		eps, nodes, err = parseEndpointsOnly(cfg.Drives)
		if err != nil {
			return nil, err
		}
		me := cfg.Witness + "/-" // a witness URL has no drive path
		if cfg.Witness == "" {
			me = cfg.Standby[0]
		}
		base, _, err := endpointBase(me)
		if err != nil {
			return nil, err
		}
		self = slices.Index(nodes, base)
		if self >= 0 {
			return nil, fmt.Errorf("%s is already a node of the deployment", base)
		}
		self = len(nodes)
		nodes = append(nodes, base)
	} else if eps, nodes, self, err = parseEndpoints(cfg.Drives, cfg.Address); err != nil {
		return nil, err
	}
	c := &cluster{self: self, selfURL: nodes[self], log: cfg.Log,
		key: rpc.Key(cfg.RootUser, cfg.RootPassword), locks: dlock.NewTable(), online: make([]bool, len(nodes)),
		peerRev: make([]int64, len(nodes)), builds: make([]build, len(nodes)), extra: map[string]*rpc.Client{}, driveOf: map[string]drive.Drive{},
		sealer: rootSealer{secret: cfg.RootPassword, old: cfg.RootPasswordOld}, standby: cfg.Standby, witness: cfg.Witness != ""}
	if cfg.ClusterDir != "" {
		c.dir = &clusterdir.Dir{Path: cfg.ClusterDir}
	}
	if c.log == nil {
		c.log = slog.New(slog.DiscardHandler)
	}
	c.srv = rpc.NewServer(c.key)
	c.rpcT = rpc.NewTransport(cfg.RPCTLS)
	v := &peerView{nodes: nodes, eps: eps, list: append([]string(nil), cfg.Drives...),
		groups: append([]int(nil), groupSizes(cfg, len(cfg.Drives))...)}
	for i, n := range nodes {
		if i == self {
			v.clients = append(v.clients, nil)
			c.online[i] = true
			continue
		}
		v.clients = append(v.clients, rpc.NewClient(n, c.key, c.rpcT))
	}
	c.pv.Store(v)
	// The lock service is the nodes of the first pool on every node, also
	// once pools are added (until pools.json names another group, see
	// locks.go): a lock needs a majority of them.
	c.locker = &lockSwitch{}
	c.setLockGroups([][]string{c.bootNodes(cfg)})
	c.svc = drive.NewService(map[string]drive.Drive{})
	c.svc.Register(c.srv)
	c.locks.Register(c.srv)
	c.registerPeer()
	c.registerPoolOps()
	gate.SetRPC(c.srv)
	return c, nil
}

// addEndpoints adds the drives of a new pool (and the nodes that are new) to
// the view and returns their drives. Local drives are registered with the
// drive service.
func (c *cluster) addEndpoints(urls []string, fsync bool) ([]drive.Drive, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	old := c.view()
	if slices.Contains(old.list, urls[0]) {
		// Known already (an addition that is run again): the same drives.
		var out []drive.Drive
		for _, u := range urls {
			d, ok := c.driveOf[u]
			if !ok {
				return nil, fmt.Errorf("%s is not a drive of this deployment", u)
			}
			out = append(out, d)
		}
		return out, nil
	}
	v := &peerView{nodes: append([]string(nil), old.nodes...), clients: append([]*rpc.Client(nil), old.clients...),
		eps: append([]endpoint(nil), old.eps...), list: append(append([]string(nil), old.list...), urls...),
		groups: append(append([]int(nil), old.groups...), len(urls))}
	index := map[string]int{}
	for i, n := range v.nodes {
		index[n] = i
	}
	var out []drive.Drive
	for _, a := range urls {
		base, path, err := endpointBase(a)
		if err != nil {
			return nil, err
		}
		n, ok := index[base]
		if !ok {
			n = len(v.nodes)
			index[base] = n
			v.nodes = append(v.nodes, base)
			v.clients = append(v.clients, rpc.NewClient(base, c.key, c.rpcT))
			c.online = append(c.online, true) // not "back online" at its first ping (that reloads every cache)
			c.peerRev = append(c.peerRev, 0)
			c.builds = append(c.builds, build{})
		}
		e := endpoint{url: a, node: n, path: path}
		if n == c.self {
			e.dir = pathDir(path)
			l, err := drive.NewLocal(e.dir, fsync)
			if err != nil {
				return nil, fmt.Errorf("drive %s: %w", a, err)
			}
			c.svc.Set(path, l)
			out = append(out, l)
		} else {
			out = append(out, drive.NewRemote(v.clients[n], path))
		}
		c.driveOf[a] = out[len(out)-1]
		v.eps = append(v.eps, e)
	}
	c.pv.Store(v)
	return out, nil
}

// endpointBase splits a drive URL into its node (scheme://host:port) and
// path.
func endpointBase(a string) (base, path string, err error) {
	u, err := url.Parse(a)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Path == "" || u.Path == "/" {
		return "", "", fmt.Errorf("endpoint %q: use http(s)://host:port/path for every drive", a)
	}
	host, port, err := net.SplitHostPort(u.Host)
	if err != nil {
		host, port = u.Host, "9000"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	return u.Scheme + "://" + net.JoinHostPort(host, port), u.Path, nil
}

func (c *cluster) peers(fn func(i int, cl *rpc.Client)) {
	var wg sync.WaitGroup
	for i, cl := range c.view().clients {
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

func listHash(list []string) string {
	sum := sha256.Sum256([]byte(strings.Join(list, "\n")))
	return hex.EncodeToString(sum[:8])
}

func (c *cluster) registerPeer() {
	c.srv.Unary(mPing, func(ctx context.Context, _ []byte) ([]byte, error) {
		v := c.view()
		e := proto.NewEncoder(64)
		e.String(1, listHash(v.list))
		e.Int64(2, int64(c.self))
		e.String(3, c.selfURL)
		e.Int64(4, c.rev.Load())
		e.String(5, strings.Join(v.list, "\n"))
		// The drives of decommissioned pools this node knows of: a node
		// that joins has no pools.json yet to tell them from its own
		// drives.
		var gone []string
		for u := range c.goneEndpoints() {
			gone = append(gone, u)
		}
		slices.Sort(gone)
		e.String(6, strings.Join(gone, "\n"))
		// The build, and the newest formats it reads (see build).
		e.String(7, version.Version)
		e.Int64(8, objmeta.MetaVersion)
		e.Int64(9, erasure.FormatVersion)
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
			case 4:
				ch.name = f.String()
			}
			return nil
		})
		c.noteMu.Lock()
		sets := c.noteSets
		if sets == nil {
			// The sets are still loading: apply the change once they are.
			if len(c.notes) < maxPendingNotes {
				c.notes = append(c.notes, ch)
			} else {
				c.notesLost = true
			}
			c.noteMu.Unlock()
			return nil, nil
		}
		c.noteMu.Unlock()
		applyChange(ctx, sets, ch)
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

// maxPendingNotes bounds the change notifications kept while the sets load
// (beyond it the sets are reloaded from the drives).
const maxPendingNotes = 100000

func applyChange(ctx context.Context, sets []*erasure.Set, ch change) {
	if ch.key == "" {
		for _, s := range sets { // bucket metadata lives on every set
			s.ReloadBucket(ctx, ch.bucket)
		}
		return
	}
	if ch.name != "" {
		// The sender's position of the set may differ from ours (one of
		// us runs without a decommissioned pool): find it by name.
		for _, s := range sets {
			if s.Name() == ch.name {
				s.ReloadKey(ctx, ch.bucket, ch.key)
				return
			}
		}
		return // a set this node does not run
	}
	if ch.set >= 0 && ch.set < len(sets) { // an older build: by position
		sets[ch.set].ReloadKey(ctx, ch.bucket, ch.key)
	}
}

// setName names set s of pool index the same way on every node (Options.Name).
// The sets of pool 0 keep the names they always had.
func setName(pool, s int) string {
	if pool == 0 {
		return fmt.Sprintf("set%d", s)
	}
	return fmt.Sprintf("pool%d.set%d", pool, s)
}

// setSets gives the change notifications the opened sets, and applies the
// ones that arrived while they were loading.
func (c *cluster) setSets(ctx context.Context, sets []*erasure.Set) {
	c.noteMu.Lock()
	first := c.noteSets == nil
	c.noteSets = sets
	notes, lost := c.notes, c.notesLost
	c.notes, c.notesLost = nil, false
	c.noteMu.Unlock()
	if !first {
		return
	}
	for _, ch := range notes {
		applyChange(ctx, sets, ch)
	}
	if lost {
		for _, s := range sets {
			if err := s.ReloadAll(ctx); err != nil {
				c.log.Warn("cache reload failed", "err", err)
			}
		}
	}
}

// checkPeers pings every peer; it fails when one runs with another
// endpoint list. One list may be longer than the other while a pool is
// being added (the new nodes and the nodes that took it in know it).
func (c *cluster) checkPeers(ctx context.Context) error {
	var mu sync.Mutex
	var bad error
	v := c.view()
	c.peers(func(i int, cl *rpc.Client) {
		cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		resp, err := cl.Unary(cctx, mPing, nil)
		var hash, url, list, peerGone string
		var node, rev int64 = -1, 0
		var b build
		if err == nil {
			proto.Decode(resp, func(f proto.Field) error {
				switch f.Num {
				case 1:
					hash = f.String()
				case 2:
					node = f.Int64()
				case 3:
					url = f.String()
				case 4:
					rev = f.Int64()
				case 5:
					list = f.String()
				case 6:
					peerGone = f.String()
				case 7:
					b.version = f.String()
				case 8:
					b.meta = int(f.Int64())
				case 9:
					b.format = int(f.Int64())
				}
				return nil
			})
			b.known = true
		}
		c.mu.Lock()
		c.online[i] = err == nil
		if err == nil {
			c.peerRev[i] = rev
			c.setBuild(i, b)
		}
		c.mu.Unlock()
		if err != nil {
			return
		}
		ok := true
		switch {
		case url != "":
			// Pools decommissioned meanwhile may still be in a running
			// node's list, and are gone from a restarted one's. The peer
			// names the ones it knows: a joining node knows none yet.
			gone := c.goneEndpoints()
			for _, u := range strings.Split(peerGone, "\n") {
				if u != "" {
					gone[u] = true
				}
			}
			ok = url == v.nodes[i] && compatibleLists(withoutEndpoints(v.list, gone), withoutEndpoints(strings.Split(list, "\n"), gone))
		default: // an older build
			ok = hash == listHash(v.list) && int(node) == i
		}
		if !ok {
			mu.Lock()
			bad = fmt.Errorf("node %s was started with a different endpoint list; give every node the same arguments in the same order", v.nodes[i])
			mu.Unlock()
		}
	})
	return bad
}

// compatibleLists reports whether one endpoint list starts with the other.
func compatibleLists(a, b []string) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// peerRevs returns the pools.json revision each online peer reported.
func (c *cluster) peerRevs() map[string]int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	v := c.view()
	out := map[string]int64{}
	for i, n := range v.nodes {
		if i != c.self && i < len(c.online) && c.online[i] {
			out[n] = c.peerRev[i]
		}
	}
	return out
}

// drives builds the pool's drives: local directories (registered with the
// drive service) and remote drives.
func (c *cluster) drives(cfg Config) ([]drive.Drive, []string, []*drive.Chaos, error) {
	out := make([]drive.Drive, len(c.view().eps))
	var roots []string
	var chaos []*drive.Chaos
	for i, e := range c.view().eps {
		if e.node != c.self {
			out[i] = drive.NewRemote(c.view().clients[e.node], e.path)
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
	c.mu.Lock()
	for i, e := range c.view().eps {
		c.driveOf[e.url] = out[i]
	}
	c.mu.Unlock()
	return out, roots, chaos, nil
}

// serveStandby makes the drives of a node waiting to be added reachable for
// the other nodes (the node that adds the pool formats them).
func (c *cluster) serveStandby(fsync bool) ([]string, error) {
	var roots []string
	for _, a := range c.standby {
		_, path, err := endpointBase(a)
		if err != nil {
			return nil, err
		}
		l, err := drive.NewLocal(pathDir(path), fsync)
		if err != nil {
			return nil, fmt.Errorf("drive %s: %w", a, err)
		}
		c.svc.Set(path, l)
		roots = append(roots, l.Root())
	}
	return roots, nil
}

// localRoots returns the directories of this node's drives in the view.
func (c *cluster) localRoots() []string {
	var out []string
	for _, e := range c.view().eps {
		if e.node == c.self {
			if abs, err := filepath.Abs(e.dir); err == nil {
				out = append(out, abs)
			} else {
				out = append(out, e.dir)
			}
		}
	}
	return out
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
func (c *cluster) notify(set int, name, bucket, key string) {
	e := proto.NewEncoder(len(bucket) + len(key) + len(name) + 24)
	e.Int64(1, int64(set))
	e.String(2, bucket)
	e.String(3, key)
	e.String(4, name)
	msg := e.Bytes()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	c.peers(func(i int, cl *rpc.Client) {
		if _, err := cl.Unary(ctx, mChanged, msg); err != nil {
			c.log.Debug("change notification failed", "node", c.view().nodes[i], "err", err)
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
		newer := slices.ContainsFunc(c.peerRev, func(r int64) bool { return r > c.rev.Load() })
		c.mu.Unlock()
		if newer {
			c.reloadPools(in) // a pool was added and the announcement missed
		}
		nodes := c.view().nodes
		for i := range after {
			// A node added meanwhile (the list grew) is new, not back.
			if i < len(before) && i < len(nodes) && after[i] && !before[i] {
				c.log.Info("node is back online; refreshing caches", "node", nodes[i])
				for _, s := range in.setList() {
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

// metaDir is where this node keeps its metadata log. In a cluster with a
// cluster directory it is recorded there on the first start, so that it
// stays when the node's pools change (a decommissioned first pool, a
// re-layout); otherwise it is the first local drive.
func (c *cluster) metaDir() string {
	if c.dir == nil {
		return c.raftDir()
	}
	if cfg, err := c.dir.Load(); err == nil && cfg.MetaDir != "" {
		c.stateRoot = cfg.MetaDir
		return cfg.MetaDir
	}
	d := c.raftDir()
	if err := c.dir.SetMetaDir(d); err != nil {
		c.log.Warn("cannot record the metadata log directory in the cluster directory", "err", err)
	}
	if d != "." {
		c.stateRoot = d
	}
	return d
}

// raftDir is the default place of the metadata log: the first local drive.
func (c *cluster) raftDir() string {
	if c.witness && c.dir != nil {
		return c.dir.Path // a witness has no drive
	}
	if r := c.localRoots(); len(r) > 0 {
		return r[0]
	}
	if len(c.standby) > 0 {
		if _, path, err := endpointBase(c.standby[0]); err == nil {
			if abs, err := filepath.Abs(pathDir(path)); err == nil {
				return abs
			}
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
		if req.Request != "" {
			c.handlePoolJoin(w, r, req) // a node of a new pool (`pinion join`)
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
	// Version the node runs (as last reported; empty for builds that do
	// not report it or a node not heard from).
	Version string `json:"version,omitempty"`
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
	out := make([]NodeStatus, len(c.view().nodes))
	var st raft.Status
	if c.raft != nil {
		st = c.raft.Status()
	}
	for i, n := range c.view().nodes {
		out[i] = NodeStatus{URL: n, Online: c.online[i], Self: i == c.self, Version: c.nodeVersion(i)}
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
	resp, err := c.view().clients[node].Unary(ctx, mChaos, raw)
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
