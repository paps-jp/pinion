// SPDX-License-Identifier: MIT OR Apache-2.0

package overlay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/metrics"
)

// The conversion moves a MinIO deployment served in place into the Pinion
// set, key by key: each key is copied up unchanged (all versions, IDs,
// dates, ETags, metadata, Object Lock), then, after a delay that lets
// in-flight reads of the MinIO files finish, MinIO's files of that key are
// deleted. Progress is saved, so a restart continues where it stopped. Once
// a bucket's MinIO directory holds no key any more the bucket is done; when
// all are, the server can run without --minio-takeover.
//
// MinIO can no longer be started on its data once the conversion begins.

// ConvertOptions controls a conversion.
type ConvertOptions struct {
	// Rate limits the keys converted per second (0 = no limit).
	Rate float64 `json:"rate"`
	// Workers is the number of keys converted at the same time.
	Workers int `json:"workers"`
}

// ConvertBucket is the progress of one bucket.
type ConvertBucket struct {
	After string `json:"after,omitempty"` // keys up to here were handled in the current pass
	Pass  int    `json:"pass"`
	Done  bool   `json:"done,omitempty"`
	// Recheck asks for one more full pass: the current pass was interrupted
	// (pause, restart), and the MinIO files of keys before After whose
	// delayed removal was pending then were left behind.
	Recheck   bool     `json:"recheck,omitempty"`
	Converted int64    `json:"converted"`          // keys copied into the Pinion set
	Bytes     int64    `json:"bytes"`              // their size (all versions)
	Removed   int64    `json:"removed"`            // keys whose MinIO files were deleted
	Failed    int64    `json:"failed"`             // keys that could not be converted (left in MinIO)
	FailedIn  int64    `json:"failedInLastPass"`   // failures of the last full pass
	Examples  []string `json:"failures,omitempty"` // a few failed keys with the reason
}

// ConvertStatus is the saved state of the conversion
// (.pinion.sys/convert.json in the Pinion data directory).
type ConvertStatus struct {
	Enabled bool                      `json:"enabled"`
	Options ConvertOptions            `json:"options"`
	Buckets map[string]*ConvertBucket `json:"buckets"`
	Started time.Time                 `json:"started,omitzero"`
	Updated time.Time                 `json:"updated,omitzero"`
	// Not saved:
	Running   bool    `json:"running"`
	Paused    string  `json:"paused,omitempty"` // why the conversion waits (low disk space, ...)
	KeysPerS  float64 `json:"keysPerSecond"`
	LastError string  `json:"lastError,omitempty"`
}

// removeDelay is how long MinIO's files of a converted key stay, so reads
// that opened them before the conversion can finish (a variable for tests).
var removeDelay = 30 * time.Second

// MinFreeRatio is the free disk space below which the conversion waits (a
// variable so that tests do not depend on the machine's disk).
var MinFreeRatio = 0.05

const (
	convertBatch   = 500
	maxFailExample = 20
)

type converter struct {
	s    *Set
	path string

	mu     sync.Mutex
	st     ConvertStatus
	cancel context.CancelFunc
	done   chan struct{}
	saved  time.Time
	recent []time.Time // completion times of the last keys (rate display)

	removals chan removal
	pending  int       // queued removals not done yet (mu)
	next     time.Time // rate limiter
}

type removal struct {
	bucket, key string
	at          time.Time
}

func newConverter(s *Set) (*converter, error) {
	c := &converter{s: s, path: filepath.Join(s.upper.Root(), ".pinion.sys", "convert.json")}
	raw, err := os.ReadFile(c.path)
	switch {
	case err == nil:
		if err := json.Unmarshal(raw, &c.st); err != nil {
			return nil, fmt.Errorf("%s: %w", c.path, err)
		}
	case errors.Is(err, os.ErrNotExist):
	default:
		return nil, err
	}
	if c.st.Buckets == nil {
		c.st.Buckets = map[string]*ConvertBucket{}
	}
	return c, nil
}

// rateIdle is how long after the last key the rate display drops to 0.
const rateIdle = 10 * time.Second

// rateLocked returns the keys per second over the last keys, or 0 when
// no key finished within rateIdle.
func (c *converter) rateLocked(now time.Time) float64 {
	n := len(c.recent)
	if n < 2 || now.Sub(c.recent[n-1]) > rateIdle {
		return 0
	}
	if d := c.recent[n-1].Sub(c.recent[0]).Seconds(); d > 0 {
		return float64(n-1) / d
	}
	return 0
}

