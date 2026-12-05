// SPDX-License-Identifier: MIT OR Apache-2.0

package admin

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/paps-jp/pinion/internal/iam"
)

// Errors of Pools.Decommission, Pools.Cancel and Pools.SetClass.
var (
	ErrNoSuchPool       = errors.New("no such pool")
	ErrPoolConflict     = errors.New("the pool cannot change state now")
	ErrInvalidPoolClass = errors.New("invalid storage class")
)

// pools serves GET /pools, POST /pools/N/decommission,
// POST /pools/N/cancel and PUT /pools/N ({"class": "COLD"}).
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
	put := r.Method == http.MethodPut && op == ""
	if err != nil || !put && (r.Method != http.MethodPost || (op != "decommission" && op != "cancel")) {
		return errf(http.StatusNotFound, "NotFound", "Use GET /pools, POST /pools/N/decommission, POST /pools/N/cancel or PUT /pools/N.", "no such pools endpoint")
	}
	var body struct {
		Class string `json:"class"`
	}
	switch {
	case put:
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body); err != nil {
			return errf(http.StatusBadRequest, "InvalidRequest", `Send {"class": "COLD"}.`, "invalid body: %v", err)
		}
		op = "class " + body.Class
		err = h.Pools.SetClass(ctx, index, body.Class)
	case op == "decommission":
		err = h.Pools.Decommission(ctx, index)
	default:
		err = h.Pools.Cancel(ctx, index)
	}
	switch {
	case errors.Is(err, ErrInvalidPoolClass):
		return errf(http.StatusBadRequest, "InvalidStorageClass", "Name the class in capital letters, for example COLD.", "%v", err)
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
