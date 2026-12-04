// SPDX-License-Identifier: MIT OR Apache-2.0

// Package textindex feeds the contents of objects to the text search
// plugin (search/v1) and answers text: terms of a search with it.
//
// Text search is enabled per bucket (storage.BucketConfig.TextIndex). For
// such a bucket every object event is queued (an internal notification
// target, so it survives restarts and plugin failures), and its delivery
// reads the object as it is then and sends its contents, or its removal,
// to the plugin. Objects written before text search was enabled are sent
// by a backfill that lists the bucket; the plugin stores the backfill's
// cursor with its index, so a lost index is simply rebuilt. The plugin
// never reads objects itself and holds no credentials.
package textindex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/notify"
	"github.com/paps-jp/pinion/internal/plugin"
	"github.com/paps-jp/pinion/internal/search"
	"github.com/paps-jp/pinion/internal/storage"
)

// TargetID is the ID of the internal notification target. The dot keeps it
// apart from the IDs of configured targets and plugins, which cannot hold
// one.
const TargetID = "pinion.text-index"

// maxReadAttempts is how many times an object that cannot be read is
// tried before it is sent as skipped (read-failed), so that one unreadable
// object does not hold up the queue behind it.
const maxReadAttempts = 8

// DefaultMaxObject is the largest object whose contents are sent.
const DefaultMaxObject = 50 << 20

// batchBytes bounds the contents sent in one call.
const batchBytes = 16 << 20

// Skip reasons sent for objects whose contents are not sent.
const (
	SkipTooLarge   = "too-large"
	SkipEncrypted  = "encrypted"
	SkipReadFailed = "read-failed"
)

// Layer is the storage the feeder reads (storage.ClusterLayer).
type Layer interface {
	ListBuckets(ctx context.Context) ([]storage.BucketInfo, error)
	ListObjects(ctx context.Context, bucket, prefix, delimiter, after string, maxKeys int) (storage.ListResult, error)
	StatObject(ctx context.Context, bucket, key, versionID string) (storage.ObjectInfo, error)
	OpenObject(ctx context.Context, bucket, key, versionID string) (storage.Object, error)
	GetBucketConfig(ctx context.Context, bucket string) (storage.BucketConfig, error)
	UpdateBucketConfig(ctx context.Context, bucket string, fn func(*storage.BucketConfig) error) error
}

// Plugin is the search/v1 plugin (plugin.TextSearch).
type Plugin interface {
	Name() string
	Index(ctx context.Context, req plugin.IndexRequest) error
	Search(ctx context.Context, req plugin.SearchTextRequest) (plugin.SearchTextResponse, error)
	IndexStatus(ctx context.Context, bucket string) ([]plugin.BucketIndexStatus, error)
	DropIndex(ctx context.Context, bucket string) error
	ListSkipped(ctx context.Context, req plugin.ListSkippedRequest) (plugin.ListSkippedResponse, error)
}

// usageLayer reports the number of objects of a bucket
// (storage.ClusterLayer), for the progress of a backfill.
type usageLayer interface {
	BucketUsage(bucket string) (objects, bytes int64, err error)
}

// Feeder sends object contents to the plugin and answers text: terms.
type Feeder struct {
	Layer Layer
	// Plugin returns the loaded search/v1 plugin, or nil.
	Plugin func() Plugin
	Log    *slog.Logger
	// MaxObject is the largest object sent (default DefaultMaxObject).
	MaxObject int64
	// Clustered refuses Enable (a cluster needs a plugin on every node).
	Clustered bool
	// Retry is the first delay after a failed backfill (default 5s).
	Retry time.Duration

	mu        sync.Mutex
	jobs      map[string]context.CancelFunc // name NUL bucket -> running job
	readFails map[string]int                // bucket/key -> failed reads in a row
	locks     map[string]*sync.Mutex        // bucket -> read-and-send lock
	backfills map[string]context.CancelFunc // running backfills
	ctx       context.Context
}

// Errors returned to the admin API.
var (
	ErrNoPlugin  = errors.New("the text search plugin (pinion-search-text) is not loaded")
	ErrClustered = errors.New("text search works on a single node for now; this server is part of a cluster")
	ErrEncrypted = errors.New("the bucket encrypts its objects (default encryption); its index would not be encrypted")
)

