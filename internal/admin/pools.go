// SPDX-License-Identifier: MIT OR Apache-2.0

package admin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/paps-jp/pinion/internal/iam"
	"github.com/paps-jp/pinion/internal/topology"
)

// Errors of Pools.Decommission and Pools.Cancel.
var (
	ErrNoSuchPool   = errors.New("no such pool")
	ErrPoolConflict = errors.New("the pool cannot change state now")
	ErrPoolInvalid  = errors.New("invalid pool")
)

// PoolAdder adds a pool to a running distributed deployment (optional on
// Pools).
type PoolAdder interface {
	Add(ctx context.Context, endpoints []string) error
}

// PoolTierer puts a pool in the cold tier or takes it out (optional on
// Pools).
type PoolTierer interface {
	SetTier(ctx context.Context, index int, tier string) error
}

// addPool serves POST /pools {"endpoints": ["http(s)://node/path", ...]}.
func (h *Handler) addPool(w http.ResponseWriter, r *http.Request, id iam.Identity) error {
	if err := h.allow(id, "admin:Cluster"); err != nil {
		return err
	}
	a, ok := h.Pools.(PoolAdder)
	if !ok {
		return errf(http.StatusNotFound, "NotClustered", "Restart a single server with the drives of the new pool after the existing ones.",
			"pools are added to this deployment by restarting it")
	}
	var req struct {
		Endpoints []string `json:"endpoints"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		return errf(http.StatusBadRequest, "InvalidRequest", `Send {"endpoints": ["https://node5:9000/data1", ...]}.`, "invalid body: %v", err)
	}
	eps, err := topology.ExpandEllipses(req.Endpoints)
	if err != nil {
		return errf(http.StatusBadRequest, "InvalidPool", "Write ranges as {1...4}.", "%v", err)
	}
	err = a.Add(r.Context(), eps)
	switch {
	case errors.Is(err, ErrPoolInvalid):
		return errf(http.StatusBadRequest, "InvalidPool", "Give every drive of the new pool as http(s)://node:port/path; the drive count must divide into sets of 2 to 16.", "%v", err)
	case errors.Is(err, ErrPoolConflict):
		return errf(http.StatusConflict, "PoolState", "Check `pinion admin pool ls ALIAS` and the new nodes.", "%v", err)
	case err != nil:
		return err
	}
	h.Log.Info("pool added", "drives", len(eps), "by", id.Username)
	writeJSON(w, http.StatusOK, map[string]any{"pools": h.Pools.Status(r.Context())})
	return nil
}

// poolRequest serves /cluster/add: GET the open request for new nodes, POST
// {"nodes": N, "drives": ["/data1", ...]} to open one, DELETE to cancel it.
func (h *Handler) poolRequest(w http.ResponseWriter, r *http.Request, id iam.Identity) error {
	if h.PoolRequests == nil {
		return errf(http.StatusNotFound, "NotClustered", "Start the server with `pinion cluster init` to let new nodes join.", "this server takes no new nodes")
	}
	ctx := r.Context()
	switch r.Method {
	case http.MethodGet:
		joinable, drives := h.PoolRequests.Defaults()
		writeJSON(w, http.StatusOK, map[string]any{"request": h.PoolRequests.RequestStatus(ctx), "joinable": joinable, "drives": drives})
		return nil
	case http.MethodPost:
		var req struct {
			Nodes   int      `json:"nodes"`
			Drives  []string `json:"drives"`
			Witness bool     `json:"witness"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			return errf(http.StatusBadRequest, "InvalidRequest", `Send {"nodes": 4, "drives": ["/data1", "/data2"]}.`, "invalid body: %v", err)
		}
		drives, err := topology.ExpandEllipses(req.Drives)
		if err != nil {
			return errf(http.StatusBadRequest, "InvalidPool", "Write ranges as /data{1...4}.", "%v", err)
		}
		var st any
		if req.Witness {
			st, err = h.PoolRequests.RequestWitness(ctx, id.Username)
		} else {
			st, err = h.PoolRequests.Request(ctx, req.Nodes, drives, id.Username)
		}
		switch {
		case errors.Is(err, ErrPoolInvalid):
			return errf(http.StatusBadRequest, "InvalidPool", "Ask for 1 to 64 nodes with absolute drive paths.", "%v", err)
		case errors.Is(err, ErrPoolConflict):
			return errf(http.StatusConflict, "PoolRequestOpen", "Cancel the open request with DELETE /cluster/add first.", "%v", err)
		case err != nil:
			return err
		}
		h.Log.Info("pool request opened", "nodes", req.Nodes, "by", id.Username)
		writeJSON(w, http.StatusOK, map[string]any{"request": st})
		return nil
	case http.MethodDelete:
		err := h.PoolRequests.CancelRequest(ctx)
		if errors.Is(err, ErrNoSuchPool) {
			return errf(http.StatusNotFound, "NoPoolRequest", "", "%v", err)
		}
		if err != nil {
			return err
		}
		h.Log.Info("pool request canceled", "by", id.Username)
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	return errf(http.StatusMethodNotAllowed, "MethodNotAllowed", "Use GET, POST or DELETE.", "method %s", r.Method)
}