func (c *converter) saveLocked() error {
	c.st.Updated = time.Now().UTC()
	c.st.KeysPerS = c.rateLocked(time.Now())
	raw, err := json.MarshalIndent(c.st, "", "  ")
	if err != nil {
		return err
	}
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o644); err != nil {
		return err
	}
	c.saved = time.Now()
	return os.Rename(tmp, c.path)
}

// ConvertStatus returns the progress of the conversion.
func (s *Set) ConvertStatus() ConvertStatus {
	c := s.conv
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.st
	st.Buckets = map[string]*ConvertBucket{}
	for k, v := range c.st.Buckets {
		b := *v
		st.Buckets[k] = &b
	}
	st.KeysPerS = c.rateLocked(time.Now())
	return st
}

// StartConvert starts (or resumes, with new options) the conversion. It
// refuses while the MinIO data is read-only.
func (s *Set) StartConvert(o ConvertOptions) error {
	if err := s.lower.Writable(); err != nil {
		return fmt.Errorf("the MinIO data is read-only (%v): mount it writable to convert it", err)
	}
	if o.Workers <= 0 {
		o.Workers = 4
	}
	c := s.conv
	c.mu.Lock()
	c.st.Enabled, c.st.Options = true, o
	if c.st.Started.IsZero() {
		c.st.Started = time.Now().UTC()
	}
	err := c.saveLocked()
	running := c.cancel != nil
	c.mu.Unlock()
	if err != nil {
		return err
	}
	if !running {
		s.resumeConvert(context.Background())
	}
	return nil
}

// PauseConvert stops the conversion; it can be started again.
func (s *Set) PauseConvert() error {
	c := s.conv
	c.mu.Lock()
	c.st.Enabled = false
	err := c.saveLocked()
	cancel, done := c.cancel, c.done
	c.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
	return err
}

// resumeConvert starts the conversion goroutine if it is enabled.
func (s *Set) resumeConvert(ctx context.Context) {
	c := s.conv
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.st.Enabled || c.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	c.cancel, c.done = cancel, make(chan struct{})
	c.st.Running, c.st.Paused, c.st.LastError = true, "", ""
	c.removals = make(chan removal, 100000)
	go c.run(ctx)
}

func (c *converter) run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); c.remover(ctx) }()
	err := c.convertAll(ctx)
	close(c.removals)
	wg.Wait()
	c.mu.Lock()
	if err != nil && !errors.Is(err, context.Canceled) {
		c.st.LastError = err.Error()
	}
	c.st.Running = false
	c.saveLocked()
	done := c.done
	c.cancel, c.done = nil, nil
	c.mu.Unlock()
	close(done)
}

// remover deletes MinIO's files of converted keys after removeDelay. On
// shutdown the pending ones are left: their keys are in the Pinion set, so
// the MinIO files are hidden, and a later pass deletes them (an interrupted
// pass is always followed by a full one, see ConvertBucket.Recheck).
func (c *converter) remover(ctx context.Context) {
	for r := range c.removals {
		if d := time.Until(r.at); d > 0 {
			select {
			case <-time.After(d):
			case <-ctx.Done():
				n := 1
				for range c.removals {
					n++
				}
				c.mu.Lock()
				c.pending -= n
				c.mu.Unlock()
				return
			}
		}
		err := c.s.lower.RemoveKey(r.bucket, r.key)
		c.mu.Lock()
		c.pending--
		if b := c.st.Buckets[r.bucket]; b != nil {
			if err != nil {
				c.st.LastError = fmt.Sprintf("remove the MinIO files of %s/%s: %v", r.bucket, r.key, err)
			} else {
				b.Removed++
			}
		}
		c.mu.Unlock()
	}
}

func (c *converter) convertAll(ctx context.Context) error {
	names, err := c.s.lower.Buckets()
	if err != nil {
		return err
	}
	sort.Strings(names)
	for _, name := range names {
		if !c.s.lowerActive(name) {
			continue
		}
		c.mu.Lock()
		b := c.st.Buckets[name]
		if b == nil {
			b = &ConvertBucket{Pass: 1}
			c.st.Buckets[name] = b
		}
		done := b.Done
		c.mu.Unlock()
		if done {
			continue
		}
		if err := c.convertBucket(ctx, name, b); err != nil {
			return err
		}
	}
	return nil
}