// Target returns the internal notification target that queues the events
// of the buckets with text search. Its events are never moved to the
// dead-letter queue: a plugin that is down holds them until it is back
// (an unreadable object is sent as skipped instead, see deliver).
func (f *Feeder) Target() notify.Target {
	return notify.Target{ID: TargetID, Type: notify.TypePlugin, Deliver: f.deliver, NoDeadLetter: true,
		Subscribe: func(bucket string) bool { return f.Enabled(bucket) && f.plugin() != nil }}
}

// readFailed counts a failed read of an object; it reports whether the
// object should now be sent as skipped.
func (f *Feeder) readFailed(bucket, key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.readFails == nil {
		f.readFails = map[string]int{}
	}
	k := bucket + "/" + key
	f.readFails[k]++
	if f.readFails[k] < maxReadAttempts {
		return false
	}
	delete(f.readFails, k)
	return true
}

func (f *Feeder) readOK(bucket, key string) {
	f.mu.Lock()
	delete(f.readFails, bucket+"/"+key)
	f.mu.Unlock()
}

func (f *Feeder) plugin() Plugin {
	if f.Plugin == nil {
		return nil
	}
	return f.Plugin()
}

func (f *Feeder) log() *slog.Logger {
	if f.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return f.Log
}

func (f *Feeder) maxObject() int64 {
	if f.MaxObject > 0 {
		return f.MaxObject
	}
	return DefaultMaxObject
}

// Enabled reports whether text search is enabled for a bucket.
func (f *Feeder) Enabled(bucket string) bool {
	cfg, err := f.Layer.GetBucketConfig(context.Background(), bucket)
	return err == nil && cfg.TextIndex != nil
}

func (f *Feeder) lock(bucket string) *sync.Mutex {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.locks == nil {
		f.locks = map[string]*sync.Mutex{}
	}
	l, ok := f.locks[bucket]
	if !ok {
		l = &sync.Mutex{}
		f.locks[bucket] = l
	}
	return l
}

// ---------------------------------------------------------------- events

type record struct {
	S3 struct {
		Bucket struct {
			Name string `json:"name"`
		} `json:"bucket"`
		Object struct {
			Key string `json:"key"`
		} `json:"object"`
	} `json:"s3"`
}

// deliver sends the current state of the objects of a queued event.
func (f *Feeder) deliver(ctx context.Context, payload []byte) error {
	var doc struct {
		Records []record `json:"Records"`
	}
	if err := json.Unmarshal(payload, &doc); err != nil {
		return nil // not an event; nothing to retry
	}
	for _, r := range doc.Records {
		bucket := r.S3.Bucket.Name
		key, err := url.QueryUnescape(r.S3.Object.Key) // S3 style: "+" is a space
		if err != nil {
			key = r.S3.Object.Key
		}
		if !f.Enabled(bucket) {
			continue // disabled since the event was queued
		}
		p := f.plugin()
		if p == nil {
			return ErrNoPlugin
		}
		l := f.lock(bucket)
		l.Lock()
		it, err := f.item(ctx, bucket, key)
		if err != nil && ctx.Err() == nil {
			if !f.readFailed(bucket, key) {
				l.Unlock()
				return err
			}
			f.log().Warn("text index: object unreadable; sent as skipped", "bucket", bucket, "key", key, "err", err)
			it, err = plugin.IndexItem{Bucket: bucket, Key: key, Skipped: SkipReadFailed}, nil
		} else if err == nil {
			f.readOK(bucket, key)
		}
		if err == nil {
			err = p.Index(ctx, plugin.IndexRequest{Items: []plugin.IndexItem{it}})
		}
		l.Unlock()
		if err != nil {
			return err
		}
	}
	return nil
}

