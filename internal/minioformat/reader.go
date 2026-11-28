// SPDX-License-Identifier: MIT OR Apache-2.0

package minioformat

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/paps-jp/pinion/internal/erasure"
)

// Errors returned by the reader.
var (
	ErrNotFound = errors.New("minioformat: object not found")
	ErrQuorum   = errors.New("minioformat: not enough drives agree")
	ErrCorrupt  = errors.New("minioformat: shard data is corrupt")
)

// hashSize is the size of the bitrot checksum in front of every shard block
// (CSumAlgo 1; the algorithm is keyed and not verified here; integrity is
// checked with the parity shards and the ETag instead).
const hashSize = 32

// Format is a drive's .minio.sys/format.json.
type Format struct {
	Version string `json:"version"`
	Format  string `json:"format"` // "xl" or "xl-single"
	ID      string `json:"id"`     // deployment ID
	XL      struct {
		Version          string     `json:"version"`
		This             string     `json:"this"`
		Sets             [][]string `json:"sets"`
		DistributionAlgo string     `json:"distributionAlgo"`
	} `json:"xl"`
}

// ReadFormat reads the format.json of the drive at dir.
func ReadFormat(dir string) (*Format, error) {
	b, err := os.ReadFile(filepath.Join(dir, ".minio.sys", "format.json"))
	if err != nil {
		return nil, err
	}
	var f Format
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("%s: format.json: %w", dir, err)
	}
	if f.Version != "1" || (f.Format != "xl" && f.Format != "xl-single") || f.XL.Version != "3" {
		return nil, fmt.Errorf("%w: %s: format %q %q xl %q", ErrUnsupported, dir, f.Version, f.Format, f.XL.Version)
	}
	return &f, nil
}

// Deployment is a set of MinIO drives opened for reading. Drives are local
// directories (one per MinIO drive); missing or failed drives are allowed
// as long as each erasure set keeps enough of them.
type Deployment struct {
	ID   string
	Sets []*Set
}

// Set is one erasure set: its drives in set order ("" for a missing drive).
type Set struct {
	Drives []string
}

// Open opens the drives at dirs (all drives of the deployment that are
// available, in any order).
func Open(dirs []string) (*Deployment, error) {
	var d *Deployment
	pos := map[string][2]int{}
	for _, dir := range dirs {
		f, err := ReadFormat(dir)
		if err != nil {
			return nil, err
		}
		if d == nil {
			d = &Deployment{ID: f.ID}
			for i, set := range f.XL.Sets {
				d.Sets = append(d.Sets, &Set{Drives: make([]string, len(set))})
				for j, id := range set {
					pos[id] = [2]int{i, j}
				}
			}
		}
		if f.ID != d.ID {
			return nil, fmt.Errorf("%s belongs to deployment %s, not %s", dir, f.ID, d.ID)
		}
		p, ok := pos[f.XL.This]
		if !ok {
			return nil, fmt.Errorf("%s: drive %s is not in the deployment's sets", dir, f.XL.This)
		}
		if prev := d.Sets[p[0]].Drives[p[1]]; prev != "" {
			return nil, fmt.Errorf("%s and %s are the same drive %s", prev, dir, f.XL.This)
		}
		d.Sets[p[0]].Drives[p[1]] = dir
	}
	if d == nil {
		return nil, errors.New("minioformat: no drives")
	}
	return d, nil
}

// metas reads xl.meta for bucket/key from every drive of the set; it
// returns the per-drive results (nil where missing or unreadable) and the
// index of a copy that the largest group of drives agrees on.
func (s *Set) metas(bucket, key string) ([]*XLMeta, int, int, error) {
	out := make([]*XLMeta, len(s.Drives))
	groups := map[string][]int{}
	for i, dir := range s.Drives {
		if dir == "" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, bucket, filepath.FromSlash(key), "xl.meta"))
		if err != nil {
			continue
		}
		m, err := ParseXLMeta(b)
		if err != nil {
			continue
		}
		out[i] = m
		groups[string(m.Headers)] = append(groups[string(m.Headers)], i)
	}
	best := -1
	agree := 0
	for _, g := range groups {
		if len(g) > agree || (len(g) == agree && g[0] < best) {
			best, agree = g[0], len(g)
		}
	}
	if best < 0 {
		return nil, -1, 0, ErrNotFound
	}
	// Drop the copies that disagree with the chosen one.
	for i, m := range out {
		if m != nil && !bytes.Equal(m.Headers, out[best].Headers) {
			out[i] = nil
		}
	}
	return out, best, agree, nil
}

