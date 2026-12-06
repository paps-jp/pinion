// SPDX-License-Identifier: MIT OR Apache-2.0

package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/admin"
	"github.com/paps-jp/pinion/internal/clusterdir"
	"github.com/paps-jp/pinion/internal/rpc"
	"github.com/paps-jp/pinion/internal/storage/drive"
	"github.com/paps-jp/pinion/internal/storage/erasure"
)

// New nodes join a deployment created with `pinion cluster init` as a new
// pool in three steps:
//
//  1. An administrator asks for N nodes (pinion cluster add, the Console):
//     the request, with a join secret, is replicated in the cluster
//     metadata, and the token names every node.
//  2. On each new machine `pinion join TOKEN` asks any node to join: that
//     node checks the secret, signs the new node's certificate with the
//     cluster CA (also in the metadata) and records the node and its
//     drives. The new node then runs and waits.
//  3. Once N nodes joined, the metadata leader adds their drives as a pool
//     (Instance.AddPool) and removes the request.

const (
	metaPoolRequest = "poolreq"
	metaPoolJoined  = "poolreq-joined/"
	metaClusterCA   = "cluster/ca"
)

// poolRequest is a request for the nodes of a new pool.
type poolRequest struct {
	ID         string    `json:"id"`
	Nodes      int       `json:"nodes"`
	Drives     []string  `json:"drives"` // drive paths, the same on each node
	SecretHash string    `json:"secretHash"`
	Token      string    `json:"token"`
	Created    time.Time `json:"created"`
	By         string    `json:"by,omitempty"`
	// Witness: the request is for a witness (a machine with no drive).
	Witness bool `json:"witness,omitempty"`
}

// joinedNode is a node of the requested pool that joined.
type joinedNode struct {
	Request string    `json:"request"`
	Node    string    `json:"node"`
	Drives  []string  `json:"drives"` // endpoints
	At      time.Time `json:"at"`
}

type clusterCA struct {
	Cert string `json:"cert"`
	Key  string `json:"key"`
}