// item reads the current version of an object as an IndexItem.
func (f *Feeder) item(ctx context.Context, bucket, key string) (plugin.IndexItem, error) {
	it := plugin.IndexItem{Bucket: bucket, Key: key}
	obj, err := f.Layer.OpenObject(ctx, bucket, key, "")
	if errors.Is(err, storage.ErrObjectNotFound) || errors.Is(err, storage.ErrBucketNotFound) {
		it.Removed = true
		return it, nil
	}
	if err != nil {
		return it, err
	}
	defer obj.Close()
	oi := obj.Info()
	if oi.DeleteMarker {
		it.Removed = true
		return it, nil
	}
	it.VersionID, it.ETag, it.ContentType, it.Size = oi.VersionID, oi.ETag, oi.ContentType, oi.Size
	it.ModifiedUnixNano = oi.ModTime.UnixNano()
	switch {
	case oi.Encryption != nil:
		it.Skipped = SkipEncrypted
	case oi.Size > f.maxObject():
		it.Skipped = SkipTooLarge
	default:
		rd, err := obj.Reader(0, oi.Stored())
		if err != nil {
			return it, err
		}
		defer rd.Close()
		var buf bytes.Buffer
		buf.Grow(int(oi.Size))
		if _, err := io.Copy(&buf, rd); err != nil {
			return it, err
		}
		it.Body = buf.Bytes()
	}
	return it, nil
}

// ---------------------------------------------------------------- backfill

// Start starts the backfills of the enabled buckets and checks every
// interval that none is missing (a plugin that lost its index reports an
// unfinished backfill, which then starts over).
func (f *Feeder) Start(ctx context.Context, interval time.Duration) {
	f.mu.Lock()
	f.ctx = ctx
	f.mu.Unlock()
	if interval <= 0 {
		interval = time.Minute
	}
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			f.Resume(ctx)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

// Resume starts a backfill for every enabled bucket whose backfill the
// plugin does not report as done.
func (f *Feeder) Resume(ctx context.Context) {
	p := f.plugin()
	if p == nil {
		return
	}
	bs, err := f.Layer.ListBuckets(ctx)
	if err != nil {
		return
	}
	var on []string
	for _, b := range bs {
		if f.Enabled(b.Name) {
			on = append(on, b.Name)
		}
	}
	if len(on) == 0 {
		return
	}
	sts, err := p.IndexStatus(ctx, "")
	if err != nil {
		f.log().Warn("text index status", "err", err)
		return
	}
	done, retry := map[string]bool{}, map[string]bool{}
	for _, s := range sts {
		done[s.Bucket], retry[s.Bucket] = s.BackfillDone, s.Retry > 0
	}
	for _, b := range on {
		switch {
		case !done[b]:
			f.startBackfill(b)
		case retry[b]:
			// Objects skipped by older extractors that the plugin can
			// handle now: send them again.
			f.startJob(b, "retry", func(ctx context.Context) error { return f.resendSkipped(ctx, b) })
		}
	}
}

// startJob runs fn for a bucket in the background unless a job of that
// name runs already; a failure is logged and retried at the next Resume.
func (f *Feeder) startJob(bucket, name string, fn func(ctx context.Context) error) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.jobs == nil {
		f.jobs = map[string]context.CancelFunc{}
	}
	id := name + "\x00" + bucket
	if _, running := f.jobs[id]; running || f.ctx == nil {
		return false
	}
	ctx, cancel := context.WithCancel(f.ctx)
	f.jobs[id] = cancel
	go func() {
		defer func() {
			f.mu.Lock()
			delete(f.jobs, id)
			f.mu.Unlock()
			cancel()
		}()
		if err := fn(ctx); err != nil && ctx.Err() == nil {
			f.log().Warn("text index job failed", "job", name, "bucket", bucket, "err", err)
		}
	}()
	return true
}

func (f *Feeder) stopJobs(bucket string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, cancel := range f.jobs {
		if strings.HasSuffix(id, "\x00"+bucket) {
			cancel()
			delete(f.jobs, id)
		}
	}
}

// send reads keys and sends them, in batches of at most batchBytes.
func (f *Feeder) send(ctx context.Context, bucket string, keys []string) error {
	p := f.plugin()
	if p == nil {
		return ErrNoPlugin
	}
	l := f.lock(bucket)
	for len(keys) > 0 {
		l.Lock()
		req := plugin.IndexRequest{}
		size := 0
		for len(keys) > 0 && (size == 0 || size < batchBytes) {
			it, err := f.item(ctx, bucket, keys[0])
			if err != nil {
				if ctx.Err() != nil || !f.readFailed(bucket, keys[0]) {
					l.Unlock()
					return err
				}
				it = plugin.IndexItem{Bucket: bucket, Key: keys[0], Skipped: SkipReadFailed}
			}
			req.Items = append(req.Items, it)
			size += len(it.Body)
			keys = keys[1:]
		}
		err := p.Index(ctx, req)
		l.Unlock()
		if err != nil {
			return err
		}
	}
	return nil
}