// Versions returns the versions of bucket/key, newest first.
func (d *Deployment) Versions(bucket, key string) ([]Version, error) {
	for _, s := range d.Sets {
		ms, best, agree, err := s.metas(bucket, key)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		need := (len(s.Drives) + 1) / 2
		if v := ms[best].Versions; len(v) > 0 && v[0].Type == TypeObject {
			need = v[0].DataShards
		}
		if agree < need {
			return nil, fmt.Errorf("%w: %s/%s: %d of %d drives", ErrQuorum, bucket, key, agree, len(s.Drives))
		}
		return ms[best].Versions, nil
	}
	return nil, ErrNotFound
}

// OpenVersion returns the content of a version of bucket/key ("" for the
// latest; "null" for the null version).
func (d *Deployment) OpenVersion(bucket, key, versionID string) (io.ReadCloser, *Version, error) {
	for _, s := range d.Sets {
		ms, best, _, err := s.metas(bucket, key)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		idx := -1
		for i, v := range ms[best].Versions {
			if versionID == "" || v.ID == versionID {
				idx = i
				break
			}
		}
		if idx < 0 {
			return nil, nil, ErrNotFound
		}
		v := ms[best].Versions[idx]
		if v.Type != TypeObject {
			return nil, &v, ErrNotFound
		}
		if v.Encrypted() || v.Compressed() {
			return nil, &v, fmt.Errorf("%w: %s/%s: encrypted or compressed objects", ErrUnsupported, bucket, key)
		}
		r, err := s.newReader(bucket, key, idx, ms)
		return r, &v, err
	}
	return nil, nil, ErrNotFound
}

// shardSource is where one shard of a part comes from.
type shardSource struct {
	f      *os.File
	inline []byte
}

func (src *shardSource) readAt(p []byte, off int64) error {
	if src.f != nil {
		_, err := src.f.ReadAt(p, off)
		return err
	}
	if off+int64(len(p)) > int64(len(src.inline)) {
		return io.ErrUnexpectedEOF
	}
	copy(p, src.inline[off:])
	return nil
}

type objectReader struct {
	s        *Set
	bucket   string
	key      string
	ver      Version
	perShard []*Version // version as seen by the drive holding shard i
	dirs     []string   // drive dir holding shard i ("" if none)
	coder    *erasure.Coder
	part     int
	block    int64
	srcs     []*shardSource
	buf      []byte
	err      error
	// verifyETag checks the bytes against the ETag at the end: the MD5 of
	// the content, or for multipart objects the MD5 of the part MD5s.
	verifyETag bool
	partHash   hash.Hash
	partSums   []byte
}

// finishPart records the MD5 of the part just read.
func (r *objectReader) finishPart() {
	if r.partHash != nil {
		r.partSums = append(r.partSums, r.partHash.Sum(nil)...)
		r.partHash = nil
	}
}

// checkETag compares the MD5s with the stored ETag once every part was read.
func (r *objectReader) checkETag() error {
	etag := r.ver.ETag()
	want, n, multi := strings.Cut(etag, "-")
	var got string
	if multi {
		if n != fmt.Sprint(len(r.ver.Parts)) {
			return nil // not an ETag this reader can recompute
		}
		s := md5.Sum(r.partSums)
		got = hex.EncodeToString(s[:])
	} else {
		got = hex.EncodeToString(r.partSums)
	}
	if len(want) != 32 || got == want {
		return nil
	}
	return fmt.Errorf("%w: %s/%s: the data does not match the ETag %s (MD5 %s)", ErrCorrupt, r.bucket, r.key, etag, got)
}

