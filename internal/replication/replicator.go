// SPDX-License-Identifier: MIT OR Apache-2.0

package replication

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/paps-jp/pinion/internal/client"
	"github.com/paps-jp/pinion/internal/ext"
	"github.com/paps-jp/pinion/internal/storage"
)

// TargetStore persists the replication targets.
type TargetStore interface {
	Targets() ([]Target, error)
	SaveTargets([]Target) error
}

// Options configures a Replicator.
type Options struct {
	Layer   *storage.ClusterLayer
	Targets TargetStore
	// Dir holds the persistent queue (one directory per target and shard).
	Dir string
	// Open returns the plaintext of an object version (decrypting SSE-S3 and
	// SSE-KMS objects).
	Open func(ctx context.Context, bucket, key, versionID string) (io.ReadCloser, storage.ObjectInfo, error)
	Log  *slog.Logger
	// Backoff is the first retry delay (default 1s, doubling up to 5m).
	Backoff time.Duration
	// Shards is the number of ordered queues per target, each with one
	// sender (default 16, at most 256). The versions of a key always go to
	// the same queue, so they arrive in order.
	Shards int
	// QueueLimit is the most tasks kept queued per target (default
	// 1,000,000). Beyond it new versions are not queued: they stay PENDING
	// and a resync replicates them later.
	QueueLimit int
	// ListContext, when set, wraps the context a resync lists keys with. A
	// MinIO takeover sets it so a resync looks only at the keys Pinion
	// holds (overlay.UpperOnly).
	ListContext func(context.Context) context.Context
}

// Defaults and bounds of the queue layout.
const (
	DefaultShards     = 16
	MaxShards         = 256
	DefaultQueueLimit = 1_000_000
	legacyShards      = 4 // queues written before the layout file existed
	layoutFile        = "shards"
	targetsTTL        = 2 * time.Second
)

// Task is one queued replication.
type Task struct {
	Target    string    `json:"target"`
	Bucket    string    `json:"bucket"`
	Key       string    `json:"key"`
	VersionID string    `json:"versionId,omitempty"`
	Op        string    `json:"op"` // put or delete-marker
	DestBkt   string    `json:"destBucket"`
	Queued    time.Time `json:"queued"`
	Attempts  int       `json:"attempts,omitempty"`
	Next      time.Time `json:"next,omitzero"`
	LastError string    `json:"lastError,omitempty"`
}

// TargetStatus reports a target's replication progress.
type TargetStatus struct {
	Target
	Queued        int       `json:"queued"`
	Completed     int64     `json:"completed"`
	Failed        int64     `json:"failed"` // failed attempts
	LastError     string    `json:"lastError,omitempty"`
	LastErrorTime time.Time `json:"lastErrorTime,omitzero"`
	// OldestSeconds is the age of the oldest queued task (replication lag).
	OldestSeconds float64 `json:"oldestSeconds"`
	// Deferred counts new versions left PENDING because the queue was full.
	Deferred int64 `json:"deferred"`
	// Workers is the number of senders of the target.
	Workers int `json:"workers"`
	// AvgOpenMs, AvgSendMs and AvgMarkMs are the mean times per replicated
	// version since the server started: opening the source, sending it to
	// the target, and recording COMPLETED on the source.
	AvgOpenMs float64 `json:"avgOpenMs"`
	AvgSendMs float64 `json:"avgSendMs"`
	AvgMarkMs float64 `json:"avgMarkMs"`
	// Retrying counts the queued tasks set aside after a failure: the
	// versions that failed and the later versions of their keys.
	Retrying int `json:"retrying"`
}

type counters struct {
	completed, failed, deferred atomic.Int64
	// retrying is the number of tasks the senders have set aside.
	retrying atomic.Int64
	// timed versions and the time spent on them (see TargetStatus).
	timed, openNs, sendNs, markNs atomic.Int64
	// queued is the number of task files of the target; it is counted from
	// the disk by prepare and kept current by enqueue and the workers.
	queued    atomic.Int64
	ready     atomic.Bool
	prep      sync.Mutex
	mu        sync.Mutex
	lastErr   string
	lastErrAt time.Time
	lastFull  time.Time
	// heads holds the queue time of the task each shard is working on.
	heads map[int]time.Time
}

type cachedClient struct {
	t Target
	c *client.Client
}

