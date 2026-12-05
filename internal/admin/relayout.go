// SPDX-License-Identifier: MIT OR Apache-2.0

package admin

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/paps-jp/pinion/internal/iam"
)

// relayout serves /cluster/relayout: GET the plan (what a re-layout would
// do now) and the running or last re-layout, POST {"rate": bytes/s,
// "cleanTrash": bool} to start one, PATCH {"rate": ...} to change its speed,
// DELETE to stop it.
func (h *Handler) relayout(w http.ResponseWriter, r *http.Request, id iam.Identity) error {
	if h.Relayout == nil {
		return errf(http.StatusNotFound, "NotClustered", "Add machines first (`pinion cluster add`).", "this deployment cannot be laid out again")
	}
	ctx := r.Context()
	var req struct {
		Rate       int64 `json:"rate"`
		CleanTrash bool  `json:"cleanTrash"`
	}
	if r.Method == http.MethodPost || r.Method == http.MethodPatch {
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			return errf(http.StatusBadRequest, "InvalidRequest", `Send {"rate": 104857600, "cleanTrash": true} (rate in bytes per second, 0 for no bound).`, "invalid body: %v", err)
		}
	}
	var out any
	var err error
	switch r.Method {
	case http.MethodGet:
		out, err = h.Relayout.Status(ctx)
	case http.MethodPost:
		var plan any
		plan, err = h.Relayout.Start(ctx, req.Rate, req.CleanTrash, id.Username)
		if errors.Is(err, ErrPoolInvalid) {
			// The plan says why: the client shows it.
			writeJSON(w, http.StatusBadRequest, map[string]any{"code": "RelayoutNotPossible", "message": err.Error(), "plan": plan})
			return nil
		}
		if err == nil {
			h.Log.Info("re-layout started", "by", id.Username, "rate", req.Rate, "cleanTrash", req.CleanTrash)
			out, err = h.Relayout.Status(ctx)
		}
	case http.MethodPatch:
		if err = h.Relayout.SetRate(ctx, req.Rate); err == nil {
			out, err = h.Relayout.Status(ctx)
		}
	case http.MethodDelete:
		if err = h.Relayout.Cancel(ctx); err == nil {
			h.Log.Info("re-layout canceled", "by", id.Username)
			out, err = h.Relayout.Status(ctx)
		}
	default:
		return errf(http.StatusMethodNotAllowed, "MethodNotAllowed", "Use GET, POST, PATCH or DELETE.", "method %s", r.Method)
	}
	switch {
	case errors.Is(err, ErrNoSuchPool):
		return errf(http.StatusNotFound, "NoRelayout", "Start one with POST /cluster/relayout.", "%v", err)
	case errors.Is(err, ErrPoolConflict):
		return errf(http.StatusConflict, "RelayoutState", "Check GET /cluster/relayout.", "%v", err)
	case errors.Is(err, ErrPoolInvalid):
		return errf(http.StatusBadRequest, "RelayoutNotPossible", "", "%v", err)
	case err != nil:
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}
