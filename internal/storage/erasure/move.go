// SPDX-License-Identifier: MIT OR Apache-2.0

package erasure

import (
	"context"
	"errors"
	"fmt"

	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/storage/drive"
	"github.com/paps-jp/pinion/internal/storage/objmeta"
	"github.com/paps-jp/pinion/internal/topology"
)

// Contains reports whether the listing index holds key (a delete marker as
// the latest version counts).
func (s *Set) Contains(bucket, key string) bool {
	b, err := s.getBucket(bucket)
	if err != nil {
		return false
	}
	_, ok := b.idx.Get(key)
	return ok
}

// FreeBytes estimates the space left for object data: the least free space
// of the online drives times the number of data shards.
func (s *Set) FreeBytes(ctx context.Context) uint64 {
	var least uint64
	found := false
	for _, d := range s.drives {
		info, err := d.Info(ctx)
		if err == nil && (!found || info.Free < least) {
			least, found = info.Free, true
		}
	}
	return least * uint64(len(s.drives)-s.opts.Parity)
}

// MoveKey moves every version of key, with its version IDs, dates, ETags,
// metadata, tags, Object Lock settings and encryption, to dst (another
// erasure set, usually of another pool), then removes it here. The data is
// erasure-coded again for dst. The caller serializes writers of the key
// (the cluster layer's key lock); this takes the key locks of both sets.
// It returns the stored bytes moved.
func (s *Set) MoveKey(ctx context.Context, bucketName, key string, dst storage.SetBackend) (int64, error) {
	d, ok := dst.(*Set)
	if !ok {
		return 0, fmt.Errorf("move %s/%s: the target is not an erasure set", bucketName, key)
	}
	if d == s {
		return 0, nil
	}
	b, err := s.getBucket(bucketName)
	if err != nil {
		return 0, err
	}
	db, err := d.getBucket(bucketName)
	if err != nil {
		return 0, err
	}
	unlock, err := s.lock(ctx, bucketName, key)
	if err != nil {
		return 0, err
	}
	defer unlock()
	dunlock, err := d.lock(ctx, bucketName, key)
	if err != nil {
		return 0, err
	}
	defer dunlock()
	st, err := s.readMeta(ctx, bucketName, key)
	if err != nil {
		return 0, err
	}
	if len(st.m.Versions) == 0 {
		return 0, nil // gone meanwhile
	}
	dst0, err := d.readMeta(ctx, bucketName, key)
	if err != nil {
		return 0, err
	}
	if len(dst0.m.Versions) > 0 {
		return 0, fmt.Errorf("move %s/%s: the key already has versions in the target pool", bucketName, key)
	}

	e := d.ecFor(key)
	dir := objDir(bucketName, key)
	// Cleaning up and, once the copy is in place, removing the source run
	// to the end even when ctx is canceled: half a copy or a source left
	// behind would make the key ambiguous.
	cctx := context.WithoutCancel(ctx)
	var moves []move
	defer func() {
		for _, mv := range moves {
			d.removeAll(cctx, mv.src) // no-op once renamed
		}
	}()
	failed := make([]bool, len(d.drives)) // a data write failed on the drive
	var bytes int64
	versions := make([]objmeta.Version, len(st.m.Versions))
	for i, v := range st.m.Versions {
		v.Parts = append([]objmeta.PartRef(nil), v.Parts...)
		if !v.DeleteMarker && !v.IsInline() { // inline data moves with the metadata
			if v.EC == nil {
				return 0, fmt.Errorf("move %s/%s: version %s has no erasure layout", bucketName, key, v.VersionID)
			}
			for j := range v.Parts {
				p := &v.Parts[j]
				r, err := s.newPartsReader(ctx, bucketName, key, dir, []objmeta.PartRef{*p}, *v.EC, 0, p.Size)
				if err != nil {
					return 0, fmt.Errorf("move %s/%s: read version %s part %d: %w", bucketName, key, v.VersionID, p.N, err)
				}
				tmp := tmpDir + "/mv-" + topology.NewID()
				n, _, dataErrs, err := d.encodeTo(ctx, r, e, tmp)
				r.Close()
				if err != nil {
					return 0, fmt.Errorf("move %s/%s: write version %s part %d: %w", bucketName, key, v.VersionID, p.N, err)
				}
				file := dataPrefix + topology.NewID()
				moves = append(moves, move{src: tmp, dst: file})
				if n != p.Size {
					return 0, fmt.Errorf("move %s/%s: version %s part %d: read %d of %d bytes", bucketName, key, v.VersionID, p.N, n, p.Size)
				}
				for q, de := range dataErrs {
					if de != nil {
						failed[q] = true
					}
				}
				p.File = file
				bytes += n
			}
			ec := e
			v.EC = &ec
		} else if v.IsInline() {
			bytes += v.Size // written with the metadata
		}
		versions[i] = v
	}
	m := &objmeta.Meta{V: objmeta.MetaVersion, Key: key, Versions: versions}
	errs, _, err := d.writeMeta(ctx, bucketName, m, func(p int, dr drive.Drive) error {
		if failed[p] {
			return nil // metadata only; the shards are rebuilt by healing
		}
		for _, mv := range moves {
			if err := dr.Rename(ctx, mv.src, dir+"/"+mv.dst); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	good := 0
	for p, we := range errs {
		if we == nil && !failed[p] {
			good++
		}
	}
	if _, wq := quorums(e.K, e.M); good < wq {
		d.restoreMeta(cctx, bucketName, key, dst0.vote, errs)
		for p, we := range errs {
			if we == nil {
				for _, mv := range moves {
					_ = d.drives[p].Remove(cctx, dir+"/"+mv.dst)
				}
			}
		}
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		return 0, storage.ErrWriteQuorum
	}
	if good < len(d.drives) {
		d.partial(bucketName, key)
	}
	db.put(objmeta.EntryOf(m))
	d.changed(bucketName, key)

	if testAfterCopy != nil {
		if err := testAfterCopy(); err != nil {
			return bytes, err
		}
	}
	// Remove the key here: no versions left (Object Lock protects data from
	// deletion, and the data now lives in dst).
	old := st.m.Versions
	st.m.Versions = nil
	if err := s.commitMetaLocked(cctx, b, st.m, st.vote); err != nil {
		// Both sets hold the key now. The cluster layer settles the copies
		// before the key changes again: it keeps the copy it reads from
		// and removes a copy whose versions that one holds.
		return bytes, fmt.Errorf("move %s/%s: copied, but removing the source failed: %w", bucketName, key, err)
	}
	var files []string
	for _, v := range old {
		for _, p := range v.Parts {
			files = append(files, p.File)
		}
	}
	s.removeData(cctx, dir, files)
	return bytes, nil
}

// testAfterCopy, set by tests, runs in MoveKey after the copy and before the
// source is removed; an error stops the move there, as a crash would.
var testAfterCopy func() error

// DropKey removes every version of key without the Object Lock checks: the
// key was copied to another pool already (an interrupted move). The caller
// holds the cluster layer's key lock.
func (s *Set) DropKey(ctx context.Context, bucketName, key string) error {
	b, err := s.getBucket(bucketName)
	if err != nil {
		if errors.Is(err, storage.ErrBucketNotFound) {
			return nil
		}
		return err
	}
	unlock, err := s.lock(ctx, bucketName, key)
	if err != nil {
		return err
	}
	defer unlock()
	st, err := s.readMeta(ctx, bucketName, key)
	if err != nil || len(st.m.Versions) == 0 {
		return err
	}
	st.m.Versions = nil
	return s.commitMetaLocked(ctx, b, st.m, st.vote)
}