// Replicator replicates object versions to targets.
type Replicator struct {
	o       Options
	mu      sync.Mutex
	stats   map[string]*counters
	wake    map[string]chan struct{} // per target/shard
	running map[string]bool
	ctx     context.Context
	// clients keeps one S3 client per target so connections are reused.
	clients map[string]cachedClient
	// cached targets (the store decrypts a file on every read).
	tgts   []Target
	tgtsAt time.Time
	// resyncs holds the resync of each bucket (see resync.go).
	resyncs map[string]*resyncJob
}

// New returns a replicator.
func New(o Options) *Replicator {
	if o.Backoff <= 0 {
		o.Backoff = time.Second
	}
	if o.Shards <= 0 {
		o.Shards = DefaultShards
	}
	if o.Shards > MaxShards {
		o.Shards = MaxShards
	}
	if o.QueueLimit <= 0 {
		o.QueueLimit = DefaultQueueLimit
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	return &Replicator{o: o, stats: map[string]*counters{}, wake: map[string]chan struct{}{}, running: map[string]bool{},
		clients: map[string]cachedClient{}, resyncs: map[string]*resyncJob{}}
}

func (r *Replicator) counters(id string) *counters {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.stats[id]
	if !ok {
		c = &counters{heads: map[int]time.Time{}}
		r.stats[id] = c
	}
	return c
}

// targets returns the targets, read from the store at most every
// targetsTTL (other nodes of a cluster may change them).
func (r *Replicator) targets() []Target {
	r.mu.Lock()
	if !r.tgtsAt.IsZero() && time.Since(r.tgtsAt) < targetsTTL {
		ts := r.tgts
		r.mu.Unlock()
		return ts
	}
	r.mu.Unlock()
	ts, err := r.o.Targets.Targets()
	if err != nil {
		return nil
	}
	r.mu.Lock()
	r.tgts, r.tgtsAt = ts, time.Now()
	r.mu.Unlock()
	return ts
}

func (r *Replicator) forgetTargets() {
	r.mu.Lock()
	r.tgtsAt = time.Time{}
	r.mu.Unlock()
}

func (r *Replicator) target(id string) (Target, bool) {
	for _, t := range r.targets() {
		if t.ID == id {
			return t, true
		}
	}
	return Target{}, false
}

// client returns the S3 client of a target, built once and reused until
// the target changes.
func (r *Replicator) client(t Target) (*client.Client, error) {
	t.Created = time.Time{}
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.clients[t.ID]; ok {
		if c.t == t {
			return c.c, nil
		}
		c.c.HTTP.CloseIdleConnections()
	}
	cl, err := Client(t)
	if err != nil {
		return nil, err
	}
	r.clients[t.ID] = cachedClient{t: t, c: cl}
	return cl, nil
}

// Client returns an S3 client for a target.
func Client(t Target) (*client.Client, error) {
	c, err := client.New(t.Endpoint, t.AccessKey, t.SecretKey, t.Region)
	if err != nil {
		return nil, err
	}
	if t.FP != "" {
		c.SetTLSPin(t.FP)
		return c, nil
	}
	if err := c.SetTLSPEM([]byte(t.CA), t.Insecure); err != nil {
		return nil, err
	}
	return c, nil
}

// Config returns the replication configuration of a bucket (nil if none).
func (r *Replicator) Config(ctx context.Context, bucket string) (*Config, error) {
	cfg, err := r.o.Layer.GetBucketConfig(ctx, bucket)
	if err != nil || len(cfg.Replication) == 0 {
		return nil, err
	}
	return Parse(cfg.Replication, nil)
}

// Wants reports whether a new version of key should be replicated (the
// S3 layer marks it PENDING).
func (r *Replicator) Wants(ctx context.Context, bucket, key string, tags map[string]string) bool {
	c, err := r.Config(ctx, bucket)
	return err == nil && c != nil && c.Match(key, tags) != nil
}

// ---------------------------------------------------------------- queue

// The queue of a target is a directory per shard holding one JSON file per
// task, named by its queue time. A "shards" file records how many shards
// the directory was written for.

func (r *Replicator) shard(key string) int {
	h := fnv.New32a()
	h.Write([]byte(key))
	return int(h.Sum32() % uint32(r.o.Shards))
}

func (r *Replicator) queueDir(target string, shard int) string {
	return filepath.Join(r.o.Dir, target, fmt.Sprintf("%02d", shard))
}

// prepare makes the queue of a target ready for this process: it moves the
// tasks to their shard when the number of shards changed (so the versions of
// a key stay in one queue, in order) and counts them. It runs once per
// target, before any worker of the target starts.
func (r *Replicator) prepare(target string) *counters {
	c := r.counters(target)
	if c.ready.Load() {
		return c
	}
	c.prep.Lock()
	defer c.prep.Unlock()
	if c.ready.Load() {
		return c
	}
	dir := filepath.Join(r.o.Dir, target)
	n, err := r.relayout(dir)
	if err != nil {
		r.o.Log.Error("could not prepare the replication queue", "target", target, "err", err)
	}
	c.queued.Store(int64(n))
	c.ready.Store(true)
	return c
}

// relayout returns the number of queued tasks under dir after moving every
// task to the shard its key belongs to with the current number of shards.
func (r *Replicator) relayout(dir string) (int, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, err
	}
	was, recorded := legacyShards, false
	if raw, err := os.ReadFile(filepath.Join(dir, layoutFile)); err == nil {
		was, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
		recorded = true
	}
	subs, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	n, moved := 0, 0
	for _, sub := range subs {
		if !sub.IsDir() {
			continue
		}
		sdir := filepath.Join(dir, sub.Name())
		ents, err := os.ReadDir(sdir)
		if err != nil {
			return n, err
		}
		for _, e := range ents {
			path := filepath.Join(sdir, e.Name())
			if !strings.HasSuffix(e.Name(), ".json") {
				os.Remove(path) // an unfinished write
				continue
			}
			n++
			if was == r.o.Shards {
				continue
			}
			var t Task
			if raw, err := os.ReadFile(path); err != nil || json.Unmarshal(raw, &t) != nil {
				continue // the worker removes it
			}
			want := r.queueDir(t.Target, r.shard(t.Key))
			if filepath.Clean(want) == filepath.Clean(sdir) {
				continue
			}
			if err := os.MkdirAll(want, 0o700); err != nil {
				return n, err
			}
			if err := os.Rename(path, filepath.Join(want, e.Name())); err != nil {
				return n, err
			}
			moved++
		}
	}
	if moved > 0 {
		r.o.Log.Info("replication queue moved to the new number of senders", "dir", dir, "from", was, "to", r.o.Shards, "tasks", moved)
	}
	if was != r.o.Shards || !recorded {
		return n, os.WriteFile(filepath.Join(dir, layoutFile), []byte(strconv.Itoa(r.o.Shards)+"\n"), 0o600)
	}
	return n, nil
}

