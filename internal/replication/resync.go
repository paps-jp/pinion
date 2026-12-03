// SPDX-License-Identifier: MIT OR Apache-2.0

package replication

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// A resync sends what the rules of a bucket did not send by themselves:
// versions written before the rule or its target existed, left PENDING by a
// full queue, or FAILED. It runs in the background, one per bucket, walks the
// keys in order and remembers the last key it finished, so a restarted server
// continues there. It never fills the queue: it waits while the queue of the
// target is longer than resyncHighWater, which leaves the room below the
// queue limit to the versions written meanwhile.

const (
	resyncDir       = ".resync" // under Options.Dir; not a valid target ID
	resyncPage      = 1000
	resyncHighWater = 50_000
	resyncPoll      = 50 * time.Millisecond
)

// The states of a resync.
const (
	ResyncRunning  = "running"
	ResyncFinished = "finished"
	ResyncStopped  = "stopped"
	ResyncFailed   = "failed"
)

// StatusNone names, in ResyncOptions.Status, the versions without a
// replication status: written before the bucket had a rule that matches them.
const StatusNone = "NONE"

// ErrResyncRunning is returned when a bucket already has a running resync.
var ErrResyncRunning = errors.New("a resync of the bucket is already running")

// ErrNoResync is returned when a bucket has no running resync to stop.
var ErrNoResync = errors.New("no resync of the bucket is running")

// ResyncOptions selects what a resync sends. Only the latest version of a
// key is looked at, and REPLICA versions are never sent.
type ResyncOptions struct {
	// All also sends the versions that are replicated already (COMPLETED).
	All bool `json:"all,omitempty"`
	// Prefix limits the resync to the keys that start with it.
	Prefix string `json:"prefix,omitempty"`
	// Since limits it to versions last modified at or after this time.
	Since time.Time `json:"since,omitzero"`
	// Status limits it to versions with one of these replication statuses:
	// NONE, PENDING, FAILED or COMPLETED. Empty means NONE, PENDING and
	// FAILED: everything that is not replicated yet.
	Status []string `json:"status,omitempty"`
}

// ParseStatuses reads a comma-separated list of replication statuses for
// ResyncOptions.Status ("pending,failed").
func ParseStatuses(s string) ([]string, error) {
	var out []string
	for _, f := range strings.Split(s, ",") {
		f = strings.ToUpper(strings.TrimSpace(f))
		switch f {
		case "":
			continue
		case StatusNone, StatusPending, StatusFailed, StatusCompleted:
			if !slices.Contains(out, f) {
				out = append(out, f)
			}
		default:
			return nil, fmt.Errorf("unknown replication status %q (none, pending, failed or completed)", f)
		}
	}
	return out, nil
}

// wants reports whether a version with this replication status is sent.
func (o ResyncOptions) wants(status string) bool {
	if status == StatusReplica {
		return false
	}
	if status == "" {
		status = StatusNone
	}
	if len(o.Status) > 0 {
		return slices.Contains(o.Status, status)
	}
	return o.All || status != StatusCompleted
}

// ResyncStatus reports the resync of a bucket.
type ResyncStatus struct {
	Bucket string `json:"bucket"`
	ResyncOptions
	// State is running, finished, stopped or failed.
	State    string    `json:"state"`
	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished,omitzero"`
	// Scanned counts the keys looked at, Queued the versions queued.
	Scanned int64 `json:"scanned"`
	Queued  int64 `json:"queued"`
	// After is the last key finished: a restarted server continues behind it.
	After string `json:"after,omitempty"`
	Error string `json:"error,omitempty"`
}

type resyncJob struct {
	mu sync.Mutex
	// st is the state as saved: its counters and After belong to the last
	// finished page.
	st      ResyncStatus
	stopped bool
	cancel  context.CancelFunc
	done    chan struct{}
	// live counters, ahead of st while a page is being worked on.
	scanned, queued atomic.Int64
}

func (j *resyncJob) status() ResyncStatus {
	j.mu.Lock()
	defer j.mu.Unlock()
	st := j.st
	st.Status = slices.Clone(st.Status)
	st.Scanned, st.Queued = j.scanned.Load(), j.queued.Load()
	return st
}

func (r *Replicator) resyncPath(bucket string) string {
	return filepath.Join(r.o.Dir, resyncDir, "b-"+bucket+".json")
}

