// SPDX-License-Identifier: MIT OR Apache-2.0

package lifecycle

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/ext"
	"github.com/paps-jp/pinion/internal/replication"
	"github.com/paps-jp/pinion/internal/storage"
)

// Scanner applies lifecycle rules in the background.
type Scanner struct {
	Layer    *storage.ClusterLayer
	Log      *slog.Logger
	Interval time.Duration
	// Now overrides the clock (tests and `pinion admin lifecycle run --at`).
	Now func() time.Time
	// Events receives s3:LifecycleExpiration:* events (optional).
	Events ext.EventSink
	// Context, when set, wraps the context of every scan (a MinIO takeover
	// scans only the keys Pinion holds: see overlay.UpperOnly).
	Context func(context.Context) context.Context

	mu sync.Mutex // one scan at a time

	totalsMu sync.Mutex
	totals   Stats
	warned   map[string]bool // buckets with a Transition and no cold pool
}

// Totals returns the cumulative statistics since start.
func (s *Scanner) Totals() Stats {
	s.totalsMu.Lock()
	defer s.totalsMu.Unlock()
	return s.totals
}

// Stats summarizes one scan.
type Stats struct {
	Buckets              int `json:"buckets"`
	ExpiredObjects       int `json:"expiredObjects"`       // current versions expired
	ExpiredNoncurrent    int `json:"expiredNoncurrent"`    // non-current versions removed
	RemovedDeleteMarkers int `json:"removedDeleteMarkers"` // expired delete markers removed
	AbortedUploads       int `json:"abortedUploads"`
	Errors               int `json:"errors"`
	// Locked counts versions kept because Object Lock protects them.
	Locked int `json:"locked"`
	// Unreplicated counts versions kept because a replication rule wants
	// them copied and they are not yet (PENDING or FAILED).
	Unreplicated int `json:"unreplicated"`
	// Transitioned counts keys moved to the cold tier, TransitionedBytes
	// their data.
	Transitioned      int   `json:"transitioned"`
	TransitionedBytes int64 `json:"transitionedBytes"`
}

// Run scans every Interval until ctx is done.
func (s *Scanner) Run(ctx context.Context) {
	iv := s.Interval
	if iv <= 0 {
		iv = time.Hour
	}
	t := time.NewTicker(iv)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			st := s.ScanOnce(ctx, time.Time{})
			if st.ExpiredObjects+st.ExpiredNoncurrent+st.RemovedDeleteMarkers+st.AbortedUploads+st.Errors+st.Unreplicated > 0 {
				s.Log.Info("lifecycle scan", "buckets", st.Buckets, "expired", st.ExpiredObjects,
					"noncurrent", st.ExpiredNoncurrent, "deleteMarkers", st.RemovedDeleteMarkers,
					"abortedUploads", st.AbortedUploads, "unreplicated", st.Unreplicated, "errors", st.Errors)
			}
		}
	}
}

func (s *Scanner) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// ScanOnce applies all rules once. A zero at means "now".
func (s *Scanner) ScanOnce(ctx context.Context, at time.Time) Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	if at.IsZero() {
		at = s.now()
	}
	if s.Context != nil {
		ctx = s.Context(ctx)
	}
	var st Stats
	buckets, err := s.Layer.ListBuckets(ctx)
	if err != nil {
		st.Errors++
		return st
	}
	for _, b := range buckets {
		cfg, err := s.Layer.GetBucketConfig(ctx, b.Name)
		if err != nil || len(cfg.Lifecycle) == 0 {
			continue
		}
		lc, err := Parse(cfg.Lifecycle)
		if err != nil {
			st.Errors++
			continue
		}
		st.Buckets++
		var repl *replication.Config
		if len(cfg.Replication) > 0 {
			if repl, err = replication.Parse(cfg.Replication, nil); err != nil {
				st.Errors++
				continue // keep everything rather than lose what may not be copied
			}
		}
		s.scanBucket(ctx, b.Name, cfg.Versioning, lc, repl, at, &st)
	}
	s.totalsMu.Lock()
	s.totals.Buckets = st.Buckets
	s.totals.ExpiredObjects += st.ExpiredObjects
	s.totals.ExpiredNoncurrent += st.ExpiredNoncurrent
	s.totals.RemovedDeleteMarkers += st.RemovedDeleteMarkers
	s.totals.AbortedUploads += st.AbortedUploads
	s.totals.Errors += st.Errors
	s.totals.Locked += st.Locked
	s.totals.Unreplicated += st.Unreplicated
	s.totals.Transitioned += st.Transitioned
	s.totals.TransitionedBytes += st.TransitionedBytes
	s.warned = nil // warn again at the next scan
	s.totalsMu.Unlock()
	return st
}