func (r *Replicator) enqueue(t Task) error {
	c := r.prepare(t.Target)
	t.Queued = time.Now().UTC()
	dir := r.queueDir(t.Target, r.shard(t.Key))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var b [6]byte
	rand.Read(b[:])
	name := fmt.Sprintf("%020d-%s.json", time.Now().UnixNano(), hex.EncodeToString(b[:]))
	raw, _ := json.Marshal(t)
	if err := os.WriteFile(filepath.Join(dir, name+".tmp"), raw, 0o600); err != nil {
		return err
	}
	if err := os.Rename(filepath.Join(dir, name+".tmp"), filepath.Join(dir, name)); err != nil {
		return err
	}
	c.queued.Add(1)
	r.kick(t.Target, r.shard(t.Key))
	return nil
}

func (r *Replicator) wakeChan(target string, shard int) chan struct{} {
	k := fmt.Sprintf("%s/%d", target, shard)
	r.mu.Lock()
	defer r.mu.Unlock()
	c, ok := r.wake[k]
	if !ok {
		c = make(chan struct{}, 1)
		r.wake[k] = c
	}
	if r.ctx != nil && !r.running[k] {
		r.running[k] = true
		go r.worker(r.ctx, target, shard, c)
	}
	return c
}

func (r *Replicator) kick(target string, shard int) {
	select {
	case r.wakeChan(target, shard) <- struct{}{}:
	default:
	}
}

func listTasks(dir string) []string {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".json") {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	sort.Strings(out)
	return out
}

// Start runs the queue workers until ctx is done.
func (r *Replicator) Start(ctx context.Context) {
	r.mu.Lock()
	r.ctx = ctx
	r.mu.Unlock()
	ents, _ := os.ReadDir(r.o.Dir)
	for _, e := range ents {
		if e.IsDir() && ValidID(e.Name()) { // not the directory of the resyncs
			r.prepare(e.Name())
			for s := 0; s < r.o.Shards; s++ {
				r.kick(e.Name(), s)
			}
		}
	}
	r.resumeResyncs()
}

