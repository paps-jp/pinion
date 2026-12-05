// SPDX-License-Identifier: MIT OR Apache-2.0

package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/paps-jp/pinion/internal/clusterdir"
	"github.com/paps-jp/pinion/internal/raft"
)

// A witness is a machine with no drive in a deployment of two machines: it
// votes in the metadata group (it never leads) and holds locks, so that the
// machine left when the other one stops still has a majority. Reads go on
// either way; with the witness, the metadata (users, settings, pool
// operations) and the lock service go on too. Object writes need more than
// half of a set's drives, so with two machines they wait until the stopped
// one is back.

// joinWitness serves the join of the witness of an open witness request.
func (c *cluster) joinWitness(w http.ResponseWriter, r *http.Request, in *Instance, pr *poolRequest, req clusterdir.JoinRequest, base string,
	fail func(code int, format string, args ...any)) {
	if slices.Contains(c.view().nodes, base) {
		fail(http.StatusForbidden, "%s is already a node of the deployment", base)
		return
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
		fail(http.StatusServiceUnavailable, "could not add the witness to the cluster metadata: %v", err)
		return
	}
	rec, _ := json.Marshal(map[string]any{"url": base, "joined": time.Now().UTC()})
	if err := c.setMeta(ctx, metaWitness+base, rec); err != nil {
		fail(http.StatusServiceUnavailable, "could not record the witness: %v", err)
		return
	}
	if err := c.closePoolRequest(ctx, pr, false); err != nil {
		c.log.Warn("could not close the witness request", "err", err)
	}
	cfg, _ := c.dir.Load()
	v := c.view()
	resp := clusterdir.JoinResponse{ClusterID: cfg.ClusterID, CA: string(certPEM), Cert: cert, Pool: v.list, Groups: v.groups,
		Node: base, RootUser: in.cfg.RootUser, RootPassword: in.cfg.RootPassword, Witness: true}
	c.log.Info("witness joined", "node", base)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
	// The lock service takes the witness in (on the metadata leader).
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		for ctx.Err() == nil {
			if err := in.poolOp(ctx, poolOp{Op: "locks"}); err == nil {
				return
			}
			time.Sleep(2 * time.Second)
		}
	}()
}

// Witness runs a witness node: the metadata group and the lock service, no
// storage.
type Witness struct {
	cl *cluster
}

// NewWitness starts a witness from cfg (Drives: the deployment's endpoint
// list, Witness: this node's URL, ClusterDir, Gate, RPCTLS and the root
// credentials). The gate answers health checks; S3 requests are refused.
func NewWitness(ctx context.Context, cfg Config) (*Witness, error) {
	if cfg.Witness == "" || cfg.Gate == nil || cfg.ClusterDir == "" {
		return nil, errors.New("a witness needs its URL, the RPC gate and the cluster directory (internal error)")
	}
	cl, err := newCluster(cfg, cfg.Gate)
	if err != nil {
		return nil, err
	}
	if err := cl.startRaft(cl.metaDir(), raft.Config{Voters: cfg.Bootstrap}, cfg.Fsync); err != nil {
		return nil, err
	}
	cfg.Gate.Ready(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/minio/health/live", "/minio/health/ready", "/minio/health/cluster":
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Error(w, fmt.Sprintf("%s is a witness of the deployment: it holds no data; use another node", cl.selfURL), http.StatusServiceUnavailable)
	}))
	return &Witness{cl: cl}, nil
}

// Status reports the witness's view of the metadata group.
func (w *Witness) Status() raft.Status { return w.cl.raft.Status() }

// Close stops the witness.
func (w *Witness) Close() { w.cl.close() }