// resendSkipped sends again the objects the plugin lists as worth a retry.
func (f *Feeder) resendSkipped(ctx context.Context, bucket string) error {
	p := f.plugin()
	if p == nil {
		return ErrNoPlugin
	}
	after := ""
	for {
		r, err := p.ListSkipped(ctx, plugin.ListSkippedRequest{Bucket: bucket, RetryOnly: true, After: after, Limit: 100})
		if err != nil {
			return err
		}
		keys := make([]string, len(r.Objects))
		for i, o := range r.Objects {
			keys[i] = o.Key
		}
		if err := f.send(ctx, bucket, keys); err != nil {
			return err
		}
		if !r.Truncated || len(keys) == 0 {
			return nil
		}
		after = keys[len(keys)-1]
	}
}

// Reindex rebuilds a bucket's index: the whole bucket (the index is
// dropped and the backfill starts over; results are incomplete meanwhile)
// or, with a prefix, the objects under it (sent again; nothing is
// dropped).
func (f *Feeder) Reindex(ctx context.Context, bucket, prefix string) error {
	if !f.Enabled(bucket) {
		return ErrNotEnabled
	}
	p := f.plugin()
	if p == nil {
		return ErrNoPlugin
	}
	if prefix != "" {
		f.startJob(bucket, "reindex "+prefix, func(ctx context.Context) error {
			after := ""
			for {
				page, err := f.Layer.ListObjects(ctx, bucket, prefix, "", after, 100)
				if err != nil {
					return err
				}
				keys := make([]string, len(page.Objects))
				for i, oi := range page.Objects {
					keys[i] = oi.Key
				}
				if err := f.send(ctx, bucket, keys); err != nil {
					return err
				}
				if !page.IsTruncated || len(keys) == 0 {
					return nil
				}
				after = keys[len(keys)-1]
			}
		})
		return nil
	}
	f.stopBackfill(bucket)
	f.stopJobs(bucket)
	l := f.lock(bucket)
	l.Lock()
	err := p.DropIndex(ctx, bucket)
	l.Unlock()
	if err != nil {
		return err
	}
	f.startBackfill(bucket)
	return nil
}

// ErrNotEnabled reports a bucket without text search.
var ErrNotEnabled = errors.New("text search is not enabled for the bucket")

// Skipped lists the objects of a bucket that are not indexed.
func (f *Feeder) Skipped(ctx context.Context, bucket, reason, after string, limit int) (plugin.ListSkippedResponse, error) {
	p := f.plugin()
	if p == nil {
		return plugin.ListSkippedResponse{}, ErrNoPlugin
	}
	return p.ListSkipped(ctx, plugin.ListSkippedRequest{Bucket: bucket, Reason: reason, After: after, Limit: limit})
}