// publishCA puts the CA of a deployment created with `pinion cluster init`
// in the metadata, so that any node can sign the certificates of new
// nodes. The node that ran `cluster init` does it.
func (c *cluster) publishCA(ctx context.Context) {
	if c.dir == nil {
		return
	}
	certPEM, keyPEM, err := c.dir.CAFiles()
	if err != nil {
		return // not the node that holds the CA key
	}
	raw, _ := json.Marshal(clusterCA{Cert: string(certPEM), Key: string(keyPEM)})
	sealed, err := c.sealer.seal(raw)
	if err != nil {
		return
	}
	for {
		if _, ok := c.meta.get(metaClusterCA); ok {
			return
		}
		if err := c.setMeta(ctx, metaClusterCA, sealed); err == nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

// ca returns the cluster CA (certificate and key, PEM).
func (c *cluster) ca() (certPEM, keyPEM []byte, err error) {
	if c.dir != nil {
		if certPEM, keyPEM, err = c.dir.CAFiles(); err == nil {
			return certPEM, keyPEM, nil
		}
	}
	sealed, ok := c.meta.get(metaClusterCA)
	if !ok {
		return nil, nil, errors.New("the cluster CA is not in the cluster metadata yet (start the node that ran `pinion cluster init` once)")
	}
	raw, _, err := c.sealer.open(sealed)
	if err != nil {
		return nil, nil, err
	}
	var ca clusterCA
	if err := json.Unmarshal(raw, &ca); err != nil {
		return nil, nil, err
	}
	return []byte(ca.Cert), []byte(ca.Key), nil
}

// poolRequest returns the open pool request.
func (c *cluster) poolRequest() (*poolRequest, bool) {
	sealed, ok := c.meta.get(metaPoolRequest)
	if !ok {
		return nil, false
	}
	raw, _, err := c.sealer.open(sealed)
	if err != nil {
		return nil, false
	}
	var pr poolRequest
	if json.Unmarshal(raw, &pr) != nil {
		return nil, false
	}
	return &pr, true
}

// joinedNodes returns the nodes that joined request id, in join order.
func (c *cluster) joinedNodes(id string) []joinedNode {
	var out []joinedNode
	for _, v := range c.meta.prefix(metaPoolJoined) {
		var j joinedNode
		if json.Unmarshal(v, &j) == nil && j.Request == id {
			out = append(out, j)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.Before(out[j].At)
		}
		return out[i].Node < out[j].Node
	})
	return out
}

// waitingNodes returns the nodes that joined the open pool request and
// wait until their pool is added. They stay learners of the metadata group
// until then (promote): such a node runs none of the leader's work while it
// waits, adding the pool among it, so as the leader it would wait forever.
func (c *cluster) waitingNodes() map[string]bool {
	pr, ok := c.poolRequest()
	if !ok || pr.Witness {
		return nil
	}
	nodes := c.view().nodes
	out := map[string]bool{}
	for _, j := range c.joinedNodes(pr.ID) {
		if !slices.Contains(nodes, j.Node) { // added: no longer waiting
			out[j.Node] = true
		}
	}
	return out
}

// PoolRequestStatus is the open pool request in the admin API.
type PoolRequestStatus struct {
	ID      string    `json:"id"`
	Nodes   int       `json:"nodes"`
	Drives  []string  `json:"drives"`
	Created time.Time `json:"created"`
	Token   string    `json:"token"`
	Command string    `json:"command"`
	Docker  string    `json:"docker"`
	// Witness: the request is for a witness.
	Witness bool               `json:"witness,omitempty"`
	Joined  []PoolJoinedStatus `json:"joined"`
	// LastError is why the pool was not added yet, once every node joined.
	LastError string `json:"lastError,omitempty"`
}

// PoolJoinedStatus is a node that joined.
type PoolJoinedStatus struct {
	Node   string    `json:"node"`
	Drives []string  `json:"drives"`
	Online bool      `json:"online"`
	At     time.Time `json:"at"`
}

func (c *cluster) requestStatus() *PoolRequestStatus {
	pr, ok := c.poolRequest()
	if !ok {
		return nil
	}
	st := &PoolRequestStatus{ID: pr.ID, Nodes: pr.Nodes, Drives: pr.Drives, Created: pr.Created, Token: pr.Token,
		Command: clusterdir.JoinCommand(pr.Token), Docker: clusterdir.DockerJoin(pr.Token, pr.Drives), Witness: pr.Witness}
	joined := c.joinedNodes(pr.ID)
	st.Joined = make([]PoolJoinedStatus, len(joined))
	var wg sync.WaitGroup
	for i, j := range joined {
		st.Joined[i] = PoolJoinedStatus{Node: j.Node, Drives: j.Drives, At: j.At}
		wg.Add(1)
		go func(i int, node string) { // not in the view yet: ask it directly
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_, err := rpc.NewClient(node, c.key, c.rpcT).Unary(ctx, mPing, nil)
			st.Joined[i].Online = err == nil
		}(i, j.Node)
	}
	wg.Wait()
	if v := c.formErr.Load(); v != nil {
		st.LastError = *v
	}
	return st
}

// requestPool opens a request for nodes new nodes with drives (paths; empty:
// this node's drive paths).
func (c *cluster) requestPool(ctx context.Context, nodes int, drives []string, by string, witness bool) (*PoolRequestStatus, error) {
	if c.dir == nil {
		return nil, fmt.Errorf("%w: new nodes join deployments created with `pinion cluster init`; this one adds pools with `pinion admin pool add`", admin.ErrPoolInvalid)
	}
	if nodes < 1 || nodes > 64 {
		return nil, fmt.Errorf("%w: ask for 1 to 64 nodes", admin.ErrPoolInvalid)
	}
	if c.converted.Load() {
		// New nodes would receive the metadata without the server's users.
		return nil, fmt.Errorf("%w: this node is still moving the configuration of the server it was (users, keys, replication targets) into the cluster metadata; try again in a moment", admin.ErrPoolConflict)
	}
	if pr, ok := c.poolRequest(); ok {
		return nil, fmt.Errorf("%w: a request for %d nodes is open; cancel it first", admin.ErrPoolConflict, pr.Nodes)
	}
	if witness {
		nodes, drives = 1, nil
	} else if len(drives) == 0 {
		drives = c.localDrivePaths()
	}
	for i, d := range drives {
		if drives[i] = urlPath(d); !strings.HasPrefix(drives[i], "/") {
			return nil, fmt.Errorf("%w: drive %q: give absolute paths", admin.ErrPoolInvalid, d)
		}
	}
	if len(drives) == 0 && !witness {
		return nil, fmt.Errorf("%w: no drive path given", admin.ErrPoolInvalid)
	}
	certPEM, _, err := c.ca()
	if err != nil {
		return nil, err
	}
	secret := clusterdir.NewSecret()
	sum := sha256.Sum256([]byte(secret))
	id := strings.ReplaceAll(clusterdir.NewSecret()[:12], "-", "x")
	urls := []string{c.selfURL}
	for _, n := range c.view().nodes {
		if n != c.selfURL {
			urls = append(urls, n)
		}
	}
	tok, err := clusterdir.NewPoolToken(urls, certPEM, id, secret, drives)
	if witness {
		tok, err = clusterdir.NewWitnessToken(urls, certPEM, id, secret)
	}
	if err != nil {
		return nil, err
	}
	pr := poolRequest{ID: id, Nodes: nodes, Drives: drives, SecretHash: hex.EncodeToString(sum[:]), Token: tok, Created: time.Now().UTC(), By: by,
		Witness: witness}
	raw, _ := json.Marshal(pr)
	sealed, err := c.sealer.seal(raw)
	if err != nil {
		return nil, err
	}
	if err := c.setMeta(ctx, metaPoolRequest, sealed); err != nil {
		return nil, err
	}
	c.formErr.Store(nil)
	return c.requestStatus(), nil
}

// cancelPoolRequest closes the open request; the nodes that joined leave
// the metadata group.
func (c *cluster) cancelPoolRequest(ctx context.Context) error {
	pr, ok := c.poolRequest()
	if !ok {
		return fmt.Errorf("%w: no pool request is open", admin.ErrNoSuchPool)
	}
	return c.closePoolRequest(ctx, pr, true)
}

func (c *cluster) closePoolRequest(ctx context.Context, pr *poolRequest, removeNodes bool) error {
	for _, j := range c.joinedNodes(pr.ID) {
		if removeNodes {
			if err := c.removeMember(ctx, j.Node); err != nil {
				c.log.Warn("could not remove a node of the canceled pool request from the metadata group", "node", j.Node, "err", err)
			}
		}
		if err := c.deleteMeta(ctx, metaPoolJoined+j.Node); err != nil {
			return err
		}
	}
	c.formErr.Store(nil)
	return c.deleteMeta(ctx, metaPoolRequest)
}

// handlePoolJoin serves the join of a node of a requested pool.
func (c *cluster) handlePoolJoin(w http.ResponseWriter, r *http.Request, req clusterdir.JoinRequest) {
	fail := func(code int, format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		c.log.Warn("join refused", "node", req.Node, "remote", r.RemoteAddr, "reason", msg)
		http.Error(w, msg, code)
	}
	in := c.inst.Load()
	if in == nil {
		fail(http.StatusServiceUnavailable, "this node is starting; try again")
		return
	}
	pr, ok := c.poolRequest()
	if !ok || pr.ID != req.Request {
		fail(http.StatusForbidden, "the pool request of this token is closed (the pool was added or the request canceled); ask for a new token")
		return
	}
	sum := sha256.Sum256([]byte(req.Secret))
	if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(pr.SecretHash)) != 1 {
		fail(http.StatusForbidden, "invalid join secret")
		return
	}
	base := req.Node
	if base == "" {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			fail(http.StatusBadRequest, "cannot tell the node's address; give --advertise https://HOST:PORT")
			return
		}
		port := req.Port
		if port == "" {
			u, _ := url.Parse(c.selfURL)
			port = u.Port()
		}
		base = "https://" + net.JoinHostPort(host, port)
	}
	base, err := clusterdir.NodeBase(base)
	if err != nil || !strings.HasPrefix(base, "https://") {
		fail(http.StatusBadRequest, "the node URL must be https://HOST:PORT")
		return
	}
	if pr.Witness {
		c.joinWitness(w, r, in, pr, req, base, fail)
		return
	}
	if len(req.Drives) != len(pr.Drives) {
		fail(http.StatusBadRequest, "the pool's nodes have %d drives each (%s); give that many with --drives", len(pr.Drives), strings.Join(pr.Drives, " "))
		return
	}
	var eps []string
	seen := map[string]bool{}
	for _, d := range req.Drives {
		p := urlPath(d)
		if !strings.HasPrefix(p, "/") || seen[p] {
			fail(http.StatusBadRequest, "drive %q: give distinct absolute paths", d)
			return
		}
		seen[p] = true
		eps = append(eps, base+p)
	}
	joined := c.joinedNodes(pr.ID)
	again := false
	for _, j := range joined {
		if j.Node == base {
			again = true
		}
	}
	if !again {
		if len(joined) >= pr.Nodes {
			fail(http.StatusForbidden, "the pool request already has its %d nodes", pr.Nodes)
			return
		}
		for _, n := range c.view().nodes {
			if n == base {
				fail(http.StatusForbidden, "%s is already a node of the deployment", base)
				return
			}
		}
	}
	certPEM, keyPEM, err := c.ca()
	if err != nil {
		fail(http.StatusServiceUnavailable, "%v", err)
		return
	}
	cert, err := clusterdir.SignCSR(certPEM, keyPEM, req.CSR, base)
	if err != nil {
		fail(http.StatusBadRequest, "certificate request: %v", err)
		return
	}
	ctx := r.Context()
	if err := c.addMember(ctx, base); err != nil {
		fail(http.StatusServiceUnavailable, "could not add the node to the cluster metadata: %v", err)
		return
	}
	rec, _ := json.Marshal(joinedNode{Request: pr.ID, Node: base, Drives: eps, At: time.Now().UTC()})
	if err := c.setMeta(ctx, metaPoolJoined+base, rec); err != nil {
		fail(http.StatusServiceUnavailable, "could not record the node: %v", err)
		return
	}
	cfg, _ := c.dir.Load()
	v := c.view()
	resp := clusterdir.JoinResponse{ClusterID: cfg.ClusterID, CA: string(certPEM), Cert: cert, Pool: v.list, Groups: v.groups,
		Node: base, Drives: eps, RootUser: in.cfg.RootUser, RootPassword: in.cfg.RootPassword, KMSSecretKey: in.cfg.KMSSecretKey}
	c.log.Info("node joined for a new pool", "node", base, "drives", len(eps), "joined", len(joined)+1, "of", pr.Nodes)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// urlPath turns a drive path into the path of its endpoint URL