func (s *Set) newReader(bucket, key string, idx int, ms []*XLMeta) (*objectReader, error) {
	v := ms[firstNonNil(ms)].Versions[idx]
	n := v.DataShards + v.Parity
	r := &objectReader{s: s, bucket: bucket, key: key, ver: v, perShard: make([]*Version, n), dirs: make([]string, n), verifyETag: true}
	for p, m := range ms {
		if m == nil || p >= len(v.Dist) {
			continue
		}
		mv := &m.Versions[idx]
		shard := v.Dist[p] - 1
		if shard < 0 || shard >= n || mv.Index != v.Dist[p] {
			continue
		}
		r.perShard[shard] = mv
		r.dirs[shard] = s.Drives[p]
	}
	if v.Parity > 0 {
		c, err := erasure.New(v.DataShards, v.Parity)
		if err != nil {
			return nil, err
		}
		r.coder = c
	}
	r.part = -1
	return r, nil
}

func firstNonNil(ms []*XLMeta) int {
	for i, m := range ms {
		if m != nil {
			return i
		}
	}
	return -1
}

func (r *objectReader) Close() error {
	r.closeSources()
	return nil
}

func (r *objectReader) closeSources() {
	for _, s := range r.srcs {
		if s != nil && s.f != nil {
			s.f.Close()
		}
	}
	r.srcs = nil
}

func (r *objectReader) Read(p []byte) (int, error) {
	for len(r.buf) == 0 {
		if r.err != nil {
			return 0, r.err
		}
		r.err = r.next()
	}
	n := copy(p, r.buf)
	r.buf = r.buf[n:]
	return n, nil
}

// next decodes the next block into r.buf.
func (r *objectReader) next() error {
	v := &r.ver
	if r.part < 0 || r.block*v.BlockSize >= v.Parts[r.part].Size {
		r.closeSources()
		r.finishPart()
		r.part++
		r.block = 0
		if r.part >= len(v.Parts) {
			if r.verifyETag {
				if err := r.checkETag(); err != nil {
					return err
				}
			}
			return io.EOF
		}
		if err := r.openPart(); err != nil {
			return err
		}
		if r.verifyETag {
			r.partHash = md5.New()
		}
		if v.Parts[r.part].Size == 0 {
			return nil
		}
	}
	size := v.Parts[r.part].Size
	k := int64(v.DataShards)
	full := (v.BlockSize + k - 1) / k
	blockLen := min(v.BlockSize, size-r.block*v.BlockSize)
	chunk := (blockLen + k - 1) / k
	off := r.block*(hashSize+full) + hashSize
	shards := make([][]byte, len(r.srcs))
	have := 0
	for i, src := range r.srcs {
		if src == nil {
			continue
		}
		b := make([]byte, chunk)
		if err := src.readAt(b, off); err != nil {
			continue
		}
		shards[i] = b
		have++
	}
	if have < v.DataShards {
		return fmt.Errorf("%w: %s/%s part %d block %d: %d of %d shards readable", ErrQuorum, r.bucket, r.key,
			v.Parts[r.part].Number, r.block, have, v.DataShards)
	}
	if r.coder != nil {
		if err := r.repair(shards, have); err != nil {
			return fmt.Errorf("%s/%s part %d block %d: %w", r.bucket, r.key, v.Parts[r.part].Number, r.block, err)
		}
	}
	out := make([]byte, 0, chunk*k)
	for i := 0; i < v.DataShards; i++ {
		out = append(out, shards[i]...)
	}
	r.buf = out[:blockLen]
	if r.partHash != nil {
		r.partHash.Write(r.buf)
	}
	// Check the ETag before handing out the last bytes, so a mismatch
	// truncates the stream (a client reading to Content-Length sees it).
	if r.verifyETag && r.part == len(v.Parts)-1 && (r.block+1)*v.BlockSize >= size {
		r.finishPart()
		if err := r.checkETag(); err != nil {
			r.buf = nil
			return err
		}
		r.verifyETag = false // checked
	}
	r.block++
	return nil
}

