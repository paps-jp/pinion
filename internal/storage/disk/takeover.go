// SPDX-License-Identifier: MIT OR Apache-2.0

package disk

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/storage/kindex"
	"github.com/paps-jp/pinion/internal/storage/objmeta"
	"github.com/paps-jp/pinion/internal/topology"
)

// Methods used by internal/storage/overlay, which serves a MinIO deployment
// underneath this set (MinIO takeover). A key of this set hides the MinIO
// key of the same name once its meta.json has LowerHidden set.

// LockKey takes the key lock and returns its release function.
func (s *Set) LockKey(bucket, key string) func() {
	l := s.lockFor(bucket, key)
	l.Lock()
	return l.Unlock
}

// HasKey reports whether the set has metadata for key: versions, or a
// whiteout that hides the MinIO key underneath.
func (s *Set) HasKey(bucket, key string) (bool, error) {
	b, err := s.getBucket(bucket)
	if err != nil {
		return false, nil
	}
	_, ok, err := b.idx.Get(key)
	return ok, err
}

// ListEntries lists the index entries of a bucket, delete markers and
// whiteouts included.
func (s *Set) ListEntries(bucket, prefix, after string, limit int) ([]objmeta.Entry, error) {
	b, err := s.getBucket(bucket)
	if err != nil {
		return nil, err
	}
	return b.idx.ListAll(prefix, after, limit)
}

// HideLowerLocked records a whiteout for key: the MinIO key underneath is
// not visible any more. The caller holds the key lock; a key that already
// has metadata is left alone.
func (s *Set) HideLowerLocked(bucket, key string) error {
	b, err := s.getBucket(bucket)
	if err != nil {
		return err
	}
	m, err := s.loadMeta(bucket, key)
	if err != nil {
		return err
	}
	if len(m.Versions) > 0 || m.LowerHidden {
		return nil
	}
	m.LowerHidden = true
	dir := s.objDir(bucket, key)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return s.saveMetaLocked(b, dir, m)
}

// ImportVersion is a version copied from the MinIO deployment underneath.
// Version.Parts gives the part numbers, sizes and ETags (File is assigned
// here); Data yields the parts' bytes one after the other (nil for a delete
// marker).
type ImportVersion struct {
	Version objmeta.Version
	Data    io.Reader
}