func (s *Scanner) scanBucket(ctx context.Context, bucket, versioning string, lc *Configuration, repl *replication.Config, at time.Time, st *Stats) {
	// Incomplete multipart uploads.
	for _, r := range lc.Rules {
		a := r.AbortIncompleteMultipartUpload
		if a == nil || r.Status != "Enabled" {
			continue
		}
		ups, err := s.Layer.ListUploads(ctx, bucket, r.prefix())
		if err != nil {
			st.Errors++
			continue
		}
		for _, u := range ups {
			if !at.Before(Due(u.Initiated, a.DaysAfterInitiation)) {
				if err := s.Layer.AbortMultipartUpload(ctx, bucket, u.Key, u.UploadID); err == nil {
					st.AbortedUploads++
				}
			}
		}
	}
	// Versions, key by key.
	keyMarker, vidMarker := "", ""
	var cur string
	var group []storage.ObjectInfo
	flush := func() {
		if len(group) > 0 {
			s.applyKey(ctx, bucket, versioning, lc, repl, group, at, st)
		}
		group = nil
	}
	for {
		res, err := s.Layer.ListObjectVersions(ctx, bucket, "", "", keyMarker, vidMarker, 1000)
		if err != nil {
			st.Errors++
			return
		}
		for _, v := range res.Versions {
			if v.Key != cur {
				flush()
				cur = v.Key
			}
			group = append(group, v)
		}
		if !res.IsTruncated {
			break
		}
		keyMarker, vidMarker = res.NextKeyMarker, res.NextVersionIDMarker
	}
	flush()
}

