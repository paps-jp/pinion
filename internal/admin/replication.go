// SPDX-License-Identifier: MIT OR Apache-2.0

package admin

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/iam"
	"github.com/paps-jp/pinion/internal/replication"
	"github.com/paps-jp/pinion/internal/storage"
)

// ReplicationAdmin is implemented by the replication engine.
type ReplicationAdmin interface {
	Status() []replication.TargetStatus
	AddTarget(ctx context.Context, t replication.Target) error
	RemoveTarget(id string) error
	Resync(ctx context.Context, bucket string, o replication.ResyncOptions, wait time.Duration) (replication.ResyncStatus, error)
	StopResync(bucket string) (replication.ResyncStatus, error)
	Resyncs() []replication.ResyncStatus
	Verify(ctx context.Context, bucket string, fn func(storage.HealItem)) error
}

// replication serves:
//
//	GET    /replication/targets           targets with their queue status (secrets redacted) and the resyncs
//	POST   /replication/targets           add a target {id, endpoint, bucket, accessKey, secretKey, region, insecure, ca}
//	DELETE /replication/targets/ID        remove a target
//	POST   /replication/resync?bucket=    start a resync; all=1, prefix=, since=RFC 3339, status=pending,failed, wait=SECONDS
//	DELETE /replication/resync?bucket=    stop the running resync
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
		writeJSON(w, http.StatusOK, map[string]any{"targets": h.Replication.Status(), "resyncs": h.Replication.Resyncs()})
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
		q := r.URL.Query()
		b := q.Get("bucket")
		o := replication.ResyncOptions{All: q.Get("all") == "1", Prefix: q.Get("prefix")}
		var err error
		if v := q.Get("since"); v != "" {
			if o.Since, err = time.Parse(time.RFC3339, v); err != nil {
				return errf(http.StatusBadRequest, "InvalidRequest", "", "since: expected an RFC 3339 time such as 2026-01-31T00:00:00Z")
			}
		}
		if o.Status, err = replication.ParseStatuses(q.Get("status")); err != nil {
			return errf(http.StatusBadRequest, "InvalidRequest", "", "status: %v", err)
		}
		// A short resync answers with its result as it always did; a long
		// one keeps running and the answer says so (state "running").
		wait := resyncWait
		if v := q.Get("wait"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 || n > 3600 {
				return errf(http.StatusBadRequest, "InvalidRequest", "", "wait: expected a number of seconds from 0 to 3600")
			}
			wait = time.Duration(n) * time.Second
		}
		st, err := h.Replication.Resync(r.Context(), b, o, wait)
		if errors.Is(err, replication.ErrResyncRunning) {
			return errf(http.StatusConflict, "ResyncRunning", "Follow it with `pinion replicate status`, or stop it with `pinion replicate resync ALIAS/BUCKET --stop`.", "a resync of bucket %s is already running", b)
		}
		if err != nil {
			return errf(http.StatusBadRequest, "InvalidRequest", "The bucket needs a replication configuration with a registered target (`pinion replicate add`).", "%v", err)
		}
		writeJSON(w, http.StatusOK, st)
		return nil
	case name == "resync" && m == http.MethodDelete:
		b := r.URL.Query().Get("bucket")
		st, err := h.Replication.StopResync(b)
		if err != nil {
			return errf(http.StatusNotFound, "NotFound", "", "no resync of bucket %s is running", b)
		}
		writeJSON(w, http.StatusOK, st)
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

// resyncWait is how long POST /replication/resync waits for the resync to
// finish before it answers that it is still running.
const resyncWait = 5 * time.Second
