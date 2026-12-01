// SPDX-License-Identifier: MIT OR Apache-2.0

package erasure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/storage/drive"
	"github.com/paps-jp/pinion/internal/topology"
)

// FormatVersion is the newest format.json version of erasure-coded drives
// this build reads. A deployment with one pool writes v3; one with several
// pools writes v4 on every drive (and pools.json), so that older builds,
// which know one pool only, refuse to start instead of misplacing keys.
const FormatVersion = 4

// Format versions written.
const (
	formatOnePool = 3
	formatPools   = 4
)

const formatPath = ".pinion.sys/format.json"

// Format is the content of .pinion.sys/format.json on an erasure drive. The
// first fields are shared with single-drive formats (v2).
type Format struct {
	Format       string    `json:"format"` // always "pinion"
	Version      int       `json:"version"`
	DeploymentID string    `json:"deploymentId"`
	DriveID      string    `json:"driveId"`
	Pool         int       `json:"pool"`
	Set          int       `json:"set"`
	Drive        int       `json:"drive"`
	Created      time.Time `json:"created"`
	Erasure      *Layout   `json:"erasure"`
}

// Layout is the pool layout recorded on every drive: the drive IDs of every
// set, in order, and the default parity.
type Layout struct {
	Sets   [][]string `json:"sets"`
	Parity int        `json:"parity"`
}

func (l *Layout) fingerprint(dep string) string {
	b, _ := json.Marshal(struct {
		D string
		L *Layout
	}{dep, l})
	return string(b)
}

// ErrMinIOData is returned when a drive contains MinIO data.
var ErrMinIOData = errors.New("a drive contains MinIO data (.minio.sys); Pinion cannot read the MinIO on-disk format directly. " +
	"Start Pinion on empty drives and copy the data over the S3 API (`pinion migrate`, `mc mirror` or rclone)")

// PoolFormat is the result of LoadPool.
type PoolFormat struct {
	DeploymentID string
	Layout       Layout
	Pool         int // index of the pool in the deployment
	Version      int // format version of the drives
	// Fresh lists drives (pool-wide index) that were formatted now because
	// they were empty, e.g. replaced disks. They need healing.
	Fresh []int
	// Offline lists drives that could not be read.
	Offline []int
}

// DefaultParity returns the default parity for a set of n drives.
func DefaultParity(n int) int {
	switch {
	case n <= 1:
		return 0
	case n <= 3:
		return 1
	case n <= 5:
		return 2
	case n <= 7:
		return 3
	default:
		return 4
	}
}

// SetSize picks the number of drives per set for n drives: the largest
// divisor of n between 2 and 16.
func SetSize(n int) (int, error) {
	for s := 16; s >= 2; s-- {
		if s <= n && n%s == 0 {
			return s, nil
		}
	}
	return 0, fmt.Errorf("%d drives cannot be divided into erasure sets of 2 to 16 drives; use a drive count with such a divisor (e.g. 4, 6, 8, 12, 16)", n)
}

// ParseStorageClass parses "EC:N".
func ParseStorageClass(s string) (int, error) {
	v, ok := strings.CutPrefix(strings.ToUpper(strings.TrimSpace(s)), "EC:")
	if !ok {
		return 0, fmt.Errorf("storage class %q: want EC:N", s)
	}
	var n int
	if _, err := fmt.Sscanf(v, "%d", &n); err != nil || n < 0 {
		return 0, fmt.Errorf("storage class %q: want EC:N with N >= 0", s)
	}
	return n, nil
}

type formatRead struct {
	f       Format
	ok      bool // formatted
	err     error
	minio   bool
	foreign string // non-erasure format description
}

// ErrWaitForDrives reports that the pool cannot be loaded yet because drives
// (or the node that formats a fresh pool) are not reachable; distributed
// nodes retry until they are.
var ErrWaitForDrives = errors.New("waiting for drives")

// PoolOptions configures LoadPoolOptions.
type PoolOptions struct {
	// CanFormat allows formatting a fresh pool (in a distributed pool only
	// the first node does, the others wait for its format).
	CanFormat bool
	// Pool is the index of the pool in the deployment, recorded in the
	// formats of a fresh pool (0 for the first pool).
	Pool int
	// DeploymentID is the deployment a fresh pool joins (empty: a new
	// deployment).
	DeploymentID string
	// Version is the format version of a fresh pool (0: v3, one pool).
	Version int
}

