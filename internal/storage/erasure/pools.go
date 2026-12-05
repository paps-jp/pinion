// SPDX-License-Identifier: MIT OR Apache-2.0

package erasure

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/storage/drive"
)

// registryPath holds the pools of a deployment with more than one pool. It
// is written to every drive of every pool; the copy with the highest
// revision wins.
const registryPath = ".pinion.sys/pools.json"

// Pool states.
const (
	PoolActive = "active"
	// PoolAdding is a pool being added to a running distributed deployment:
	// the nodes open it but place no new key on it until every node has it.
	PoolAdding          = "adding"
	PoolDecommissioning = "decommissioning"
	PoolDecommissioned  = "decommissioned"
)

// Registry is the content of pools.json.
type Registry struct {
	Version      int         `json:"version"` // 1
	DeploymentID string      `json:"deploymentId"`
	Revision     int64       `json:"revision"`
	Pools        []PoolEntry `json:"pools"`
	// LockNodes is the lock service of a distributed deployment (node URLs;
	// empty: the nodes of the first pool). While it moves to other nodes,
	// LockNodesNext is the new group and a lock needs both.
	LockNodes     []string `json:"lockNodes,omitempty"`
	LockNodesNext []string `json:"lockNodesNext,omitempty"`
}

// PoolEntry describes one pool. Its index never changes, even after other
// pools are decommissioned and removed.
type PoolEntry struct {
	Index int `json:"index"`
	// Anchor is the drive ID of the first drive of the first set: it ties
	// the drives given on the command line to the entry.
	Anchor       string            `json:"anchor"`
	Drives       int               `json:"drives"`
	SetSize      int               `json:"setSize"`
	Parity       int               `json:"parity"`
	State        string            `json:"state"`
	Added        time.Time         `json:"added"`
	Decommission *DecommissionInfo `json:"decommission,omitempty"`
	// Endpoints are the drives of the pool in a distributed deployment
	// (http(s)://node/path), so that a node can open a pool that was added
	// while it was down.
	Endpoints []string `json:"endpoints,omitempty"`
	// Tier is the kind of storage: "" for the pools that take new objects,
	// TierCold for slower ones (HDDs) that take the objects a lifecycle
	// Transition moves there.
	Tier string `json:"tier,omitempty"`
}

// TierCold marks a pool for data that is rarely read.
const TierCold = "cold"

// DecommissionInfo is the progress of a decommission, saved so that it
// resumes after a restart.
type DecommissionInfo struct {
	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished,omitempty"`
	// Bucket and After are the checkpoint of the current pass.
	Bucket    string `json:"bucket,omitempty"`
	After     string `json:"after,omitempty"`
	Pass      int    `json:"pass"`
	Moved     int64  `json:"moved"`
	Bytes     int64  `json:"bytes"`
	Failed    int64  `json:"failed"`
	LastError string `json:"lastError,omitempty"`
	// Uploads is the number of multipart uploads still open on the pool
	// when the objects are all moved (the decommission waits for them).
	Uploads int `json:"uploads,omitempty"`
}

// Entry returns the entry of pool index (nil if none).
func (r *Registry) Entry(index int) *PoolEntry {
	for i := range r.Pools {
		if r.Pools[i].Index == index {
			return &r.Pools[i]
		}
	}
	return nil
}

// ReadRegistry returns the newest pools.json found on drives, or nil when
// none has one (a deployment with one pool).
func ReadRegistry(ctx context.Context, drives []drive.Drive) (*Registry, error) {
	var best *Registry
	var mu sync.Mutex
	var wg sync.WaitGroup
	var bad error
	for _, d := range drives {
		wg.Add(1)
		go func(d drive.Drive) {
			defer wg.Done()
			raw, err := d.ReadFile(ctx, registryPath)
			if err != nil {
				return
			}
			var r Registry
			if err := json.Unmarshal(raw, &r); err != nil {
				mu.Lock()
				bad = fmt.Errorf("%s: corrupt %s: %w", d, registryPath, err)
				mu.Unlock()
				return
			}
			mu.Lock()
			if best == nil || r.Revision > best.Revision {
				best = &r
			}
			mu.Unlock()
		}(d)
	}
	wg.Wait()
	if best == nil && bad != nil {
		return nil, bad
	}
	if best != nil && best.Version > 1 {
		return nil, fmt.Errorf("%s version %d is newer than this build supports (1); upgrade Pinion", registryPath, best.Version)
	}
	return best, nil
}

// WriteRegistry stores r (with the next revision) on drives. More than half
// of the drives must take it.
func WriteRegistry(ctx context.Context, drives []drive.Drive, r *Registry) error {
	r.Version = 1
	r.Revision++
	raw, _ := json.MarshalIndent(r, "", "  ")
	errs := make([]error, len(drives))
	var wg sync.WaitGroup
	for i, d := range drives {
		wg.Add(1)
		go func(i int, d drive.Drive) {
			defer wg.Done()
			errs[i] = d.WriteFile(ctx, registryPath, raw)
		}(i, d)
	}
	wg.Wait()
	if ok := countNil(errs); ok*2 <= len(drives) {
		for _, e := range errs {
			if e != nil {
				return fmt.Errorf("write %s: only %d of %d drives: %w", registryPath, ok, len(drives), e)
			}
		}
	}
	return nil
}

// DriveFormat is what a drive's format says about its pool (OK false: not
// formatted or unreadable).
type DriveFormat struct {
	OK           bool
	Err          error
	DeploymentID string
	Pool         int
	Version      int
	// Anchor is the first drive ID of the pool layout the drive belongs to.
	Anchor string
	// Drives, SetSize and Parity describe that layout.
	Drives, SetSize, Parity int
}

// ReadFormats reads the format of every drive (no changes are made).
func ReadFormats(ctx context.Context, drives []drive.Drive) []DriveFormat {
	out := make([]DriveFormat, len(drives))
	var wg sync.WaitGroup
	for i, d := range drives {
		wg.Add(1)
		go func(i int, d drive.Drive) {
			defer wg.Done()
			r := readFormat(ctx, d)
			switch {
			case r.minio:
				out[i].Err = fmt.Errorf("%s: %w", d, ErrMinIOData)
			case r.foreign != "":
				out[i].Err = fmt.Errorf("%s: %s", d, r.foreign)
			case r.err != nil:
				out[i].Err = r.err
			case r.ok:
				l := r.f.Erasure
				out[i] = DriveFormat{OK: true, DeploymentID: r.f.DeploymentID, Pool: r.f.Pool, Version: r.f.Version,
					Anchor: l.Sets[0][0], Drives: len(l.Sets) * len(l.Sets[0]), SetSize: len(l.Sets[0]), Parity: l.Parity}
			}
		}(i, d)
	}
	wg.Wait()
	return out
}

// SetFormatVersion rewrites the format of every readable drive with the
// given version (nothing else changes). Unreachable drives are skipped:
// they get the version when they are healed or formatted again.
func SetFormatVersion(ctx context.Context, drives []drive.Drive, version int) error {
	for _, d := range drives {
		r := readFormat(ctx, d)
		if !r.ok || r.f.Version == version {
			continue
		}
		r.f.Version = version
		if err := writeFormat(ctx, d, r.f); err != nil {
			return fmt.Errorf("update the format of %s: %w", d, err)
		}
	}
	return nil
}

// FormatPools is the format version of a deployment with several pools.
const FormatPools = formatPools