// pools serves GET /pools, POST /pools (add a pool), POST
// /pools/N/decommission and POST /pools/N/cancel.
func (h *Handler) pools(w http.ResponseWriter, r *http.Request, id iam.Identity, name string) error {
	action := "admin:ServerInfo"
	if r.Method != http.MethodGet {
		action = "admin:Decommission"
	}
	if err := h.allow(id, action); err != nil {
		return err
	}
	if h.Pools == nil {
		return errf(http.StatusNotFound, "OnePool", "Add a pool: restart the server with the drives of a new pool after the existing ones (for example `pinion server /data{1...4} /data{5...8}`).",
			"this deployment has one pool")
	}
	ctx := r.Context()
	if name == "" && r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, map[string]any{"pools": h.Pools.Status(ctx)})
		return nil
	}
	if name == "" && r.Method == http.MethodPost {
		return h.addPool(w, r, id)
	}
	num, op, _ := strings.Cut(name, "/")
	index, err := strconv.Atoi(num)
	if err != nil || r.Method != http.MethodPost || (op != "decommission" && op != "cancel" && op != "tier") {
		return errf(http.StatusNotFound, "NotFound", "Use GET /pools, POST /pools/N/decommission, POST /pools/N/cancel or POST /pools/N/tier?tier=cold|standard.", "no such pools endpoint")
	}
	switch op {
	case "decommission":
		err = h.Pools.Decommission(ctx, index)
	case "cancel":
		err = h.Pools.Cancel(ctx, index)
	case "tier":
		t, ok := h.Pools.(PoolTierer)
		if !ok {
			return errf(http.StatusNotFound, "NotFound", "", "this deployment has no tiers")
		}
		tier := strings.ToLower(r.URL.Query().Get("tier"))
		if tier != "cold" && tier != "standard" && tier != "" {
			return errf(http.StatusBadRequest, "InvalidTier", "Use ?tier=cold or ?tier=standard.", "unknown tier %q", tier)
		}
		if tier == "standard" {
			tier = ""
		}
		err = t.SetTier(ctx, index, tier)
	}
	if errors.Is(err, ErrPoolInvalid) {
		return errf(http.StatusBadRequest, "InvalidTier", "", "%v", err)
	}
	switch {
	case errors.Is(err, ErrNoSuchPool):
		return errf(http.StatusNotFound, "NoSuchPool", "List the pools with `pinion admin pool ls ALIAS`.", "%v", err)
	case errors.Is(err, ErrPoolConflict):
		return errf(http.StatusConflict, "PoolState", "Check the pool states with `pinion admin pool ls ALIAS`.", "%v", err)
	case err != nil:
		return err
	}
	h.Log.Info("pool "+op, "pool", index, "by", id.Username)
	writeJSON(w, http.StatusOK, map[string]any{"pools": h.Pools.Status(ctx)})
	return nil
}
