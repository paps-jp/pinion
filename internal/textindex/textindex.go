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
	"slices"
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
	IndexStatus(ctx context.Context, req plugin.IndexStatusRequest) ([]plugin.BucketIndexStatus, error)
	DropIndex(ctx context.Context, bucket string) error
	ListSkipped(ctx context.Context, req plugin.ListSkippedRequest) (plugin.ListSkippedResponse, error)
	Count(ctx context.Context, req plugin.CountRequest) (plugin.CountResponse, error)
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
	// Duty, in a cluster, reports whether this node holds the index (the
	// metadata leader): only it runs the backfills. Plugin then passes the
	// calls of the other nodes to it. Nil on a single node.
	Duty func() bool
	// DutyNode, in a cluster, returns the URL of the node that holds the
	// index ("" while none does).
	DutyNode func() string
	// KMS makes the keys of encrypted buckets' indexes and opens their
	// objects (encrypt.go); without it, encrypted buckets are refused.
	KMS KMS
	// ExternalKMS is set when a KMS plugin issues the keys of new objects:
	// encrypted buckets are refused.
	ExternalKMS bool
	// Retry is the first delay after a failed backfill (default 5s).
	Retry time.Duration

	mu        sync.Mutex
	jobs      map[string]*job        // name NUL bucket -> running job
	readFails map[string]int         // bucket/key -> failed reads in a row
	locks     map[string]*sync.Mutex // bucket -> read-and-send lock
	backfills map[string]*job        // running backfills
	ctx       context.Context
}

// job is a running background job. One that was stopped may still be
// running when its successor starts, so a job that ends removes only its
// own entry from the map (finish).
type job struct{ cancel context.CancelFunc }

func (f *Feeder) finish(m map[string]*job, id string, j *job) {
	f.mu.Lock()
	if m[id] == j {
		delete(m, id)
	}
	f.mu.Unlock()
	j.cancel()
}

// Errors returned to the admin API.
var (
	ErrNoPlugin  = errors.New("the text search plugin (pinion-search-text) is not loaded")
	ErrEncrypted = errors.New("the bucket encrypts its objects (default encryption), and its index cannot be encrypted")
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

// settings returns the bucket's settings for the plugin, as JSON ("" when
// there are none).
func (f *Feeder) settings(ctx context.Context, bucket string) (string, error) {
	cfg, err := f.Layer.GetBucketConfig(ctx, bucket)
	if err != nil || cfg.TextIndex == nil || len(cfg.TextIndex.Bundles) == 0 {
		return "", nil //nolint:nilerr // a bucket gone or disabled has none
	}
	raw, err := json.Marshal(struct {
		Bundles []storage.TextBundle `json:"bundles"`
	}{cfg.TextIndex.Bundles})
	return string(raw), err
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
		ikey, err := f.indexKey(ctx, bucket)
		if err != nil {
			return err
		}
		l := f.lock(bucket)
		l.Lock()
		it, err := f.item(ctx, bucket, key, ikey != nil)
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
			var settings string
			if settings, err = f.settings(ctx, bucket); err == nil {
				err = p.Index(ctx, plugin.IndexRequest{Items: []plugin.IndexItem{it}, Settings: settings, IndexKeys: keyOf(bucket, ikey)})
			}
		}
		l.Unlock()
		if err != nil {
			return err
		}
	}
	return nil
}