func (c *counters) setHead(shard int, at time.Time) {
	c.mu.Lock()
	if at.IsZero() {
		delete(c.heads, shard)
	} else {
		c.heads[shard] = at
	}
	c.mu.Unlock()
}

// Limits of what a sender sets aside.
const (
	// maxParked is the most tasks one sender keeps aside for a retry. With
	// that many it waits for one of them instead of taking new work.
	maxParked = 1000
	// downStreak is the number of new tasks that failed in a row, with no
	// success between them, after which a sender takes the target for
	// unreachable. It then tries one task at a time, with a growing pause,
	// until one succeeds. Retries of a task that failed before do not count:
	// a version that can never be sent says nothing about the target.
	downStreak = 5
)

// parkedTask is a task set aside for a retry.
type parkedTask struct {
	path   string
	queued time.Time
}

// sender works through one queue of a target. A version that fails is set
// aside and tried again later, so it does not hold back the versions of
// other keys. The later versions of its own key wait behind it: the versions
// of a key always arrive in order.
type sender struct {
	r     *Replicator
	c     *counters
	shard int
	dir   string
	// batch is the part of the queue read from the directory and not yet
	// looked at, in order. The directory is read again only when it is used
	// up: reading it for every task made a long queue slower the longer it
	// got.
	batch []string
	// held maps a key to its tasks that are set aside, oldest first. The
	// first one failed (or is the next to try); the others arrived behind it.
	held    map[string][]parkedTask
	retryAt map[string]time.Time
	parked  map[string]bool // the paths in held
	// unreadable holds task files that could not be read (another process
	// held them: an antivirus scanner on Windows) until their next try.
	unreadable map[string]time.Time
	oldest     time.Time // the oldest queue time in held (zero: none)
	// streak counts the new tasks that failed since the last success. With
	// downStreak of them the target is taken for unreachable: probes counts
	// the tries since then and probeAt is the time of the next one.
	streak  int
	probes  int
	probeAt time.Time
}

func taskKey(t Task) string { return t.Bucket + "\x00" + t.Key }

func (r *Replicator) worker(ctx context.Context, target string, shard int, wake chan struct{}) {
	s := &sender{r: r, c: r.prepare(target), shard: shard, dir: r.queueDir(target, shard),
		held: map[string][]parkedTask{}, retryAt: map[string]time.Time{}, parked: map[string]bool{}, unreadable: map[string]time.Time{}}
	for {
		wait, again := s.step(ctx)
		if ctx.Err() != nil {
			return
		}
		if again {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-time.After(wait):
		}
	}
}

// step does one piece of work. again is false when there is nothing to do
// for wait (or until the sender is woken).
func (s *sender) step(ctx context.Context) (wait time.Duration, again bool) {
	now := time.Now()
	key, at, held := s.earliest()
	if s.streak >= downStreak {
		// The target looks unreachable. Sending the whole queue would fail
		// the same way and mark every version FAILED, so one task at a time
		// probes it: a new one if there is one (the tasks set aside may all
		// be versions that can never be sent), else one that failed.
		if d := s.probeAt.Sub(now); d > 0 {
			return d, false
		}
		if len(s.parked) < maxParked {
			if path, ok := s.next(); ok {
				s.take(ctx, path)
				return 0, true
			}
		}
		if held {
			s.retry(ctx, key)
			return 0, true
		}
		s.streak, s.probes = 0, 0 // nothing left to probe with
		return 0, true
	}
	if held && !at.After(now) {
		s.retry(ctx, key)
		return 0, true
	}
	if len(s.parked) < maxParked {
		if path, ok := s.next(); ok {
			s.take(ctx, path)
			return 0, true
		}
	}
	s.c.setHead(s.shard, s.oldest)
	wait = time.Minute
	if d := at.Sub(now); held && d < wait {
		wait = d
	}
	return wait, false
}

// next returns the next task of the queue that is not set aside.
func (s *sender) next() (string, bool) {
	if len(s.batch) == 0 {
		now := time.Now()
		for _, p := range listTasks(s.dir) {
			if until, ok := s.unreadable[p]; ok && now.Before(until) {
				continue
			}
			if !s.parked[p] {
				s.batch = append(s.batch, p)
			}
		}
		if len(s.batch) == 0 {
			s.batch = nil
			return "", false
		}
	}
	p := s.batch[0]
	s.batch = s.batch[1:]
	return p, true
}