// ImportLocked installs the versions of key (newest first) exactly as given
// (IDs, dates, ETags, metadata, Object Lock) and hides the MinIO key
// underneath. A small single-part version is stored inside meta.json, as a
// PUT would store it; the inline data of the key stays within
// objmeta.InlineKeyMax. The caller holds the key lock and the key must not
// have versions in this set yet.
func (s *Set) ImportLocked(bucket, key string, vs []ImportVersion) error {
	b, err := s.getBucket(bucket)
	if err != nil {
		return err
	}
	m, err := s.loadMeta(bucket, key)
	if err != nil {
		return err
	}
	if len(m.Versions) > 0 {
		return fmt.Errorf("import %s/%s: the key already has versions", bucket, key)
	}
	moves := map[string]string{}
	defer func() {
		for tmp := range moves {
			_ = os.Remove(tmp) // no-op once moved
		}
	}()
	versions := make([]objmeta.Version, 0, len(vs))
	var inlined int64 // inline bytes of the key so far
	for _, iv := range vs {
		v := iv.Version
		v.Parts = append([]objmeta.PartRef(nil), v.Parts...)
		if !v.DeleteMarker && iv.Data == nil {
			return fmt.Errorf("import %s/%s: version %s has no data", bucket, key, v.VersionID)
		}
		if !v.DeleteMarker && !v.Multipart && len(v.Parts) == 1 && v.Parts[0].Size <= s.inlineMax &&
			inlined+v.Parts[0].Size <= objmeta.InlineKeyMax {
			if err := importInline(&v, iv.Data); err != nil {
				return fmt.Errorf("import %s/%s: %w", bucket, key, err)
			}
			inlined += int64(len(v.Inline))
			versions = append(versions, v)
			continue
		}
		if !v.DeleteMarker {
			var total int64
			for i := range v.Parts {
				p := &v.Parts[i]
				tmp, n, sum, err := s.writeTemp(io.LimitReader(iv.Data, p.Size))
				if err != nil {
					return fmt.Errorf("import %s/%s: %w", bucket, key, err)
				}
				p.File = "d-" + topology.NewID()
				moves[tmp] = p.File
				if p.ETag == "" {
					// The parts of a multipart upload come without their
					// ETag; it is the MD5 of the part (checked by heal).
					p.ETag = sum
				}
				if n != p.Size {
					return fmt.Errorf("import %s/%s: part %d: read %d of %d bytes", bucket, key, p.N, n, p.Size)
				}
				total += n
			}
			// The source must end here (and its own checks, such as the
			// ETag, run at the end).
			if extra, err := io.Copy(io.Discard, iv.Data); err != nil {
				return fmt.Errorf("import %s/%s: %w", bucket, key, err)
			} else if extra > 0 || total != v.Size {
				return fmt.Errorf("import %s/%s: version %s has %d bytes, not %d", bucket, key, v.VersionID, total+extra, v.Size)
			}
		}
		versions = append(versions, v)
	}
	dir := s.objDir(bucket, key)
	if len(moves) == 0 {
		// Inline data and delete markers only: the directory holds just
		// meta.json.
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		m.Versions, m.LowerHidden = versions, true
		return s.saveMetaLocked(b, dir, m)
	}
	dirs, err := mkdirKey(dir)
	if err != nil {
		return err
	}
	for tmp, name := range moves {
		if err := renameRetry(tmp, filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	if err := s.syncKeyDirs(dirs, moves); err != nil {
		return err
	}
	m.Versions, m.LowerHidden = versions, true
	if err := s.saveMetaLocked(b, dir, m); err != nil {
		for _, name := range moves {
			_ = os.Remove(filepath.Join(dir, name))
		}
		return err
	}
	return nil
}

// importInline reads the one part of v from data (which must end there) and
// stores it as the version's inline data.
func importInline(v *objmeta.Version, data io.Reader) error {
	p := &v.Parts[0]
	buf := make([]byte, p.Size)
	if _, err := io.ReadFull(data, buf); err != nil {
		return fmt.Errorf("version %s: %w", v.VersionID, err)
	}
	// The source must end here (and its own checks, such as the ETag, run
	// at the end).
	if extra, err := io.Copy(io.Discard, data); err != nil {
		return err
	} else if extra > 0 || p.Size != v.Size {
		return fmt.Errorf("version %s has %d bytes, not %d", v.VersionID, p.Size+extra, v.Size)
	}
	if p.ETag == "" {
		sum := md5.Sum(buf)
		p.ETag = hex.EncodeToString(sum[:])
	}
	v.SetInline(buf)
	return nil
}

// ImportBucket creates a bucket with the creation time and configuration of
// the MinIO bucket underneath. An existing bucket is left alone.
func (s *Set) ImportBucket(_ context.Context, name string, created time.Time, cfg storage.BucketConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.buckets[name]; ok {
		return nil
	}
	dir := s.bucketDir(name)
	if err := os.MkdirAll(filepath.Join(dir, "objects"), 0o755); err != nil {
		return err
	}
	if created.IsZero() {
		created = s.now()
	}
	b := &bucket{info: storage.BucketInfo{Name: name, Created: created.UTC()}, cfg: cfg}
	var err error
	if b.idx, err = kindex.Build(s.indexDir(name), nil, s.indexOptions(name)); err != nil {
		return err
	}
	if err := s.writeBucketFile(b); err != nil {
		b.idx.Close()
		return err
	}
	s.buckets[name] = b
	return nil
}