// saveResync writes the saved state of a job (a failure is logged: the
// resync goes on and would only repeat more after a restart).
func (r *Replicator) saveResync(j *resyncJob) {
	j.mu.Lock()
	raw, _ := json.Marshal(j.st)
	path := r.resyncPath(j.st.Bucket)
	j.mu.Unlock()
	err := os.MkdirAll(filepath.Dir(path), 0o700)
	if err == nil {
		if err = os.WriteFile(path+".tmp", raw, 0o600); err == nil {
			err = os.Rename(path+".tmp", path)
		}
	}
	if err != nil {
		r.o.Log.Error("could not save the state of a resync", "path", path, "err", err)
	}
}

// resumeResyncs loads the saved resyncs and continues the ones that were
// running when the server stopped.
func (r *Replicator) resumeResyncs() {
	ents, _ := os.ReadDir(filepath.Join(r.o.Dir, resyncDir))
	for _, e := range ents {
		if !strings.HasPrefix(e.Name(), "b-") || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		var st ResyncStatus
		raw, err := os.ReadFile(filepath.Join(r.o.Dir, resyncDir, e.Name()))
		if err != nil || json.Unmarshal(raw, &st) != nil || st.Bucket == "" {
			continue
		}
		r.mu.Lock()
		if _, ok := r.resyncs[st.Bucket]; ok {
			r.mu.Unlock()
			continue
		}
		j := &resyncJob{st: st, done: make(chan struct{})}
		j.scanned.Store(st.Scanned)
		j.queued.Store(st.Queued)
		r.resyncs[st.Bucket] = j
		if st.State != ResyncRunning {
			close(j.done)
			r.mu.Unlock()
			continue
		}
		ctx, cancel := context.WithCancel(r.ctx)
		j.cancel = cancel
		r.mu.Unlock()
		r.o.Log.Info("continuing a resync", "bucket", st.Bucket, "after", st.After, "queued", st.Queued)
		go r.runResync(ctx, j)
	}
}

// StartResync starts the resync of a bucket in the background.
func (r *Replicator) StartResync(ctx context.Context, bucket string, o ResyncOptions) (ResyncStatus, error) {
	if o.All && len(o.Status) > 0 {
		return ResyncStatus{}, errors.New("all and status cannot be used together")
	}
	cfg, err := r.Config(ctx, bucket)
	if err != nil {
		return ResyncStatus{}, err
	}
	if cfg == nil {
		return ResyncStatus{}, fmt.Errorf("bucket %s has no replication configuration", bucket)
	}
	known := false
	for _, rule := range cfg.Rules {
		if id, _, ok := ParseARN(rule.Destination.Bucket); ok && r.KnownTarget(id) {
			known = true
		}
	}
	if !known {
		return ResyncStatus{}, fmt.Errorf("no rule of bucket %s has a target registered on this server", bucket)
	}
	r.mu.Lock()
	if j := r.resyncs[bucket]; j != nil {
		select {
		case <-j.done:
		default:
			r.mu.Unlock()
			return j.status(), ErrResyncRunning
		}
	}
	base := r.ctx
	if base == nil {
		base = context.Background()
	}
	jctx, cancel := context.WithCancel(base)
	j := &resyncJob{st: ResyncStatus{Bucket: bucket, ResyncOptions: o, State: ResyncRunning, Started: time.Now().UTC()},
		cancel: cancel, done: make(chan struct{})}
	r.resyncs[bucket] = j
	r.mu.Unlock()
	r.saveResync(j)
	go r.runResync(jctx, j)
	return j.status(), nil
}

// Resync starts the resync of a bucket and waits up to wait for it to
// finish; a longer one keeps running in the background (State running).
func (r *Replicator) Resync(ctx context.Context, bucket string, o ResyncOptions, wait time.Duration) (ResyncStatus, error) {
	if _, err := r.StartResync(ctx, bucket, o); err != nil {
		return ResyncStatus{}, err
	}
	r.mu.Lock()
	j := r.resyncs[bucket]
	r.mu.Unlock()
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-j.done:
	case <-t.C:
	case <-ctx.Done():
	}
	return j.status(), nil
}

// StopResync stops the running resync of a bucket. What it queued stays
// queued.
func (r *Replicator) StopResync(bucket string) (ResyncStatus, error) {
	r.mu.Lock()
	j := r.resyncs[bucket]
	r.mu.Unlock()
	if j == nil {
		return ResyncStatus{}, ErrNoResync
	}
	select {
	case <-j.done:
		return j.status(), ErrNoResync
	default:
	}
	j.mu.Lock()
	j.stopped = true
	j.mu.Unlock()
	j.cancel()
	<-j.done
	return j.status(), nil
}