// load reads a task. ok is false when its file is gone (removed with its
// target), cannot be read now (it stays and is tried again later: removing
// it lost the version), or holds no task (it is removed).
func (s *sender) load(path string) (t Task, ok bool) {
	var raw []byte
	var err error
	for try := 0; ; try++ {
		if raw, err = os.ReadFile(path); err == nil || errors.Is(err, fs.ErrNotExist) || try == 4 {
			break
		}
		time.Sleep(time.Duration(try+1) * 20 * time.Millisecond)
	}
	if errors.Is(err, fs.ErrNotExist) {
		delete(s.unreadable, path)
		return t, false
	}
	if err != nil {
		s.r.o.Log.Warn("cannot read a replication task; trying again later", "file", path, "err", err)
		s.unreadable[path] = time.Now().Add(30 * time.Second)
		return t, false
	}
	delete(s.unreadable, path)
	if err := json.Unmarshal(raw, &t); err != nil {
		s.r.o.Log.Warn("removing a replication task that cannot be decoded", "file", path, "err", err)
		if os.Remove(path) == nil {
			s.c.queued.Add(-1)
		}
		return t, false
	}
	return t, true
}

// take handles a task that comes up in the queue.
func (s *sender) take(ctx context.Context, path string) {
	t, ok := s.load(path)
	if !ok {
		return
	}
	key := taskKey(t)
	p := parkedTask{path: path, queued: t.Queued}
	if _, held := s.held[key]; held {
		s.park(key, p, time.Time{}) // behind the earlier versions of its key
		return
	}
	if t.Next.After(time.Now()) {
		s.park(key, p, t.Next) // it failed before a restart
		return
	}
	head := t.Queued
	if !s.oldest.IsZero() && s.oldest.Before(head) {
		head = s.oldest
	}
	s.c.setHead(s.shard, head)
	if !s.send(ctx, path, &t) && ctx.Err() == nil {
		s.park(key, p, t.Next)
		if s.streak++; s.streak == downStreak {
			s.r.o.Log.Warn("replication target looks unreachable; trying one version at a time", "target", t.Target, "failedInARow", s.streak)
		}
		s.probed()
	}
}

// probed sets the time of the next try after a failure while the target is
// taken for unreachable.
func (s *sender) probed() {
	if s.streak >= downStreak {
		s.probeAt = time.Now().Add(s.r.backoff(s.probes))
		s.probes++
	}
}

// retry tries the first task set aside for key again.
func (s *sender) retry(ctx context.Context, key string) {
	p := s.held[key][0]
	t, ok := s.load(p.path)
	if !ok {
		s.unpark(key)
		return
	}
	if s.send(ctx, p.path, &t) {
		s.unpark(key)
		if _, more := s.held[key]; more {
			s.retryAt[key] = time.Time{} // the versions behind it go next
		}
		return
	}
	if ctx.Err() == nil {
		s.retryAt[key] = t.Next
		s.probed()
	}
}

// send replicates one task. It returns true when the task is finished (sent,
// or dropped because it can never succeed) and its file removed. After a
// failure it returns false; the task and its file then hold the time of the
// next try.
func (s *sender) send(ctx context.Context, path string, t *Task) bool {
	err := s.r.process(ctx, *t)
	if ctx.Err() != nil {
		return false
	}
	if err == nil || errors.Is(err, errDrop) {
		if os.Remove(path) == nil {
			s.c.queued.Add(-1)
		}
		if err == nil {
			s.c.completed.Add(1)
			s.streak, s.probes = 0, 0
		}
		return true
	}
	c, r := s.c, s.r
	c.failed.Add(1)
	c.mu.Lock()
	c.lastErr, c.lastErrAt = err.Error(), time.Now().UTC()
	c.mu.Unlock()
	r.o.Log.Warn("replication failed; retrying", "target", t.Target, "bucket", t.Bucket, "key", t.Key, "err", err)
	if t.Attempts == 0 && t.Op == "put" {
		_ = r.o.Layer.SetReplicationStatus(ctx, t.Bucket, t.Key, t.VersionID, StatusFailed)
	}
	t.Attempts++
	t.Next = time.Now().Add(r.backoff(t.Attempts - 1))
	t.LastError = err.Error()
	// Replaced whole (a crash while writing in place left a task that
	// could not be read, and the version was dropped).
	raw, _ := json.Marshal(t)
	if os.WriteFile(path+".tmp", raw, 0o600) == nil {
		if err := os.Rename(path+".tmp", path); err != nil {
			_ = os.Remove(path + ".tmp")
		}
	}
	return false
}