// (C:\data -> /C:/data).
func urlPath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	if len(p) >= 2 && p[1] == ':' {
		p = "/" + p
	}
	return p
}

// formPools adds the pool of the open request once all its nodes joined
// (run on every node; the metadata leader acts).
func (c *cluster) formPools(ctx context.Context, in *Instance) {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	lastLog := time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if c.raft == nil || c.raft.Status().State != "leader" {
			continue
		}
		pr, ok := c.poolRequest()
		if !ok || pr.Witness {
			continue // a witness request closes when the witness joins
		}
		joined := c.joinedNodes(pr.ID)
		if len(joined) < pr.Nodes {
			continue
		}
		err := in.AddPool(ctx, interleave(joined[:pr.Nodes]))
		if err != nil {
			msg := err.Error()
			c.formErr.Store(&msg)
			if time.Since(lastLog) > 30*time.Second {
				lastLog = time.Now()
				c.log.Warn("the requested nodes joined but the pool is not added yet; retrying", "err", err)
			}
			continue
		}
		if err := c.closePoolRequest(ctx, pr, false); err != nil {
			c.log.Warn("could not close the pool request", "err", err)
		}
	}
}

// waitToBeAdded waits until pools.json lists a pool with this node's
// drives (a node of a new pool, started before the pool is added).
func (c *cluster) waitToBeAdded(ctx context.Context, drives []drive.Drive) error {
	last := time.Time{}
	for {
		if err := c.checkPeers(ctx); err != nil {
			return err
		}
		if reg, _ := erasure.ReadRegistry(ctx, drives); reg != nil {
			for _, e := range reg.Pools {
				if slices.Contains(e.Endpoints, c.standby[0]) {
					return nil
				}
			}
		}
		if time.Since(last) > 30*time.Second {
			last = time.Now()
			c.log.Info("waiting to be added to the deployment (the pool is added once all its nodes joined and run)", "node", c.selfURL)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// interleave lists the drives of the nodes one drive of each node at a
// time (node1/d1, node2/d1, ..., node1/d2, ...): an erasure set takes
// consecutive drives, so its drives spread over the nodes and a set
// survives the loss of a node whenever its parity allows.
func interleave(nodes []joinedNode) []string {
	var out []string
	for i := 0; ; i++ {
		added := false
		for _, n := range nodes {
			if i < len(n.Drives) {
				out = append(out, n.Drives[i])
				added = true
			}
		}
		if !added {
			return out
		}
	}
}

// localDrivePaths returns the disks of this node's drives, each once (the
// default of a pool request): a pool directory made by a re-layout
// (/data1/.pinion-pool2) counts as its disk (/data1).
func (c *cluster) localDrivePaths() []string {
	var out []string
	for _, e := range c.view().eps {
		if p := physRoot(e.path); e.node == c.self && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// saveTopology records the endpoint list and the pool groups in
// cluster.json, so that `pinion server` starts with every pool.
func (c *cluster) saveTopology() { c.saveTopologyWithout(nil) }

// saveTopologyWithout records the endpoint list without the drives in drop
// (the pools that are decommissioned: the nodes start without them).
func (c *cluster) saveTopologyWithout(drop map[string]bool) {
	if c.dir == nil {
		return
	}
	v := c.view()
	var list []string
	var groups []int
	at := 0
	for _, g := range v.groups {
		if at+g > len(v.list) {
			break
		}
		part := v.list[at : at+g]
		at += g
		if len(part) > 0 && drop[part[0]] {
			continue
		}
		list = append(list, part...)
		groups = append(groups, g)
	}
	if err := c.dir.SaveTopology(list, groups); err != nil {
		c.log.Warn("could not update cluster.json with the pools", "err", err)
	}
}

// poolRequestAdmin adapts the pool requests to the admin API.
type poolRequestAdmin struct{ c *cluster }

func (a poolRequestAdmin) Request(ctx context.Context, nodes int, drives []string, by string) (any, error) {
	return a.c.requestPool(ctx, nodes, drives, by, false)
}

func (a poolRequestAdmin) RequestWitness(ctx context.Context, by string) (any, error) {
	return a.c.requestPool(ctx, 1, nil, by, true)
}

func (a poolRequestAdmin) RequestStatus(ctx context.Context) any {
	if st := a.c.requestStatus(); st != nil {
		return st
	}
	return nil
}

func (a poolRequestAdmin) CancelRequest(ctx context.Context) error { return a.c.cancelPoolRequest(ctx) }

// Defaults reports whether new nodes can join (a deployment created with
// `pinion cluster init`) and the drive paths they use by default.
func (a poolRequestAdmin) Defaults() (bool, []string) { return a.c.dir != nil, a.c.localDrivePaths() }