// LoadPool reads or initializes the formats of a pool of drives split into
// sets of setSize drives. parity is used for a fresh pool (an existing pool
// keeps its recorded parity unless the caller overrides it per object).
func LoadPool(ctx context.Context, drives []drive.Drive, setSize, parity int) (*PoolFormat, error) {
	return LoadPoolOptions(ctx, drives, setSize, parity, PoolOptions{CanFormat: true})
}

// LoadPoolOptions is LoadPool with options.
func LoadPoolOptions(ctx context.Context, drives []drive.Drive, setSize, parity int, o PoolOptions) (*PoolFormat, error) {
	n := len(drives)
	if setSize < 2 || n%setSize != 0 {
		return nil, fmt.Errorf("invalid set size %d for %d drives", setSize, n)
	}
	if parity < 1 || parity > setSize/2 {
		return nil, fmt.Errorf("parity EC:%d is invalid for sets of %d drives (1 to %d)", parity, setSize, setSize/2)
	}
	reads := make([]formatRead, n)
	var wg sync.WaitGroup
	for i, d := range drives {
		wg.Add(1)
		go func(i int, d drive.Drive) {
			defer wg.Done()
			reads[i] = readFormat(ctx, d)
		}(i, d)
	}
	wg.Wait()

	pf := &PoolFormat{}
	votes := map[string]int{}
	var ref *Format
	unformatted := 0
	for i, r := range reads {
		switch {
		case r.minio:
			return nil, fmt.Errorf("%s: %w", drives[i], ErrMinIOData)
		case r.foreign != "":
			return nil, fmt.Errorf("%s: %s", drives[i], r.foreign)
		case r.err != nil:
			pf.Offline = append(pf.Offline, i)
		case !r.ok:
			unformatted++
		default:
			fp := r.f.Erasure.fingerprint(r.f.DeploymentID)
			votes[fp]++
			if ref == nil || votes[fp] > votes[ref.Erasure.fingerprint(ref.DeploymentID)] {
				f := r.f
				ref = &f
			}
		}
	}
	if ref == nil {
		if len(pf.Offline) > 0 {
			return nil, fmt.Errorf("%w: cannot format a new pool while %d drive(s) are unreachable (first: %s)",
				ErrWaitForDrives, len(pf.Offline), drives[pf.Offline[0]])
		}
		if !o.CanFormat {
			return nil, fmt.Errorf("%w: the drives are empty; waiting for the first node to format the pool", ErrWaitForDrives)
		}
		return freshPool(ctx, drives, setSize, parity, o)
	}
	// At least half of the drives must agree (drives with another layout are
	// rejected below, so half cannot be outvoted).
	if v := votes[ref.Erasure.fingerprint(ref.DeploymentID)]; v*2 < n {
		switch {
		case len(pf.Offline) > 0:
			return nil, fmt.Errorf("%w: only %d of %d drives are reachable and formatted", ErrWaitForDrives, v, n)
		case unformatted > 0 && !o.CanFormat:
			// Another node is formatting the pool right now.
			return nil, fmt.Errorf("%w: the pool is being formatted (%d of %d drives done)", ErrWaitForDrives, v, n)
		case unformatted == 0:
			return nil, fmt.Errorf("only %d of %d drives agree on the pool layout; refusing to start (check the drive list and order)", v, n)
		}
		// The formatting node itself: finish an interrupted format below
		// (empty drives get their identity from the recorded layout).
	}
	lay := ref.Erasure
	if len(lay.Sets)*setSize != n || len(lay.Sets[0]) != setSize {
		return nil, fmt.Errorf("the drives were formatted as %d set(s) of %d drives, but %d drives in sets of %d were given",
			len(lay.Sets), len(lay.Sets[0]), n, setSize)
	}
	pf.DeploymentID, pf.Layout, pf.Pool, pf.Version = ref.DeploymentID, *lay, ref.Pool, ref.Version
	where := map[string][2]int{}
	for s, ids := range lay.Sets {
		for p, id := range ids {
			where[id] = [2]int{s, p}
		}
	}
	for i, r := range reads {
		s, p := i/setSize, i%setSize
		switch {
		case r.err != nil:
		case r.ok:
			if r.f.DeploymentID != ref.DeploymentID {
				return nil, fmt.Errorf("%s belongs to deployment %s, the pool is %s", drives[i], r.f.DeploymentID, ref.DeploymentID)
			}
			if r.f.Erasure.fingerprint(r.f.DeploymentID) != ref.Erasure.fingerprint(ref.DeploymentID) {
				return nil, fmt.Errorf("%s has a different pool layout than the other drives", drives[i])
			}
			if lay.Sets[s][p] != r.f.DriveID {
				if w, ok := where[r.f.DriveID]; ok {
					return nil, fmt.Errorf("drive order changed: %s holds the drive of set %d position %d, but was given at set %d position %d; "+
						"give the drives in the original order", drives[i], w[0]+1, w[1]+1, s+1, p+1)
				}
				return nil, fmt.Errorf("%s has unknown drive ID %s", drives[i], r.f.DriveID)
			}
		default:
			// An empty drive at a known position: a replaced disk.
			f := Format{Format: "pinion", Version: ref.Version, DeploymentID: ref.DeploymentID,
				DriveID: lay.Sets[s][p], Pool: ref.Pool, Set: s, Drive: p, Created: time.Now().UTC(), Erasure: lay}
			if err := writeFormat(ctx, drives[i], f); err != nil {
				return nil, fmt.Errorf("format replaced drive %s: %w", drives[i], err)
			}
			pf.Fresh = append(pf.Fresh, i)
		}
	}
	setIdentities(drives, lay, setSize)
	return pf, nil
}