// Resyncs reports the last resync of every bucket that had one.
func (r *Replicator) Resyncs() []ResyncStatus {
	r.mu.Lock()
	jobs := make([]*resyncJob, 0, len(r.resyncs))
	for _, j := range r.resyncs {
		jobs = append(jobs, j)
	}
	r.mu.Unlock()
	out := make([]ResyncStatus, 0, len(jobs))
	for _, j := range jobs {
		out = append(out, j.status())
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Bucket < out[b].Bucket })
	return out
}

func (r *Replicator) runResync(ctx context.Context, j *resyncJob) {
	defer close(j.done)
	err := r.resync(ctx, j)
	j.mu.Lock()
	switch {
	case err == nil:
		j.st.State = ResyncFinished
	case j.stopped:
		j.st.State = ResyncStopped
	case ctx.Err() != nil:
		// The server is stopping: the saved state stays "running", so the
		// next start continues behind the last finished page.
		j.mu.Unlock()
		return
	default:
		j.st.State, j.st.Error = ResyncFailed, err.Error()
	}
	j.st.Finished = time.Now().UTC()
	j.st.Scanned, j.st.Queued = j.scanned.Load(), j.queued.Load()
	st := j.st
	j.mu.Unlock()
	r.saveResync(j)
	r.o.Log.Info("resync ended", "bucket", st.Bucket, "state", st.State, "scanned", st.Scanned, "queued", st.Queued, "err", st.Error)
}

func (r *Replicator) resync(ctx context.Context, j *resyncJob) error {
	j.mu.Lock()
	bucket, o, after := j.st.Bucket, j.st.ResyncOptions, j.st.After
	j.mu.Unlock()
	lctx := ctx
	if r.o.ListContext != nil {
		lctx = r.o.ListContext(ctx)
	}
	for {
		cfg, err := r.Config(ctx, bucket)
		if err != nil {
			return err
		}
		if cfg == nil {
			return fmt.Errorf("bucket %s has no replication configuration", bucket)
		}
		res, err := r.o.Layer.ListObjects(lctx, bucket, o.Prefix, "", after, resyncPage)
		if err != nil {
			return err
		}
		for _, e := range res.Objects {
			if err := ctx.Err(); err != nil {
				return err
			}
			j.scanned.Add(1)
			after = e.Key
			if !o.Since.IsZero() && e.ModTime.Before(o.Since) {
				continue // known from the listing: no need to read the object
			}
			info, err := r.o.Layer.StatObject(ctx, bucket, e.Key, "")
			if err != nil || info.DeleteMarker || !o.wants(info.ReplicationStatus) {
				continue
			}
			if !o.Since.IsZero() && info.ModTime.Before(o.Since) {
				continue
			}
			rule := cfg.Match(e.Key, info.Tags)
			if rule == nil {
				continue
			}
			id, bkt, _ := ParseARN(rule.Destination.Bucket)
			if !r.KnownTarget(id) {
				continue
			}
			if err := r.room(ctx, id); err != nil {
				return err
			}
			if info.ReplicationStatus != StatusPending {
				if err := r.o.Layer.SetReplicationStatus(ctx, bucket, info.Key, info.VersionID, StatusPending); err != nil {
					return err
				}
			}
			if err := r.enqueue(Task{Target: id, Bucket: bucket, Key: info.Key, VersionID: info.VersionID, Op: "put", DestBkt: bkt}); err != nil {
				return err
			}
			j.queued.Add(1)
		}
		if res.IsTruncated && res.NextMarker != "" {
			after = res.NextMarker
		}
		j.mu.Lock()
		j.st.After, j.st.Scanned, j.st.Queued = after, j.scanned.Load(), j.queued.Load()
		j.mu.Unlock()
		r.saveResync(j)
		if !res.IsTruncated {
			return nil
		}
	}
}

// room waits until the queue of a target is short enough for a resync to
// add to it.
func (r *Replicator) room(ctx context.Context, target string) error {
	c := r.prepare(target)
	high := int64(max(1, min(r.o.QueueLimit/2, resyncHighWater)))
	for c.queued.Load() >= high {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(resyncPoll):
		}
	}
	return nil
}
