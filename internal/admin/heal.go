// SPDX-License-Identifier: MIT OR Apache-2.0

package admin

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/iam"
	"github.com/paps-jp/pinion/internal/storage"
)

// maxJobItems bounds the items kept in a job report (damaged ones first).
const maxJobItems = 1000

// HealJob is the state of a heal or verify run.
type HealJob struct {
	ID       string              `json:"id"`
	Kind     string              `json:"kind"` // heal or verify
	Options  storage.HealOptions `json:"options"`
	Running  bool                `json:"running"`
	Started  time.Time           `json:"started"`
	Finished time.Time           `json:"finished,omitzero"`
	Checked  int64               `json:"checked"`
	Counts   map[string]int64    `json:"counts"` // by state
	Items    []storage.HealItem  `json:"items"`  // everything that is not "ok"
	Error    string              `json:"error,omitempty"`
	cancel   context.CancelFunc
}

type healJobs struct {
	mu   sync.Mutex
	last *HealJob
	seq  int
}

func (h *Handler) startJob(kind string, o storage.HealOptions) (*HealJob, error) {
	return h.startJobFunc(kind, o, func(ctx context.Context, fn func(storage.HealItem)) error {
		return h.Layer.Heal(ctx, o, fn)
	})
}

// startJobFunc runs a background job that reports items (heal, verify,
// replica verification); only one job runs at a time.
func (h *Handler) startJobFunc(kind string, o storage.HealOptions, run func(ctx context.Context, fn func(storage.HealItem)) error) (*HealJob, error) {
	h.jobs.mu.Lock()
	defer h.jobs.mu.Unlock()
	if j := h.jobs.last; j != nil && j.Running {
		return nil, errf(http.StatusConflict, "JobRunning", "Wait for it to finish (GET "+Prefix+"/heal) or cancel it (DELETE "+Prefix+"/heal).",
			"a %s job is already running", j.Kind)
	}
	h.jobs.seq++
	ctx, cancel := context.WithCancel(context.Background())
	j := &HealJob{ID: kind + "-" + strconv.Itoa(h.jobs.seq), Kind: kind, Options: o, Running: true,
		Started: time.Now().UTC(), Counts: map[string]int64{}, Items: []storage.HealItem{}, cancel: cancel}
	h.jobs.last = j
	go func() {
		defer cancel()
		err := run(ctx, func(it storage.HealItem) {
			h.jobs.mu.Lock()
			defer h.jobs.mu.Unlock()
			if it.Key != "" {
				j.Checked++
			}
			j.Counts[it.State]++
			if it.State != storage.HealOK && len(j.Items) < maxJobItems {
				j.Items = append(j.Items, it)
			}
		})
		h.jobs.mu.Lock()
		defer h.jobs.mu.Unlock()
		j.Running = false
		j.Finished = time.Now().UTC()
		switch {
		case errors.Is(err, context.Canceled):
			j.Error = "canceled"
		case err != nil:
			j.Error = err.Error()
		}
	}()
	return j.snapshot(), nil
}

func (j *HealJob) snapshot() *HealJob {
	c := *j
	c.Counts = map[string]int64{}
	for k, v := range j.Counts {
		c.Counts[k] = v
	}
	c.Items = append([]storage.HealItem(nil), j.Items...)
	return &c
}

func healOptions(r *http.Request) storage.HealOptions {
	q := r.URL.Query()
	b := func(k string) bool { v := q.Get(k); return v == "1" || v == "true" }
	return storage.HealOptions{Bucket: q.Get("bucket"), Prefix: q.Get("prefix"), Deep: b("deep"), DryRun: b("dryRun")}
}

// heal serves /heal and /verify:
//
//	POST   /heal?bucket=&prefix=&deep=1&dryRun=1   start a heal job
//	POST   /verify?bucket=&prefix=                 start a deep, read-only scrub
//	GET    /heal                                   status of the current or last job
//	DELETE /heal                                   cancel the running job
func (h *Handler) heal(w http.ResponseWriter, r *http.Request, id iam.Identity, kind string) error {
	if err := h.allow(id, "admin:Heal"); err != nil {
		return err
	}
	switch r.Method {
	case http.MethodPost:
		o := healOptions(r)
		if kind == "verify" {
			o.DryRun = true
			if r.URL.Query().Get("deep") != "0" {
				o.Deep = true
			}
		}
		if o.Bucket != "" {
			if _, err := h.Layer.BucketInfo(r.Context(), o.Bucket); err != nil {
				return errf(http.StatusNotFound, "NoSuchBucket", "", "bucket %s does not exist", o.Bucket)
			}
		}
		j, err := h.startJob(kind, o)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusAccepted, j)
		return nil
	case http.MethodGet:
		h.jobs.mu.Lock()
		var j *HealJob
		if h.jobs.last != nil {
			j = h.jobs.last.snapshot()
		}
		h.jobs.mu.Unlock()
		if j == nil {
			return errf(http.StatusNotFound, "NoJob", "Start one with POST "+Prefix+"/heal.", "no heal or verify job has run yet")
		}
		writeJSON(w, http.StatusOK, j)
		return nil
	case http.MethodDelete:
		h.jobs.mu.Lock()
		j := h.jobs.last
		h.jobs.mu.Unlock()
		if j != nil && j.Running {
			j.cancel()
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	return errf(http.StatusMethodNotAllowed, "MethodNotAllowed", "", "use GET, POST or DELETE")
}

// Chaos injects drive faults (enabled with --dev or PINION_CHAOS=1).
type Chaos interface {
	// Apply runs action (kill-drive, slow-drive, corrupt, revive) on a drive
	// given as "[nodeN/]dK" (K is the 1-based drive number) or an endpoint.
	Apply(ctx context.Context, action, drive string, delay time.Duration, count int) (map[string]any, error)
	Status(ctx context.Context) []map[string]any
}

type chaosReq struct {
	Action string `json:"action"`
	Drive  string `json:"drive"`
	Delay  string `json:"delay,omitempty"`
	Count  int    `json:"count,omitempty"`
}

func (h *Handler) chaos(w http.ResponseWriter, r *http.Request, id iam.Identity, body io.Reader) error {
	if err := h.allow(id, "admin:Chaos"); err != nil {
		return err
	}
	if h.Chaos == nil {
		return errf(http.StatusForbidden, "ChaosDisabled", "Start the server with --dev or PINION_CHAOS=1 to allow fault injection.",
			"fault injection is disabled on this server")
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, map[string]any{"drives": h.Chaos.Status(r.Context())})
		return nil
	case http.MethodPost:
		var req chaosReq
		if err := decode(body, &req); err != nil {
			return err
		}
		var delay time.Duration
		if req.Delay != "" {
			d, err := time.ParseDuration(req.Delay)
			if err != nil {
				return errf(http.StatusBadRequest, "InvalidRequest", "Use a Go duration such as 500ms.", "invalid delay: %v", err)
			}
			delay = d
		}
		res, err := h.Chaos.Apply(r.Context(), req.Action, req.Drive, delay, req.Count)
		if err != nil {
			return errf(http.StatusBadRequest, "InvalidRequest", "Actions: kill-drive, slow-drive, corrupt, revive. Drives: d1, node1/d2 or an endpoint.", "%v", err)
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}
	return errf(http.StatusMethodNotAllowed, "MethodNotAllowed", "", "use GET or POST")
}