func (f *Feeder) startBackfill(bucket string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.backfills == nil {
		f.backfills = map[string]context.CancelFunc{}
	}
	if _, running := f.backfills[bucket]; running || f.ctx == nil {
		return
	}
	ctx, cancel := context.WithCancel(f.ctx)
	f.backfills[bucket] = cancel
	go func() {
		defer func() {
			f.mu.Lock()
			delete(f.backfills, bucket)
			f.mu.Unlock()
			cancel()
		}()
		wait := f.Retry
		if wait <= 0 {
			wait = 5 * time.Second
		}
		for {
			err := f.Backfill(ctx, bucket)
			if err == nil || ctx.Err() != nil {
				return
			}
			f.log().Warn("text index backfill failed; retrying", "bucket", bucket, "in", wait, "err", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			wait = min(2*wait, 5*time.Minute)
		}
	}()
}

func (f *Feeder) stopBackfill(bucket string) {
	f.mu.Lock()
	cancel := f.backfills[bucket]
	delete(f.backfills, bucket)
	f.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// Backfill sends the objects of a bucket from where the plugin's cursor
// stands until the end of the listing.
func (f *Feeder) Backfill(ctx context.Context, bucket string) error {
	p := f.plugin()
	if p == nil {
		return ErrNoPlugin
	}
	sts, err := p.IndexStatus(ctx, bucket)
	if err != nil {
		return err
	}
	after := ""
	for _, s := range sts {
		if s.Bucket == bucket {
			if s.BackfillDone {
				return nil
			}
			after = s.BackfillAfter
		}
	}
	for {
		if !f.Enabled(bucket) {
			return nil
		}
		page, err := f.Layer.ListObjects(ctx, bucket, "", "", after, 100)
		if errors.Is(err, storage.ErrBucketNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		l := f.lock(bucket)
		l.Lock()
		req := plugin.IndexRequest{BackfillBucket: bucket}
		size := 0
		cut := false
		for _, oi := range page.Objects {
			if size > 0 && size+int(min(oi.Size, f.maxObject())) > batchBytes {
				cut = true
				break
			}
			it, err := f.item(ctx, bucket, oi.Key)
			if err != nil {
				if ctx.Err() != nil || !f.readFailed(bucket, oi.Key) {
					l.Unlock()
					return err
				}
				f.log().Warn("text index: object unreadable; sent as skipped", "bucket", bucket, "key", oi.Key, "err", err)
				it = plugin.IndexItem{Bucket: bucket, Key: oi.Key, Skipped: SkipReadFailed}
			} else {
				f.readOK(bucket, oi.Key)
			}
			req.Items = append(req.Items, it)
			size += len(it.Body)
			req.BackfillAfter = oi.Key
		}
		if req.BackfillAfter == "" {
			req.BackfillAfter = after
		}
		req.BackfillDone = !cut && !page.IsTruncated
		err = p.Index(ctx, req)
		l.Unlock()
		if err != nil {
			return err
		}
		if req.BackfillDone {
			f.log().Info("text index backfill done", "bucket", bucket)
			return nil
		}
		after = req.BackfillAfter
	}
}

// ---------------------------------------------------------------- admin

// Estimate is what indexing a bucket will take.
type Estimate struct {
	Objects          int64   `json:"objects"`
	Bytes            int64   `json:"bytes"`
	IndexableObjects int64   `json:"indexableObjects"`
	IndexableBytes   int64   `json:"indexableBytes"`
	IndexBytes       int64   `json:"estimatedIndexBytes"`
	Seconds          float64 `json:"estimatedSeconds"`
}

// Rough sizes for estimates: an index is about this fraction of the text
// it is built from, and the plugin indexes about this many bytes a second.
const (
	indexRatio  = 0.5
	bytesPerSec = 8 << 20
)

// textLike reports content types and keys that are probably text.
func textLike(oi storage.ObjectInfo) bool {
	ct := strings.ToLower(oi.ContentType)
	if strings.HasPrefix(ct, "text/") || strings.Contains(ct, "json") || strings.Contains(ct, "xml") || strings.Contains(ct, "markdown") {
		return true
	}
	k := strings.ToLower(oi.Key)
	for _, ext := range []string{".txt", ".md", ".markdown", ".html", ".htm", ".json", ".jsonl", ".csv", ".xml", ".log"} {
		if strings.HasSuffix(k, ext) {
			return true
		}
	}
	return false
}

// Estimate walks a bucket's listing.
func (f *Feeder) Estimate(ctx context.Context, bucket string) (Estimate, error) {
	var e Estimate
	after := ""
	for {
		page, err := f.Layer.ListObjects(ctx, bucket, "", "", after, 1000)
		if err != nil {
			return e, err
		}
		for _, oi := range page.Objects {
			e.Objects++
			e.Bytes += oi.Size
			if oi.Size <= f.maxObject() && oi.Encryption == nil && textLike(oi) {
				e.IndexableObjects++
				e.IndexableBytes += oi.Size
			}
			after = oi.Key
		}
		if !page.IsTruncated {
			break
		}
		if page.NextMarker != "" {
			after = page.NextMarker
		}
	}
	e.IndexBytes = int64(float64(e.IndexableBytes) * indexRatio)
	e.Seconds = float64(e.IndexableBytes)/bytesPerSec + float64(e.Objects)/2000
	return e, nil
}

// Check reports why text search cannot be enabled for a bucket.
func (f *Feeder) Check(ctx context.Context, bucket string) error {
	if f.Clustered {
		return ErrClustered
	}
	if f.plugin() == nil {
		return ErrNoPlugin
	}
	cfg, err := f.Layer.GetBucketConfig(ctx, bucket)
	if err != nil {
		return err
	}
	if len(cfg.Encryption) > 0 {
		return ErrEncrypted
	}
	return nil
}

// Enable enables text search for a bucket and starts its backfill. A
// bucket already enabled is left as it is.
func (f *Feeder) Enable(ctx context.Context, bucket string) error {
	if err := f.Check(ctx, bucket); err != nil {
		return err
	}
	if f.Enabled(bucket) {
		f.startBackfill(bucket)
		return nil
	}
	// A leftover index (a bucket deleted and created again) starts over.
	if err := f.plugin().DropIndex(ctx, bucket); err != nil {
		return err
	}
	err := f.Layer.UpdateBucketConfig(ctx, bucket, func(c *storage.BucketConfig) error {
		c.TextIndex = &storage.BucketTextIndex{Since: time.Now().UTC()}
		return nil
	})
	if err != nil {
		return err
	}
	f.startBackfill(bucket)
	return nil
}

// Disable stops indexing a bucket and drops its index.
func (f *Feeder) Disable(ctx context.Context, bucket string) error {
	err := f.Layer.UpdateBucketConfig(ctx, bucket, func(c *storage.BucketConfig) error {
		c.TextIndex = nil
		return nil
	})
	if err != nil {
		return err
	}
	f.stopBackfill(bucket)
	f.stopJobs(bucket)
	l := f.lock(bucket)
	l.Lock()
	defer l.Unlock()
	if p := f.plugin(); p != nil {
		if err := p.DropIndex(ctx, bucket); err != nil {
			f.log().Warn("text index not dropped", "bucket", bucket, "err", err)
		}
	}
	return nil
}

// BucketStatus is the text search state of one bucket.
type BucketStatus struct {
	Bucket       string           `json:"bucket"`
	Enabled      bool             `json:"enabled"`
	Since        time.Time        `json:"since,omitzero"`
	Objects      int64            `json:"objects"`
	Skipped      int64            `json:"skipped"`
	SkipReasons  map[string]int64 `json:"skipReasons,omitempty"`
	BackfillDone bool             `json:"backfillDone"`
	Updated      time.Time        `json:"updated,omitzero"`
	DiskBytes    int64            `json:"diskBytes"`
	// Progress is the share of the bucket's objects indexed or skipped
	// (0 to 1; 1 once the backfill is done).
	Progress float64 `json:"progress"`
	// Retry counts objects to be sent again to newer extractors.
	Retry     int64  `json:"retry,omitempty"`
	MergeNote string `json:"mergeNote,omitempty"`
}

// Status returns the state of the buckets with text search (or of one).
func (f *Feeder) Status(ctx context.Context, bucket string) ([]BucketStatus, error) {
	var names []string
	if bucket != "" {
		names = []string{bucket}
	} else {
		bs, err := f.Layer.ListBuckets(ctx)
		if err != nil {
			return nil, err
		}
		for _, b := range bs {
			names = append(names, b.Name)
		}
	}
	byName := map[string]plugin.BucketIndexStatus{}
	if p := f.plugin(); p != nil {
		sts, err := p.IndexStatus(ctx, bucket)
		if err != nil {
			return nil, err
		}
		for _, s := range sts {
			byName[s.Bucket] = s
		}
	}
	out := []BucketStatus{}
	for _, n := range names {
		cfg, err := f.Layer.GetBucketConfig(ctx, n)
		if err != nil {
			if bucket != "" {
				return nil, err
			}
			continue
		}
		if cfg.TextIndex == nil && bucket == "" {
			continue
		}
		st := BucketStatus{Bucket: n, Enabled: cfg.TextIndex != nil}
		if cfg.TextIndex != nil {
			st.Since = cfg.TextIndex.Since
		}
		if s, ok := byName[n]; ok && st.Enabled {
			st.Objects, st.Skipped, st.BackfillDone, st.DiskBytes = s.Objects, s.Skipped, s.BackfillDone, s.DiskBytes
			st.Retry, st.MergeNote = s.Retry, s.MergeNote
			st.Progress = 1
			if !s.BackfillDone {
				st.Progress = 0
				if u, ok := f.Layer.(usageLayer); ok {
					if cnt, _, err := u.BucketUsage(n); err == nil && cnt > 0 {
						st.Progress = min(1, float64(s.Objects+s.Skipped)/float64(cnt))
					}
				}
			}
			if s.UpdatedUnixNano > 0 {
				st.Updated = time.Unix(0, s.UpdatedUnixNano).UTC()
			}
			for _, c := range s.SkipReasons {
				if st.SkipReasons == nil {
					st.SkipReasons = map[string]int64{}
				}
				st.SkipReasons[c.Reason] = c.Count
			}
		}
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Bucket < out[j].Bucket })
	return out, nil
}

// Indexing returns the enabled buckets among buckets whose backfill is not
// done (their results may be incomplete).
func (f *Feeder) Indexing(ctx context.Context, buckets []string) []string {
	p := f.plugin()
	if p == nil {
		return nil
	}
	sts, err := p.IndexStatus(ctx, "")
	if err != nil {
		return nil
	}
	done := map[string]bool{}
	for _, s := range sts {
		done[s.Bucket] = s.BackfillDone
	}
	var out []string
	for _, b := range buckets {
		if f.Enabled(b) && !done[b] {
			out = append(out, b)
		}
	}
	return out
}

// ---------------------------------------------------------------- search

// TermError is a text: term the plugin cannot search (too short, ...).
type TermError struct{ Msg, Hint string }

func (e *TermError) Error() string { return e.Msg }

// ErrUnavailable wraps a failing plugin.
var ErrUnavailable = errors.New("text search is unavailable")

var _ search.TextSource = (*Feeder)(nil)

func (f *Feeder) ask(ctx context.Context, req plugin.SearchTextRequest) (plugin.SearchTextResponse, error) {
	p := f.plugin()
	if p == nil {
		return plugin.SearchTextResponse{}, ErrNoPlugin
	}
	r, err := p.Search(ctx, req)
	if err != nil {
		return r, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if r.Error != "" {
		return r, &TermError{Msg: r.Error, Hint: r.Hint}
	}
	return r, nil
}

func matches(cs []plugin.TextCandidate) []search.TextMatch {
	out := make([]search.TextMatch, len(cs))
	for i, c := range cs {
		m := search.TextMatch{Key: c.Key, ETag: c.ETag, Fields: c.Fields, Rank: c.Rank, Boundary: c.Boundary, Modified: c.ModifiedUnixNano}
		for _, sn := range c.Snippets {
			parts := make([]search.SnippetPart, len(sn.Parts))
			for k, p := range sn.Parts {
				parts[k] = search.SnippetPart{Text: p.Text, Hit: p.Hit}
			}
			m.Snippets = append(m.Snippets, search.Snippet{Field: sn.Field, Parts: parts})
		}
		out[i] = m
	}
	return out
}

func request(q search.TextQuery) plugin.SearchTextRequest {
	r := plugin.SearchTextRequest{Bucket: q.Bucket, Term: q.Term, After: q.After, Offset: q.Offset, Limit: q.Limit,
		Keys: q.Keys, Snippets: q.Snippets, Verify: true}
	if q.Relevance {
		r.Sort = "relevance"
	}
	return r
}

// Candidates implements search.TextSource. Candidates are checked against
// the stored text.
func (f *Feeder) Candidates(ctx context.Context, q search.TextQuery) ([]search.TextMatch, bool, error) {
	r, err := f.ask(ctx, request(q))
	if err != nil {
		return nil, false, err
	}
	return matches(r.Candidates), r.Truncated, nil
}

// Contains implements search.TextSource.
func (f *Feeder) Contains(ctx context.Context, q search.TextQuery) (map[string]search.TextMatch, error) {
	r, err := f.ask(ctx, request(q))
	if err != nil {
		return nil, err
	}
	out := make(map[string]search.TextMatch, len(r.Candidates))
	for _, m := range matches(r.Candidates) {
		out[m.Key] = m
	}
	return out, nil
}

// Available reports whether the text search plugin is loaded.
func (f *Feeder) Available() bool { return f.plugin() != nil }