func freshPool(ctx context.Context, drives []drive.Drive, setSize, parity int, o PoolOptions) (*PoolFormat, error) {
	n := len(drives)
	version := o.Version
	if version == 0 {
		version = formatOnePool
	}
	lay := &Layout{Parity: parity}
	for s := 0; s < n/setSize; s++ {
		ids := make([]string, setSize)
		for p := range ids {
			ids[p] = topology.NewID()
		}
		lay.Sets = append(lay.Sets, ids)
	}
	dep := o.DeploymentID
	if dep == "" {
		dep = topology.NewID()
	}
	now := time.Now().UTC()
	for i, d := range drives {
		s, p := i/setSize, i%setSize
		f := Format{Format: "pinion", Version: version, DeploymentID: dep, DriveID: lay.Sets[s][p],
			Pool: o.Pool, Set: s, Drive: p, Created: now, Erasure: lay}
		if err := writeFormat(ctx, d, f); err != nil {
			return nil, fmt.Errorf("format %s: %w", d, err)
		}
	}
	setIdentities(drives, lay, setSize)
	return &PoolFormat{DeploymentID: dep, Layout: *lay, Pool: o.Pool, Version: version}, nil
}

// identifier is implemented by drives that can verify their identity.
type identifier interface{ SetIdentity(path, id string) }

func setIdentities(drives []drive.Drive, lay *Layout, setSize int) {
	for i, d := range drives {
		if id, ok := d.(identifier); ok {
			id.SetIdentity(formatPath, lay.Sets[i/setSize][i%setSize])
		}
	}
}

func readFormat(ctx context.Context, d drive.Drive) formatRead {
	raw, err := d.ReadFile(ctx, formatPath)
	if err != nil {
		if drive.IsNotFound(err) {
			if _, err := d.Stat(ctx, ".minio.sys"); err == nil {
				return formatRead{minio: true}
			}
			if ents, err := d.List(ctx, "buckets"); err == nil && len(ents) > 0 {
				return formatRead{foreign: "the drive has buckets but no format file; it was not written by Pinion's erasure mode"}
			}
			return formatRead{}
		}
		return formatRead{err: err}
	}
	var f Format
	if err := json.Unmarshal(raw, &f); err != nil {
		return formatRead{foreign: "corrupt format file: " + err.Error()}
	}
	if f.Format != "pinion" {
		return formatRead{foreign: fmt.Sprintf("unknown format %q", f.Format)}
	}
	if f.Version > FormatVersion {
		return formatRead{foreign: fmt.Sprintf("%v: written by a newer Pinion (format v%d, this build supports v%d); upgrade Pinion",
			storage.ErrUnsupportedFormat, f.Version, FormatVersion)}
	}
	if f.Erasure == nil || len(f.Erasure.Sets) == 0 {
		return formatRead{foreign: "the drive belongs to a single-drive deployment; start it alone (`pinion server DIR`) " +
			"and copy the data to the erasure-coded pool over the S3 API (`pinion migrate`)"}
	}
	return formatRead{f: f, ok: true}
}

func writeFormat(ctx context.Context, d drive.Drive, f Format) error {
	raw, _ := json.MarshalIndent(f, "", "  ")
	return d.WriteFile(ctx, formatPath, raw)
}