// backoff returns the delay before try n+1 after n earlier retries: the
// first delay doubled each time, up to 5 minutes.
func (r *Replicator) backoff(n int) time.Duration {
	d := r.o.Backoff << min(max(n, 0), 12)
	if d > 5*time.Minute || d <= 0 {
		d = 5 * time.Minute
	}
	return d
}

// park sets a task aside. at is when the first task of a key is tried again
// (ignored for a task that goes behind others of its key).
func (s *sender) park(key string, p parkedTask, at time.Time) {
	if _, ok := s.held[key]; !ok {
		s.retryAt[key] = at
	}
	s.held[key] = append(s.held[key], p)
	s.parked[p.path] = true
	s.c.retrying.Add(1)
	if s.oldest.IsZero() || p.queued.Before(s.oldest) {
		s.oldest = p.queued
	}
}

// unpark forgets the first task set aside for key.
func (s *sender) unpark(key string) {
	l := s.held[key]
	delete(s.parked, l[0].path)
	s.c.retrying.Add(-1)
	if len(l) == 1 {
		delete(s.held, key)
		delete(s.retryAt, key)
	} else {
		s.held[key] = l[1:]
	}
	s.oldest = time.Time{}
	for _, l := range s.held {
		if q := l[0].queued; s.oldest.IsZero() || q.Before(s.oldest) {
			s.oldest = q
		}
	}
}

// earliest returns the key set aside whose next try comes first.
func (s *sender) earliest() (key string, at time.Time, ok bool) {
	for k, t := range s.retryAt {
		if !ok || t.Before(at) {
			key, at, ok = k, t, true
		}
	}
	return key, at, ok
}

// errDrop marks tasks that cannot succeed and are removed.
var errDrop = errors.New("replication task dropped")

func (r *Replicator) process(ctx context.Context, t Task) error {
	tg, ok := r.target(t.Target)
	if !ok {
		return fmt.Errorf("%w: target %s no longer exists", errDrop, t.Target)
	}
	cl, err := r.client(tg)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	switch t.Op {
	case "delete-marker":
		err := cl.Delete(ctx, t.DestBkt, t.Key)
		if client.IsCode(err, "NoSuchKey") {
			err = nil
		}
		return err
	}
	t0 := time.Now()
	rd, info, err := r.o.Open(ctx, t.Bucket, t.Key, t.VersionID)
	if errors.Is(err, storage.ErrObjectNotFound) || errors.Is(err, storage.ErrVersionNotFound) {
		return fmt.Errorf("%w: version is gone", errDrop)
	}
	if err != nil {
		if info.Encryption != nil && info.Encryption.Algorithm == "SSE-C" {
			_ = r.o.Layer.SetReplicationStatus(ctx, t.Bucket, t.Key, t.VersionID, StatusFailed)
			return fmt.Errorf("%w: SSE-C objects cannot be replicated (the server does not hold the key)", errDrop)
		}
		return err
	}
	defer rd.Close()
	if info.ReplicationStatus == StatusCompleted {
		// Queued twice (by a resync and by its write, or again after a
		// restart) and sent already.
		return fmt.Errorf("%w: already replicated", errDrop)
	}
	t1 := time.Now()
	_, err = cl.PutObject(ctx, t.DestBkt, t.Key, rd, info.Size, client.PutOptions{
		ContentType: info.ContentType, Metadata: info.UserMeta, SysMeta: sysHeaders(info.SysMeta), Tags: info.Tags,
		Header: http.Header{HeaderReplica: {"1"}},
	})
	if err != nil {
		return err
	}
	t2 := time.Now()
	if err := r.o.Layer.SetReplicationStatus(ctx, t.Bucket, t.Key, t.VersionID, StatusCompleted); err != nil {
		return err
	}
	c := r.counters(t.Target)
	c.timed.Add(1)
	c.openNs.Add(int64(t1.Sub(t0)))
	c.sendNs.Add(int64(t2.Sub(t1)))
	c.markNs.Add(int64(time.Since(t2)))
	return nil
}