// item reads the current version of an object as an IndexItem. With
// sealed (the index is encrypted) an encrypted object is decrypted when it
// can be; otherwise it is skipped.
func (f *Feeder) item(ctx context.Context, bucket, key string, sealed bool) (plugin.IndexItem, error) {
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
	case oi.Encryption != nil && (!sealed || !f.openable(oi.Encryption)):
		it.Skipped = SkipEncrypted
	case oi.Size > f.maxObject():
		it.Skipped = SkipTooLarge
	case oi.Encryption != nil:
		body, err := f.plainBody(bucket, key, obj)
		if err != nil {
			return it, err
		}
		it.Body = body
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
	if f.Duty != nil && !f.Duty() {
		return // the node holding the index runs them
	}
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
	sts, err := p.IndexStatus(ctx, plugin.IndexStatusRequest{IndexKeys: f.indexKeys(ctx, on)})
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
		f.jobs = map[string]*job{}
	}
	id := name + "\x00" + bucket
	if _, running := f.jobs[id]; running || f.ctx == nil {
		return false
	}
	ctx, cancel := context.WithCancel(f.ctx)
	j := &job{cancel}
	f.jobs[id] = j
	go func() {
		defer f.finish(f.jobs, id, j)
		if err := fn(ctx); err != nil && ctx.Err() == nil {
			f.log().Warn("text index job failed", "job", name, "bucket", bucket, "err", err)
		}
	}()
	return true
}