// convertBucket runs passes over a bucket's MinIO keys until a pass finds
// nothing it can still move.
func (c *converter) convertBucket(ctx context.Context, bucket string, b *ConvertBucket) error {
	c.mu.Lock()
	if b.After != "" {
		b.Recheck = true // resuming an interrupted pass
	}
	c.mu.Unlock()
	for {
		c.mu.Lock()
		after := b.After
		c.mu.Unlock()
		moved := false
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := c.waitForSpace(ctx); err != nil {
				return err
			}
			var keys []string
			if err := c.s.lower.WalkKeys(bucket, "", after, func(k string) bool {
				keys = append(keys, k)
				return len(keys) < convertBatch
			}); err != nil {
				return err
			}
			if len(keys) == 0 {
				break
			}
			if c.convertKeys(ctx, bucket, b, keys) {
				moved = true
			}
			if err := ctx.Err(); err != nil {
				return err // the batch may be incomplete: do not move the mark past it
			}
			after = keys[len(keys)-1]
			c.mu.Lock()
			b.After = after
			if time.Since(c.saved) > 5*time.Second {
				c.saveLocked()
			}
			c.mu.Unlock()
		}
		// The end of a pass: once the queued removals are done, the next
		// pass sees only what is left (failures and failed removals). A
		// whole pass that moved nothing ends the bucket.
		for {
			c.mu.Lock()
			n := c.pending
			c.mu.Unlock()
			if n <= 0 {
				break
			}
			select {
			case <-time.After(100 * time.Millisecond):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		c.mu.Lock()
		b.Done = !moved && !b.Recheck
		b.Recheck = false
		b.After, b.Pass = "", b.Pass+1
		b.FailedIn = 0
		c.saveLocked()
		finished := b.Done
		c.mu.Unlock()
		if finished {
			return nil
		}
	}
}

// convertKeys converts a batch with the configured workers; it reports
// whether any key was moved (copied or found already copied).
func (c *converter) convertKeys(ctx context.Context, bucket string, b *ConvertBucket, keys []string) bool {
	c.mu.Lock()
	workers := max(c.st.Options.Workers, 1)
	c.mu.Unlock()
	work := make(chan string)
	var wg sync.WaitGroup
	var movedMu sync.Mutex
	moved := false
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for k := range work {
				if c.convertKey(ctx, bucket, b, k) {
					movedMu.Lock()
					moved = true
					movedMu.Unlock()
				}
			}
		}()
	}
	for _, k := range keys {
		if c.limit(ctx) != nil {
			break
		}
		select {
		case work <- k:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
	}
	close(work)
	wg.Wait()
	return moved
}

func (c *converter) convertKey(ctx context.Context, bucket string, b *ConvertBucket, key string) bool {
	had, err := c.s.upper.HasKey(bucket, key)
	var size int64
	if err == nil && !had {
		if vs, verr := c.s.lower.Versions(bucket, key); verr == nil {
			for _, v := range vs {
				size += v.Size
			}
		}
		err = c.s.ensureUpper(ctx, bucket, key, false)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	c.recent = append(c.recent, now)
	if len(c.recent) > 200 {
		c.recent = c.recent[len(c.recent)-200:]
	}
	if err != nil {
		b.Failed++
		b.FailedIn++
		if len(b.Examples) < maxFailExample {
			b.Examples = append(b.Examples, fmt.Sprintf("%s: %v", key, err))
		}
		return false
	}
	if !had {
		b.Converted++
		b.Bytes += size
	}
	select {
	case c.removals <- removal{bucket: bucket, key: key, at: now.Add(removeDelay)}:
		c.pending++
	default: // the queue is full: the next pass deletes it
	}
	return true
}

// limit waits for the rate limiter.
func (c *converter) limit(ctx context.Context) error {
	c.mu.Lock()
	rate := c.st.Options.Rate
	var wait time.Duration
	if rate > 0 {
		now := time.Now()
		if c.next.Before(now) {
			c.next = now
		}
		wait = c.next.Sub(now)
		c.next = c.next.Add(time.Duration(float64(time.Second) / rate))
	}
	c.mu.Unlock()
	if wait <= 0 {
		return nil
	}
	select {
	case <-time.After(wait):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// waitForSpace pauses while the Pinion data directory's file system has
// less than MinFreeRatio free.
func (c *converter) waitForSpace(ctx context.Context) error {
	for {
		total, free, err := metrics.DiskUsage(c.s.upper.Root())
		if err != nil || total == 0 || float64(free)/float64(total) >= MinFreeRatio {
			c.mu.Lock()
			c.st.Paused = ""
			c.mu.Unlock()
			return nil
		}
		c.mu.Lock()
		c.st.Paused = fmt.Sprintf("low disk space: %.1f%% free (below %.0f%%)", 100*float64(free)/float64(total), 100*MinFreeRatio)
		c.mu.Unlock()
		select {
		case <-time.After(time.Minute):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