// repair reconstructs missing shards and, when parity is available, checks
// that the shards are consistent; a single bad shard is found and replaced.
func (r *objectReader) repair(shards [][]byte, have int) error {
	n := len(shards)
	missing := make([]bool, n)
	for i, s := range shards {
		missing[i] = s == nil
	}
	if have < n {
		if err := r.coder.Reconstruct(shards); err != nil {
			return err
		}
		if have == r.ver.DataShards {
			return nil // nothing left to cross-check
		}
	}
	if consistent(r.coder, shards) {
		return nil
	}
	// Find the one shard whose replacement makes the rest consistent.
	for bad := 0; bad < n; bad++ {
		if missing[bad] {
			continue
		}
		try := make([][]byte, n)
		for i := range shards {
			if !missing[i] && i != bad {
				try[i] = shards[i]
			}
		}
		if err := r.coder.Reconstruct(try); err != nil {
			continue
		}
		if consistent(r.coder, try) {
			copy(shards, try)
			return nil
		}
	}
	return ErrCorrupt
}

func consistent(c *erasure.Coder, shards [][]byte) bool {
	k := c.DataShards()
	re := make([][]byte, len(shards))
	for i := range shards {
		if i < k {
			re[i] = shards[i]
		} else {
			re[i] = make([]byte, len(shards[i]))
		}
	}
	if err := c.Encode(re); err != nil {
		return false
	}
	for i := k; i < len(shards); i++ {
		if !bytes.Equal(re[i], shards[i]) {
			return false
		}
	}
	return true
}

func (r *objectReader) openPart() error {
	n := r.ver.DataShards + r.ver.Parity
	r.srcs = make([]*shardSource, n)
	num := r.ver.Parts[r.part].Number
	for i := 0; i < n; i++ {
		mv := r.perShard[i]
		if mv == nil {
			continue
		}
		if r.ver.IsInline() {
			if len(mv.Inline) > 0 || r.ver.Parts[r.part].Size == 0 {
				r.srcs[i] = &shardSource{inline: mv.Inline}
			}
			continue
		}
		f, err := os.Open(filepath.Join(r.dirs[i], r.bucket, filepath.FromSlash(r.key), mv.DataDir, fmt.Sprintf("part.%d", num)))
		if err != nil {
			continue
		}
		r.srcs[i] = &shardSource{f: f}
	}
	return nil
}

// Buckets lists the bucket names (directories outside .minio.sys).
func (d *Deployment) Buckets() ([]string, error) {
	seen := map[string]bool{}
	for _, s := range d.Sets {
		for _, dir := range s.Drives {
			if dir == "" {
				continue
			}
			ents, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, e := range ents {
				if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
					seen[e.Name()] = true
				}
			}
		}
	}
	out := make([]string, 0, len(seen))
	for b := range seen {
		out = append(out, b)
	}
	sort.Strings(out)
	return out, nil
}

// Keys lists the object keys of a bucket, sorted. A directory is an object
// when it holds an xl.meta; the data directories of its versions are not
// walked.
func (d *Deployment) Keys(bucket string) ([]string, error) {
	seen := map[string]bool{}
	for _, s := range d.Sets {
		for _, dir := range s.Drives {
			if dir == "" {
				continue
			}
			root := filepath.Join(dir, bucket)
			dataDirs := map[string]bool{}
			err := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
				if err != nil {
					if p == root {
						return fs.SkipDir
					}
					return nil
				}
				if !e.IsDir() || p == root {
					return nil
				}
				if dataDirs[p] {
					return fs.SkipDir
				}
				b, err := os.ReadFile(filepath.Join(p, "xl.meta"))
				if err != nil {
					return nil
				}
				rel, _ := filepath.Rel(root, p)
				seen[filepath.ToSlash(rel)] = true
				if m, err := ParseXLMeta(b); err == nil {
					// Do not descend into data directories.
					for _, v := range m.Versions {
						if v.DataDir != "" {
							dataDirs[filepath.Join(p, v.DataDir)] = true
						}
					}
				}
				return nil
			})
			if err != nil {
				return nil, err
			}
		}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out, nil
}