// sysHeaders converts stored system metadata (lowercase) to header names.
func sysHeaders(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := map[string]string{}
	for k, v := range m {
		out[http.CanonicalHeaderKey(k)] = v
	}
	return out
}

// ---------------------------------------------------------------- events

// Emit implements ext.EventSink: new versions marked PENDING and delete
// markers (when the rule says so) are queued.
func (r *Replicator) Emit(ctx context.Context, e ext.Event) {
	if !strings.HasPrefix(e.Name, "s3:ObjectCreated:") && e.Name != "s3:ObjectRemoved:DeleteMarkerCreated" {
		return
	}
	cfg, err := r.Config(ctx, e.Bucket)
	if err != nil || cfg == nil {
		return
	}
	op := "put"
	var tags map[string]string
	if e.Name == "s3:ObjectRemoved:DeleteMarkerCreated" {
		op = "delete-marker"
	} else {
		info, err := r.o.Layer.StatObject(ctx, e.Bucket, e.Key, e.VersionID)
		if err != nil || info.ReplicationStatus != StatusPending {
			return // a replica, or written before replication was configured
		}
		tags = info.Tags
	}
	rule := cfg.Match(e.Key, tags)
	if rule == nil || op == "delete-marker" && !rule.ReplicatesDeleteMarkers() {
		return
	}
	id, bkt, _ := ParseARN(rule.Destination.Bucket)
	if !r.KnownTarget(id) {
		return // a rule kept from another server: nothing to send to until the target is added
	}
	if op == "put" && r.full(id) {
		return // stays PENDING; a resync replicates it later
	}
	if err := r.enqueue(Task{Target: id, Bucket: e.Bucket, Key: e.Key, VersionID: e.VersionID, Op: op, DestBkt: bkt}); err != nil {
		r.o.Log.Error("could not queue a replication", "bucket", e.Bucket, "key", e.Key, "err", err)
	}
}

// full reports whether the queue of a target reached QueueLimit, counting
// the version that is not queued because of it.
func (r *Replicator) full(target string) bool {
	c := r.prepare(target)
	n := c.queued.Load()
	if n < int64(r.o.QueueLimit) {
		return false
	}
	c.deferred.Add(1)
	c.mu.Lock()
	warn := time.Since(c.lastFull) > time.Minute
	if warn {
		c.lastFull = time.Now()
	}
	c.mu.Unlock()
	if warn {
		r.o.Log.Warn("replication queue is full; new versions stay PENDING until a resync", "target", target, "queued", n, "limit", r.o.QueueLimit,
			"deferred", c.deferred.Load())
	}
	return true
}

// ---------------------------------------------------------------- admin

// Status reports every target.
func (r *Replicator) Status() []TargetStatus {
	ts, _ := r.o.Targets.Targets()
	out := make([]TargetStatus, 0, len(ts))
	for _, t := range ts {
		st := TargetStatus{Target: t.Redacted(), Workers: r.o.Shards}
		c := r.prepare(t.ID)
		st.Completed, st.Failed, st.Deferred = c.completed.Load(), c.failed.Load(), c.deferred.Load()
		st.Queued = int(max(c.queued.Load(), 0))
		st.Retrying = int(max(c.retrying.Load(), 0))
		if n := float64(c.timed.Load()); n > 0 {
			ms := func(ns int64) float64 { return float64(ns) / n / 1e6 }
			st.AvgOpenMs, st.AvgSendMs, st.AvgMarkMs = ms(c.openNs.Load()), ms(c.sendNs.Load()), ms(c.markNs.Load())
		}
		c.mu.Lock()
		st.LastError, st.LastErrorTime = c.lastErr, c.lastErrAt
		for _, at := range c.heads {
			if age := time.Since(at).Seconds(); st.Queued > 0 && age > st.OldestSeconds {
				st.OldestSeconds = age
			}
		}
		c.mu.Unlock()
		out = append(out, st)
	}
	return out
}

// eachLatest calls fn for the latest version of every key of a bucket that
// matches the replication rules.
func (r *Replicator) eachLatest(ctx context.Context, bucket string, fn func(storage.ObjectInfo, *Rule) error) error {
	cfg, err := r.Config(ctx, bucket)
	if err != nil {
		return err
	}
	if cfg == nil {
		return fmt.Errorf("bucket %s has no replication configuration", bucket)
	}
	after := ""
	for {
		res, err := r.o.Layer.ListObjects(ctx, bucket, "", "", after, 1000)
		if err != nil {
			return err
		}
		for _, o := range res.Objects {
			info, err := r.o.Layer.StatObject(ctx, bucket, o.Key, "")
			if err != nil {
				continue
			}
			if rule := cfg.Match(o.Key, info.Tags); rule != nil {
				if err := fn(info, rule); err != nil {
					return err
				}
			}
		}
		if !res.IsTruncated {
			return nil
		}
		after = res.NextMarker
	}
}