// applyKey evaluates the rules for all versions of one key (newest first).
// A version a replication rule (repl) wants copied is kept until it is.
func (s *Scanner) applyKey(ctx context.Context, bucket, versioning string, lc *Configuration, repl *replication.Config, vs []storage.ObjectInfo, at time.Time, st *Stats) {
	key := vs[0].Key
	latest := vs[0]
	tags := latest.Tags
	if !latest.DeleteMarker && tags == nil {
		if info, err := s.Layer.StatObject(ctx, bucket, key, latest.VersionID); err == nil {
			tags = info.Tags
		}
	}
	del := func(vid string) bool {
		_, err := s.Layer.DeleteObject(ctx, bucket, key, storage.DeleteOptions{VersionID: vid})
		if errors.Is(err, storage.ErrObjectLocked) {
			st.Locked++ // Object Lock wins over lifecycle rules
			return false
		}
		if err != nil {
			st.Errors++
			return false
		}
		return true
	}
	// unreplicated reports a version a replication rule wants copied that
	// is not copied yet: it stays until it is (counted once).
	kept := map[string]bool{}
	unreplicated := func(v storage.ObjectInfo) bool {
		if repl == nil || v.DeleteMarker {
			return false
		}
		if k, ok := kept[v.VersionID]; ok {
			return k
		}
		info, err := s.Layer.StatObject(ctx, bucket, key, v.VersionID)
		k := err != nil || repl.Match(key, info.Tags) != nil &&
			(info.ReplicationStatus == replication.StatusPending || info.ReplicationStatus == replication.StatusFailed)
		if err != nil {
			st.Errors++
		} else if k {
			st.Unreplicated++
		}
		kept[v.VersionID] = k
		return k
	}
	for _, r := range lc.Rules {
		obj := Object{Key: key, Size: latest.Size, Tags: tags}
		if !r.Matches(obj) {
			continue
		}
		// Non-current versions: a version becomes non-current when its
		// successor (the next newer version) is written.
		if nv := r.NoncurrentVersionExpiration; nv != nil {
			keep := 0
			if nv.NewerNoncurrentVersions != nil {
				keep = *nv.NewerNoncurrentVersions
			}
			var kept []storage.ObjectInfo
			kept = append(kept, vs[0])
			nonCurrentSeen := 0
			for i := 1; i < len(vs); i++ {
				nonCurrentSeen++
				since := vs[i-1].ModTime
				if nonCurrentSeen > keep && !at.Before(Due(since, nv.NoncurrentDays)) && !unreplicated(vs[i]) {
					if del(vs[i].VersionID) {
						st.ExpiredNoncurrent++
						continue
					}
				}
				kept = append(kept, vs[i])
			}
			vs = kept
		}
		if e := r.Expiration; e != nil {
			switch {
			case e.ExpiredObjectDeleteMarker != nil && *e.ExpiredObjectDeleteMarker:
				if len(vs) == 1 && vs[0].DeleteMarker && del(vs[0].VersionID) {
					st.RemovedDeleteMarkers++
					vs = nil
				}
			case !latest.DeleteMarker && len(vs) > 0 && !vs[0].DeleteMarker:
				due := time.Time{}
				if e.Days != nil {
					due = Due(vs[0].ModTime, *e.Days)
				} else if d, err := time.Parse(time.RFC3339, e.Date); err == nil {
					due = d
				}
				if !due.IsZero() && !at.Before(due) && !unreplicated(vs[0]) {
					vid := vs[0].VersionID
					if versioning != "" {
						vid = "" // versioned buckets get a delete marker
					}
					if del(vid) {
						st.ExpiredObjects++
						s.emit(ctx, bucket, key, vid == "")
						if versioning == "" {
							vs = nil
						}
					}
				}
			}
		}
		if len(vs) == 0 {
			return
		}
		for _, tr := range r.Transitions {
			if vs[0].DeleteMarker {
				break
			}
			due := time.Time{}
			if tr.Days != nil {
				due = Due(vs[0].ModTime, *tr.Days)
			} else if d, err := time.Parse(time.RFC3339, tr.Date); err == nil {
				due = d
			}
			if due.IsZero() || at.Before(due) {
				continue
			}
			n, err := s.Layer.TransitionKey(ctx, bucket, key)
			switch {
			case errors.Is(err, storage.ErrNoColdPool):
				s.warnNoCold(bucket)
			case err != nil:
				st.Errors++
			case n > 0:
				st.Transitioned++
				st.TransitionedBytes += n
			}
		}
	}
}

// warnNoCold logs, once per bucket and scan, a Transition rule that has no
// cold pool to move keys to.
func (s *Scanner) warnNoCold(bucket string) {
	s.totalsMu.Lock()
	defer s.totalsMu.Unlock()
	if s.warned == nil {
		s.warned = map[string]bool{}
	}
	if s.warned[bucket] {
		return
	}
	s.warned[bucket] = true
	if s.Log != nil {
		s.Log.Warn("a lifecycle Transition rule has no cold pool to move keys to; put a pool in the cold tier (`pinion admin pool tier ALIAS N cold`)", "bucket", bucket)
	}
}

func (s *Scanner) emit(ctx context.Context, bucket, key string, marker bool) {
	if s.Events == nil {
		return
	}
	name := "s3:LifecycleExpiration:Delete"
	if marker {
		name = "s3:LifecycleExpiration:DeleteMarkerCreated"
	}
	s.Events.Emit(ctx, ext.Event{Name: name, Bucket: bucket, Key: key, Time: time.Now().UTC(), AccessKey: "pinion-lifecycle"})
}
