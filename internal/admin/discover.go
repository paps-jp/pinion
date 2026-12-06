// SPDX-License-Identifier: MIT OR Apache-2.0

package admin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/paps-jp/pinion/internal/iam"
)

// AdoptRequest is one server to add, with the code it shows.
type AdoptRequest struct {
	ID   string `json:"id"`
	Code string `json:"code"`
}

// ErrCannotAdd is returned when the chosen servers cannot be added (not
// listed any more, another version, no drives, ...).
var ErrCannotAdd = errors.New("cannot add")

// WrongCodeError reports a code that is not the one the server shows.
type WrongCodeError struct{ Name string }

func (e *WrongCodeError) Error() string {
	return "the code for " + e.Name + " does not match the one it shows"
}

// Discoverer lists and adds the new servers waiting on the network.
type Discoverer interface {
	List(ctx context.Context) (any, error)
	Probe(ctx context.Context, address string) (any, error)
	AdoptServers(ctx context.Context, machines []AdoptRequest, as, by string) (any, error)
}

// discover serves /cluster/discover: GET the waiting servers, POST probe
// {"address": "192.168.1.23"} to find one by address, POST adopt
// {"machines": [{"id", "code"}], "as": "pool"|"witness"} to add them.
func (h *Handler) discover(w http.ResponseWriter, r *http.Request, id iam.Identity, op string) error {
	if h.Discover == nil {
		return errf(http.StatusNotFound, "NotClustered", "Create the cluster with `pinion cluster init` (or turn this server into one) first.", "this server does not add new servers")
	}
	ctx := r.Context()
	var out any
	var err error
	switch {
	case op == "" && r.Method == http.MethodGet:
		out, err = h.Discover.List(ctx)
	case op == "probe" && r.Method == http.MethodPost:
		var req struct {
			Address string `json:"address"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil || req.Address == "" {
			return errf(http.StatusBadRequest, "InvalidRequest", `Send {"address": "192.168.1.23"}.`, "missing address")
		}
		out, err = h.Discover.Probe(ctx, req.Address)
	case op == "adopt" && r.Method == http.MethodPost:
		var req struct {
			Machines []AdoptRequest `json:"machines"`
			As       string         `json:"as"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
			return errf(http.StatusBadRequest, "InvalidRequest", `Send {"machines": [{"id": "...", "code": "482913"}], "as": "pool"}.`, "invalid body: %v", err)
		}
		out, err = h.Discover.AdoptServers(ctx, req.Machines, req.As, id.Username)
		if err == nil {
			h.Log.Info("new servers added", "servers", len(req.Machines), "as", req.As, "by", id.Username)
			out = map[string]any{"request": out}
		}
	default:
		return errf(http.StatusNotFound, "NotFound", "Use GET /cluster/discover, POST /cluster/discover/probe or POST /cluster/discover/adopt.", "no such endpoint")
	}
	var wc *WrongCodeError
	switch {
	case errors.As(err, &wc):
		return errf(http.StatusBadRequest, "WrongCode", "Enter the 6-digit code the new server shows (docker logs for a container).", "%v", err)
	case errors.Is(err, ErrCannotAdd), errors.Is(err, ErrPoolInvalid):
		return errf(http.StatusBadRequest, "CannotAdd", "", "%v", err)
	case errors.Is(err, ErrPoolConflict):
		return errf(http.StatusConflict, "CannotAdd", "Cancel the open request for new nodes first (Cluster → Add nodes).", "%v", err)
	case err != nil:
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}
