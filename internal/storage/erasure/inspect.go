// SPDX-License-Identifier: MIT OR Apache-2.0

package erasure

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/paps-jp/pinion/internal/storage/drive"
)

// Inspection describes the drives of a server, read without changing them:
// what `pinion cluster init` needs to turn a server into the first node of a
// cluster.
type Inspection struct {
	// Empty is true when no drive holds a format: a new deployment.
	Empty        bool
	DeploymentID string
	// Groups is the number of drives of each pool, in the order given.
	Groups []int
	// PoolIndex is the index of each group's pool in the deployment.
	PoolIndex []int
}

// ErrSingleDrive reports a drive of a single-drive deployment: its objects
// are whole files, not erasure-coded shards, so it cannot become a pool of a
// cluster as it is.
var ErrSingleDrive = errors.New("the drive belongs to a single-drive deployment")

// InspectDrives reads the formats (and pools.json) of drives, in the order a
// server is started with, and returns how they split into pools. It refuses
// drives that the server would refuse with that list: other deployments,
// another order, missing drives of a pool, a mix of empty and formatted
// drives, and single-drive or foreign formats.
func InspectDrives(ctx context.Context, drives []drive.Drive) (*Inspection, error) {
	reads := make([]formatRead, len(drives))
	var wg sync.WaitGroup
	for i, d := range drives {
		wg.Add(1)
		go func(i int, d drive.Drive) {
			defer wg.Done()
			reads[i] = readFormat(ctx, d)
		}(i, d)
	}
	wg.Wait()
	formatted := 0
	for i, r := range reads {
		switch {
		case r.minio:
			return nil, fmt.Errorf("%s: %w", drives[i], ErrMinIOData)
		case r.err != nil:
			return nil, fmt.Errorf("%s: %w", drives[i], r.err)
		case r.foreign != "":
			if raw, err := drives[i].ReadFile(ctx, formatPath); err == nil && isSingleDrive(raw) {
				return nil, fmt.Errorf("%s: %w", drives[i], ErrSingleDrive)
			}
			return nil, fmt.Errorf("%s: %s", drives[i], r.foreign)
		case r.ok:
			formatted++
		}
	}
	if formatted == 0 {
		return &Inspection{Empty: true}, nil
	}
	if formatted < len(drives) {
		for i, r := range reads {
			if !r.ok {
				return nil, fmt.Errorf("%s is empty while the other drives hold data; give the drives the server runs with, in the same order", drives[i])
			}
		}
	}
	in := &Inspection{DeploymentID: reads[0].f.DeploymentID}
	for i := 0; i < len(reads); {
		f := reads[i].f
		if f.DeploymentID != in.DeploymentID {
			return nil, fmt.Errorf("%s belongs to deployment %s, %s to %s", drives[i], f.DeploymentID, drives[0], in.DeploymentID)
		}
		lay := f.Erasure
		ids := []string{}
		for _, set := range lay.Sets {
			ids = append(ids, set...)
		}
		if i+len(ids) > len(reads) {
			return nil, fmt.Errorf("pool %d has %d drives, but only %d are given from %s on", f.Pool, len(ids), len(reads)-i, drives[i])
		}
		for k, id := range ids {
			g := reads[i+k].f
			if g.DeploymentID != in.DeploymentID || g.Pool != f.Pool || g.DriveID != id {
				return nil, fmt.Errorf("%s is not drive %d of pool %d (%s); give the drives in the order the server uses", drives[i+k], k+1, f.Pool, drives[i])
			}
		}
		for _, p := range in.PoolIndex {
			if p == f.Pool {
				return nil, fmt.Errorf("the drives of pool %d are given twice", f.Pool)
			}
		}
		in.Groups = append(in.Groups, len(ids))
		in.PoolIndex = append(in.PoolIndex, f.Pool)
		i += len(ids)
	}
	reg, err := ReadRegistry(ctx, drives)
	if err != nil {
		return nil, err
	}
	if reg != nil {
		for _, e := range reg.Pools {
			if e.State == PoolDecommissioned {
				continue
			}
			found := false
			for _, p := range in.PoolIndex {
				found = found || p == e.Index
			}
			if !found {
				return nil, fmt.Errorf("pool %d is missing: give the drives of every pool, as the server is started", e.Index)
			}
		}
	}
	return in, nil
}

// isSingleDrive tells a single-drive format (no erasure layout) from other
// foreign content.
func isSingleDrive(raw []byte) bool {
	var f Format
	return json.Unmarshal(raw, &f) == nil && f.Format == "pinion" && (f.Erasure == nil || len(f.Erasure.Sets) == 0)
}
