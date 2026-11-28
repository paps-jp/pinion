// SPDX-License-Identifier: MIT OR Apache-2.0

package admin

import (
	"context"
	"io"
	"net/http"
	"strings"

	"github.com/paps-jp/pinion/internal/iam"
	"github.com/paps-jp/pinion/internal/replication"
	"github.com/paps-jp/pinion/internal/storage"
)

// ReplicationAdmin is implemented by the replication engine.
type ReplicationAdmin interface {
	Status() []replication.TargetStatus
	AddTarget(ctx context.Context, t replication.Target) error
	RemoveTarget(id string) error
	Resync(ctx context.Context, bucket string, all bool) (int, error)
	Verify(ctx context.Context, bucket string, fn func(storage.HealItem)) error
}

// replication serves:
//
//	GET    /replication/targets           targets with their queue status (secrets redacted)
//	POST   /replication/targets           add a target {id, endpoint, bucket, accessKey, secretKey, region, insecure, ca}
//	DELETE /replication/targets/ID        remove a target
//	POST   /replication/resync?bucket=&all=1
//	POST   /replication/verify?bucket=    compare with the replicas (a job: poll GET /heal)
func (h *Handler) replication(w http.ResponseWriter, r *http.Request, id iam.Identity, name string, body io.Reader) error {
	if err := h.allow(id, "admin:Replication"); err != nil {
		return err
	}
	if h.Replication == nil {
		return errf(http.StatusNotImplemented, "NotImplemented", "", "replication is not enabled on this server")
	}
	m := r.Method
	switch {
	case name == "targets" && m == http.MethodGet, name == "status" && m == http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"targets": h.Replication.Status()})
		return nil
	case name == "targets" && m == http.MethodPost:
		var t replication.Target
		if err := decode(body, &t); err != nil {
			return err
		}
		if err := h.Replication.AddTarget(r.Context(), t); err != nil {
			return errf(http.StatusBadRequest, "InvalidTarget", "Check the endpoint, bucket and credentials of the destination; the bucket must exist.", "%v", err)
		}
		writeJSON(w, http.StatusCreated, map[string]any{"id": t.ID, "arn": t.ARN()})
		return nil
	case strings.HasPrefix(name, "targets/") && m == http.MethodDelete:
		if err := h.Replication.RemoveTarget(strings.TrimPrefix(name, "targets/")); err != nil {
			return errf(http.StatusNotFound, "NotFound", "", "%v", err)
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	case name == "resync" && m == http.MethodPost:
		b := r.URL.Query().Get("bucket")
		n, err := h.Replication.Resync(r.Context(), b, r.URL.Query().Get("all") == "1")
		if err != nil {
			return errf(http.StatusBadRequest, "InvalidRequest", "The bucket needs a replication configuration (`pinion replicate add`).", "%v", err)
		}
		writeJSON(w, http.StatusOK, map[string]any{"bucket": b, "queued": n})
		return nil
	case name == "verify" && m == http.MethodPost:
		b := r.URL.Query().Get("bucket")
		if b == "" {
			return errf(http.StatusBadRequest, "InvalidRequest", "", "missing bucket")
		}
		j, err := h.startJobFunc("replica-verify", storage.HealOptions{Bucket: b, DryRun: true}, func(ctx context.Context, fn func(storage.HealItem)) error {
			return h.Replication.Verify(ctx, b, fn)
		})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusAccepted, j)
		return nil
	}
	return errf(http.StatusNotFound, "NotFound", "", "no such replication endpoint")
}