// Verify compares the latest version of every matching key with the
// replica: states ok, missing (not on the target) and damaged (size or
// content differs).
func (r *Replicator) Verify(ctx context.Context, bucket string, fn func(storage.HealItem)) error {
	clients := map[string]*client.Client{}
	return r.eachLatest(ctx, bucket, func(info storage.ObjectInfo, rule *Rule) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		id, bkt, _ := ParseARN(rule.Destination.Bucket)
		cl, ok := clients[id]
		if !ok {
			tg, found := r.target(id)
			if !found {
				return fmt.Errorf("unknown target %s", id)
			}
			var err error
			if cl, err = r.client(tg); err != nil {
				return err
			}
			clients[id] = cl
		}
		it := storage.HealItem{Bucket: bucket, Key: info.Key, State: storage.HealOK}
		ri, err := cl.Stat(ctx, bkt, info.Key)
		switch {
		case client.IsCode(err, "NoSuchKey") || client.IsCode(err, "NotFound"):
			it.State, it.Detail = "missing", "not on "+id+"/"+bkt+" (replication status "+orNone(info.ReplicationStatus)+")"
		case err != nil:
			it.State, it.Detail = storage.HealFailed, err.Error()
		case ri.Size != info.Size:
			it.State, it.Detail = storage.HealDamaged, fmt.Sprintf("size %d on the replica, %d here", ri.Size, info.Size)
		case comparableETag(info) && !strings.Contains(ri.ETag, "-") && ri.ETag != info.ETag:
			it.State, it.Detail = storage.HealDamaged, "content differs (ETag)"
		}
		fn(it)
		return nil
	})
}

// comparableETag reports whether the ETag is the MD5 of the content.
func comparableETag(info storage.ObjectInfo) bool {
	if info.Multipart || strings.Contains(info.ETag, "-") {
		return false
	}
	return info.Encryption == nil || info.Encryption.Algorithm == "AES256"
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// KnownTarget reports whether a target exists.
func (r *Replicator) KnownTarget(id string) bool {
	_, ok := r.target(id)
	return ok
}

// AddTarget registers (or replaces) a target after checking that the remote
// bucket is reachable with the given credentials.
func (r *Replicator) AddTarget(ctx context.Context, t Target) error {
	if !ValidID(t.ID) {
		return fmt.Errorf("invalid target id %q (lowercase letters, digits and '-')", t.ID)
	}
	if t.Endpoint == "" || t.Bucket == "" || t.AccessKey == "" || t.SecretKey == "" {
		return errors.New("a target needs endpoint, bucket, accessKey and secretKey")
	}
	cl, err := Client(t)
	if err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if _, err := cl.Versioning(cctx, t.Bucket); err != nil {
		return fmt.Errorf("cannot reach %s/%s with these credentials: %w", t.Endpoint, t.Bucket, err)
	}
	ts, err := r.o.Targets.Targets()
	if err != nil {
		return err
	}
	t.Created = time.Now().UTC()
	out := ts[:0]
	for _, o := range ts {
		if o.ID != t.ID {
			out = append(out, o)
		}
	}
	defer r.forgetTargets()
	return r.o.Targets.SaveTargets(append(out, t))
}

// RemoveTarget deletes a target (queued tasks for it are dropped).
func (r *Replicator) RemoveTarget(id string) error {
	ts, err := r.o.Targets.Targets()
	if err != nil {
		return err
	}
	out := ts[:0]
	found := false
	for _, o := range ts {
		if o.ID == id {
			found = true
			continue
		}
		out = append(out, o)
	}
	if !found {
		return fmt.Errorf("no replication target %q", id)
	}
	if err := r.o.Targets.SaveTargets(out); err != nil {
		return err
	}
	r.forgetTargets()
	c := r.counters(id)
	c.prep.Lock()
	defer c.prep.Unlock()
	err = os.RemoveAll(filepath.Join(r.o.Dir, id))
	c.queued.Store(0)
	c.ready.Store(false)
	return err
}
