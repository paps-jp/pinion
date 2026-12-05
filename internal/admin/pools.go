// SPDX-License-Identifier: MIT OR Apache-2.0

package admin

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/paps-jp/pinion/internal/iam"
)

// Errors of Pools.Decommission and Pools.Cancel.
var (
	ErrNoSuchPool   = errors.New("no such pool")
	ErrPoolConflict = errors.New("the pool cannot change state now")
)

// pools serves GET /pools, POST /pools/N/decommission and
// POST /pools/N/cancel.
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
	num, op, _ := strings.Cut(name, "/")
	index, err := strconv.Atoi(num)
	if err != nil || r.Method != http.MethodPost || (op != "decommission" && op != "cancel") {
		return errf(http.StatusNotFound, "NotFound", "Use GET /pools, POST /pools/N/decommission or POST /pools/N/cancel.", "no such pools endpoint")
	}
	if op == "decommission" {
		err = h.Pools.Decommission(ctx, index)
	} else {
		err = h.Pools.Cancel(ctx, index)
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
