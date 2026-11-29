// SPDX-License-Identifier: MIT OR Apache-2.0

package migrate

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// A checkpoint records how far a run got, so an interrupted run of the same
// command resumes where it stopped instead of comparing every key again.
// For each shard (a top-level prefix, or the whole bucket) it keeps the last
// key up to which every key was handled. A run that finished cleanly marks
// the file complete; the next run then starts from the beginning (a sync
// must compare everything again).

const checkpointVersion = 1

type shardState struct {
	After string `json:"after,omitempty"`
	Done  bool   `json:"done,omitempty"`
}

type bucketState struct {
	Done   bool                   `json:"done,omitempty"`
	Shards map[string]*shardState `json:"shards"`
}

type checkpointFile struct {
	Version  int                     `json:"version"`
	Source   string                  `json:"source"`
	Target   string                  `json:"target"`
	Mode     string                  `json:"mode"`
	Complete bool                    `json:"complete"`
	Updated  time.Time               `json:"updated"`
	Buckets  map[string]*bucketState `json:"buckets"`
}

type checkpoint struct {
	mu      sync.Mutex
	path    string
	f       checkpointFile
	resumed bool
	last    time.Time
	every   time.Duration
}

// openCheckpoint loads the state at path when it belongs to the same
// source, target and mode and is not complete; otherwise it starts a new one.
func openCheckpoint(path, source, target, mode string, fresh bool) (*checkpoint, error) {
	cp := &checkpoint{path: path, every: 5 * time.Second, last: time.Now(),
		f: checkpointFile{Version: checkpointVersion, Source: source, Target: target, Mode: mode, Buckets: map[string]*bucketState{}}}
	if fresh {
		return cp, nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return cp, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the migration state: %w", err)
	}
	var f checkpointFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("%s: %w (remove it or pass --fresh)", path, err)
	}
	if f.Version != checkpointVersion || f.Complete || f.Source != source || f.Target != target || f.Mode != mode || f.Buckets == nil {
		return cp, nil
	}
	cp.f, cp.resumed = f, true
	return cp, nil
}

func (cp *checkpoint) bucket(name string) *bucketState {
	b := cp.f.Buckets[name]
	if b == nil {
		b = &bucketState{Shards: map[string]*shardState{}}
		cp.f.Buckets[name] = b
	}
	return b
}

// shard returns the saved state of a shard (a copy).
func (cp *checkpoint) shard(bucket, shard string) shardState {
	if cp == nil {
		return shardState{}
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if s := cp.bucket(bucket).Shards[shard]; s != nil {
		return *s
	}
	return shardState{}
}

func (cp *checkpoint) bucketDone(bucket string) bool {
	if cp == nil {
		return false
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return cp.bucket(bucket).Done
}

// due reports whether it is time to save again.
func (cp *checkpoint) due() bool {
	if cp == nil {
		return false
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return time.Since(cp.last) >= cp.every
}

// update records a shard's progress and saves when force is set or a save is
// due.
func (cp *checkpoint) update(bucket, shard string, st shardState, force bool) error {
	if cp == nil {
		return nil
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.bucket(bucket).Shards[shard] = &st
	if !force && time.Since(cp.last) < cp.every {
		return nil
	}
	return cp.saveLocked()
}

func (cp *checkpoint) finishBucket(bucket string) error {
	if cp == nil {
		return nil
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	b := cp.bucket(bucket)
	b.Done, b.Shards = true, map[string]*shardState{}
	return cp.saveLocked()
}

func (cp *checkpoint) finish() error {
	if cp == nil {
		return nil
	}
	cp.mu.Lock()
	defer cp.mu.Unlock()
	cp.f.Complete = true
	cp.f.Buckets = map[string]*bucketState{}
	return cp.saveLocked()
}

func (cp *checkpoint) saveLocked() error {
	cp.last = time.Now()
	cp.f.Updated = cp.last.UTC()
	b, err := json.MarshalIndent(cp.f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(cp.path), 0o700); err != nil {
		return err
	}
	tmp := cp.path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, cp.path)
}