func (f *Feeder) stopJobs(bucket string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, j := range f.jobs {
		if strings.HasSuffix(id, "\x00"+bucket) {
			j.cancel()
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
	settings, err := f.settings(ctx, bucket)
	if err != nil {
		return err
	}
	ikey, err := f.indexKey(ctx, bucket)
	if err != nil {
		return err
	}
	l := f.lock(bucket)
	for len(keys) > 0 {
		l.Lock()
		if err := ctx.Err(); err != nil {
			l.Unlock()
			return err // stopped while waiting: the index may be a new one
		}
		req := plugin.IndexRequest{Settings: settings, IndexKeys: keyOf(bucket, ikey)}
		size := 0
		for len(keys) > 0 && (size == 0 || size < batchBytes) {
			it, err := f.item(ctx, bucket, keys[0], ikey != nil)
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
	ikey, err := f.indexKey(ctx, bucket)
	if err != nil {
		return err
	}
	after := ""
	for {
		r, err := p.ListSkipped(ctx, plugin.ListSkippedRequest{Bucket: bucket, RetryOnly: true, After: after, Limit: 100, IndexKey: ikey})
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
	ikey, err := f.indexKey(ctx, bucket)
	if err != nil {
		return plugin.ListSkippedResponse{}, err
	}
	return p.ListSkipped(ctx, plugin.ListSkippedRequest{Bucket: bucket, Reason: reason, After: after, Limit: limit, IndexKey: ikey})
}

func (f *Feeder) startBackfill(bucket string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.backfills == nil {
		f.backfills = map[string]*job{}
	}
	if _, running := f.backfills[bucket]; running || f.ctx == nil {
		return
	}
	ctx, cancel := context.WithCancel(f.ctx)
	j := &job{cancel}
	f.backfills[bucket] = j
	go func() {
		defer f.finish(f.backfills, bucket, j)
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
	j := f.backfills[bucket]
	delete(f.backfills, bucket)
	f.mu.Unlock()
	if j != nil {
		j.cancel()
	}
}

// Backfill sends the objects of a bucket from where the plugin's cursor
// stands until the end of the listing.
func (f *Feeder) Backfill(ctx context.Context, bucket string) error {
	p := f.plugin()
	if p == nil {
		return ErrNoPlugin
	}
	ikey, err := f.indexKey(ctx, bucket)
	if err != nil {
		return err
	}
	sts, err := p.IndexStatus(ctx, plugin.IndexStatusRequest{Bucket: bucket, IndexKeys: keyOf(bucket, ikey)})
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
		settings, err := f.settings(ctx, bucket)
		if err != nil {
			return err
		}
		if ikey, err = f.indexKey(ctx, bucket); err != nil {
			return err
		}
		l := f.lock(bucket)
		l.Lock()
		if err := ctx.Err(); err != nil {
			// Stopped while waiting: the index may be a new one, whose
			// backfill must not go on from this cursor.
			l.Unlock()
			return err
		}
		req := plugin.IndexRequest{BackfillBucket: bucket, Settings: settings, IndexKeys: keyOf(bucket, ikey)}
		size := 0
		cut := false
		for _, oi := range page.Objects {
			if size > 0 && size+int(min(oi.Size, f.maxObject())) > batchBytes {
				cut = true
				break
			}
			it, err := f.item(ctx, bucket, oi.Key, ikey != nil)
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

// bundled reports whether a bundle matches key.
func bundled(bundles []storage.TextBundle, key string) bool {
	for _, b := range bundles {
		if search.Glob(b.Match, key) {
			return true
		}
	}
	return false
}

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

// Estimate walks a bucket's listing, with the bundles of its settings.
func (f *Feeder) Estimate(ctx context.Context, bucket string) (Estimate, error) {
	return f.EstimateWith(ctx, bucket, f.Bundles(ctx, bucket))
}

// Bundles returns the bundles of a bucket's settings.
func (f *Feeder) Bundles(ctx context.Context, bucket string) []storage.TextBundle {
	if cfg, err := f.Layer.GetBucketConfig(ctx, bucket); err == nil && cfg.TextIndex != nil {
		return cfg.TextIndex.Bundles
	}
	return nil
}

// EstimateWith walks a bucket's listing; an object a bundle matches counts
// whatever its type (a gzip bundle, say), and by its stored size.
func (f *Feeder) EstimateWith(ctx context.Context, bucket string, bundles []storage.TextBundle) (Estimate, error) {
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
			if oi.Size <= f.maxObject() && oi.Encryption == nil && (textLike(oi) || bundled(bundles, oi.Key)) {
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
	p := f.plugin()
	if p == nil {
		return ErrNoPlugin
	}
	if f.Duty != nil { // a cluster: the node holding the index must answer
		if _, err := p.IndexStatus(ctx, plugin.IndexStatusRequest{}); err != nil {
			if errors.Is(err, ErrNoPlugin) {
				return ErrNoPlugin
			}
			return fmt.Errorf("%w: %v", ErrUnavailable, err)
		}
	}
	if _, err := f.Layer.GetBucketConfig(ctx, bucket); err != nil {
		return err
	}
	_, err := f.indexKey(ctx, bucket)
	return err
}

// EnableOptions are the settings of Enable.
type EnableOptions struct {
	// SetBundles replaces the bucket's bundles with Bundles (otherwise a
	// bucket already enabled keeps its own, and a new one has none).
	SetBundles bool
	Bundles    []storage.TextBundle
}

// Limits of the bundle settings.
const (
	MaxBundles = 32
	maxAttrs   = 32
	maxName    = 256
)

var bundleFields = []string{"title", "heading", "description", "alt", "body"}

// ErrBadBundle reports invalid bundle settings.
type ErrBadBundle struct{ Msg string }

func (e *ErrBadBundle) Error() string { return e.Msg }

func badBundle(i int, format string, a ...any) error {
	return &ErrBadBundle{Msg: fmt.Sprintf("bundle %d: ", i+1) + fmt.Sprintf(format, a...)}
}

// ValidateBundles checks bundle settings.
func ValidateBundles(bs []storage.TextBundle) error {
	if len(bs) > MaxBundles {
		return &ErrBadBundle{Msg: fmt.Sprintf("at most %d bundles", MaxBundles)}
	}
	for i, b := range bs {
		switch {
		case b.Match == "":
			return badBundle(i, "match (a key pattern such as crawl/*.jsonl) is missing")
		case b.Key == "":
			return badBundle(i, "key (the member holding the document's key) is missing")
		case len(b.Fields) == 0:
			return badBundle(i, `fields (for example {"body": "text"}) are missing`)
		case len(b.Attrs) > maxAttrs:
			return badBundle(i, "at most %d attrs", maxAttrs)
		}
		names := append([]string{b.Match, b.Key, b.Group, b.Time}, b.Attrs...)
		for f, ms := range b.Fields {
			if !slices.Contains(bundleFields, f) {
				return badBundle(i, "unknown field %q (use %s)", f, strings.Join(bundleFields, ", "))
			}
			if len(ms) == 0 || len(ms) > maxAttrs {
				return badBundle(i, "field %q names no member, or more than %d", f, maxAttrs)
			}
			for _, m := range ms {
				if m == "" {
					return badBundle(i, "field %q names an empty member", f)
				}
			}
			names = append(names, ms...)
		}
		for _, n := range names {
			if len(n) > maxName {
				return badBundle(i, "a name is longer than %d bytes", maxName)
			}
		}
	}
	return nil
}

// Enable enables text search for a bucket and starts its backfill. A
// bucket already enabled keeps its index, unless its bundles change: the
// index is then dropped and built again.
func (f *Feeder) Enable(ctx context.Context, bucket string, o EnableOptions) error {
	if err := f.Check(ctx, bucket); err != nil {
		return err
	}
	if o.SetBundles {
		if err := ValidateBundles(o.Bundles); err != nil {
			return err
		}
	}
	cfg, err := f.Layer.GetBucketConfig(ctx, bucket)
	if err != nil {
		return err
	}
	if cfg.TextIndex != nil {
		if !o.SetBundles || bundlesEqual(cfg.TextIndex.Bundles, o.Bundles) {
			f.startBackfill(bucket)
			return nil
		}
		err := f.Layer.UpdateBucketConfig(ctx, bucket, func(c *storage.BucketConfig) error {
			if c.TextIndex == nil {
				c.TextIndex = &storage.BucketTextIndex{Since: time.Now().UTC()}
			}
			c.TextIndex.Bundles = o.Bundles
			return nil
		})
		if err != nil {
			return err
		}
		return f.Reindex(ctx, bucket, "")
	}
	// A leftover index (a bucket deleted and created again) starts over.
	if err := f.plugin().DropIndex(ctx, bucket); err != nil {
		return err
	}
	err = f.Layer.UpdateBucketConfig(ctx, bucket, func(c *storage.BucketConfig) error {
		c.TextIndex = &storage.BucketTextIndex{Since: time.Now().UTC(), Bundles: o.Bundles}
		return nil
	})
	if err != nil {
		return err
	}
	f.startBackfill(bucket)
	return nil
}

func bundlesEqual(a, b []storage.TextBundle) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y) || len(a) == 0 && len(b) == 0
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
	// Documents counts the documents indexed: one per object, and one per
	// line of a bundle.
	Documents int64 `json:"documents,omitempty"`
	// Bundles are the bucket's bundle settings.
	Bundles []storage.TextBundle `json:"bundles,omitempty"`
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
		var on []string
		for _, n := range names {
			if f.Enabled(n) {
				on = append(on, n)
			}
		}
		sts, err := p.IndexStatus(ctx, plugin.IndexStatusRequest{Bucket: bucket, IndexKeys: f.indexKeys(ctx, on)})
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
			st.Since, st.Bundles = cfg.TextIndex.Since, cfg.TextIndex.Bundles
		}
		if s, ok := byName[n]; ok && st.Enabled {
			st.Objects, st.Skipped, st.BackfillDone, st.DiskBytes = s.Objects, s.Skipped, s.BackfillDone, s.DiskBytes
			st.Retry, st.MergeNote, st.Documents = s.Retry, s.MergeNote, s.Documents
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
	var on []string
	for _, b := range buckets {
		if f.Enabled(b) {
			on = append(on, b)
		}
	}
	sts, err := p.IndexStatus(ctx, plugin.IndexStatusRequest{IndexKeys: f.indexKeys(ctx, on)})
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

// ErrNoCount reports a text search plugin without Count (older than
// Pinion's counts).
var ErrNoCount = errors.New("the text search plugin cannot count documents; update it")

// ErrUnavailable wraps a failing plugin.
var ErrUnavailable = errors.New("text search is unavailable")

var _ search.TextSource = (*Feeder)(nil)

func (f *Feeder) ask(ctx context.Context, req plugin.SearchTextRequest) (plugin.SearchTextResponse, error) {
	p := f.plugin()
	if p == nil {
		return plugin.SearchTextResponse{}, ErrNoPlugin
	}
	ikey, err := f.indexKey(ctx, req.Bucket)
	if err != nil {
		return plugin.SearchTextResponse{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	req.IndexKey = ikey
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
		m := search.TextMatch{Key: c.Key, ETag: c.ETag, Fields: c.Fields, Rank: c.Rank, Boundary: c.Boundary, Modified: c.ModifiedUnixNano,
			Snippets: snippets(c.Snippets), DocumentsMatched: c.DocumentsMatched}
		for _, d := range c.Documents {
			doc := search.Document{Key: d.Key, Group: d.Group, Line: d.Line, Fields: d.Fields, Snippets: snippets(d.Snippets)}
			if d.TimeUnixNano != 0 {
				doc.Time = time.Unix(0, d.TimeUnixNano).UTC()
			}
			if d.Attrs != "" && json.Valid([]byte(d.Attrs)) {
				doc.Attrs = json.RawMessage(d.Attrs)
			}
			m.Documents = append(m.Documents, doc)
		}
		out[i] = m
	}
	return out
}

func snippets(sns []plugin.Snippet) []search.Snippet {
	var out []search.Snippet
	for _, sn := range sns {
		parts := make([]search.SnippetPart, len(sn.Parts))
		for k, p := range sn.Parts {
			parts[k] = search.SnippetPart{Text: p.Text, Hit: p.Hit}
		}
		out = append(out, search.Snippet{Field: sn.Field, Parts: parts})
	}
	return out
}

func request(q search.TextQuery) plugin.SearchTextRequest {
	r := plugin.SearchTextRequest{Bucket: q.Bucket, Term: q.Term, After: q.After, Offset: q.Offset, Limit: q.Limit,
		Keys: q.Keys, Snippets: q.Snippets, Verify: true,
		PerObject: q.Bundle.PerObject, PerGroup: q.Bundle.PerGroup, Dedupe: q.Bundle.Dedupe}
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

// CountQuery asks for the number of documents of a bucket.
type CountQuery struct {
	Bucket string
	// Term, when set, counts the documents holding it; Verify checks each
	// against its text (slower; otherwise N-grams alone decide).
	Term     string
	Verify   bool
	From, To time.Time // documents with From <= time < To (zero: open)
	By       []string  // "day" and/or "group"
	TZ       string    // the time zone of days (IANA; "" is UTC)
	Limit    int
	Dedupe   bool // count a document key once in each row
}

// CountRow is one row of a count.
type CountRow struct {
	Day   string `json:"day,omitempty"`
	Group string `json:"group,omitempty"`
	Count int64  `json:"count"`
}

// Count counts a bucket's documents (bundle documents, and one per other
// object), split by day and group, the largest counts first.
func (f *Feeder) Count(ctx context.Context, q CountQuery) ([]CountRow, bool, error) {
	p := f.plugin()
	if p == nil {
		return nil, false, ErrNoPlugin
	}
	if !f.Enabled(q.Bucket) {
		return nil, false, ErrNotEnabled
	}
	ikey, err := f.indexKey(ctx, q.Bucket)
	if err != nil {
		return nil, false, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	req := plugin.CountRequest{Bucket: q.Bucket, Term: q.Term, Verify: q.Verify, By: q.By, TZ: q.TZ, Limit: q.Limit, Dedupe: q.Dedupe, IndexKey: ikey}
	if !q.From.IsZero() {
		req.FromUnixNano = q.From.UnixNano()
	}
	if !q.To.IsZero() {
		req.ToUnixNano = q.To.UnixNano()
	}
	r, err := p.Count(ctx, req)
	if errors.Is(err, plugin.ErrNotProvided) {
		return nil, false, ErrNoCount
	}
	if err != nil {
		return nil, false, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if r.Error != "" {
		return nil, false, &TermError{Msg: r.Error, Hint: r.Hint}
	}
	rows := make([]CountRow, len(r.Rows))
	for i, row := range r.Rows {
		rows[i] = CountRow{Day: row.Day, Group: row.Group, Count: row.Count}
	}
	return rows, r.Truncated, nil
}

// Available reports whether the text search plugin is loaded.
func (f *Feeder) Available() bool { return f.plugin() != nil }
