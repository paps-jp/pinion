// SPDX-License-Identifier: MIT OR Apache-2.0

package erasure

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/paps-jp/pinion/internal/checksum"
	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/storage/drive"
	"github.com/paps-jp/pinion/internal/storage/objmeta"
	"github.com/paps-jp/pinion/internal/topology"
)

// upload is the content of upload.json: the upload and its coding, fixed at
// creation so every part uses the same shard distribution.
type upload struct {
	storage.UploadInfo
	EC objmeta.EC `json:"ec"`
}

type partFile struct {
	storage.PartInfo
	File string `json:"file"`
}

func uploadDir(id string) string { return mpDir + "/" + id }

func partJSON(n int) string { return fmt.Sprintf("part-%05d.json", n) }

func (s *Set) loadUploads(ctx context.Context) error {
	var mu sync.Mutex
	ids := map[string]bool{}
	s.each(ctx, func(_ int, d drive.Drive) error {
		ents, err := d.List(ctx, mpDir)
		if err != nil {
			return err
		}
		mu.Lock()
		for _, e := range ents {
			if e.Dir {
				ids[e.Name] = true
			}
		}
		mu.Unlock()
		return nil
	})
	rq := s.readQuorum()
	for id := range ids {
		v := s.vote(ctx, uploadDir(id)+"/upload.json")
		if v.votes() < rq {
			// A leftover of an interrupted create or abort, unless the
			// missing copies are on drives that did not answer, or another
			// node is creating it right now.
			if v.failed == 0 && !s.recent(ctx, uploadDir(id)) {
				s.removeAll(ctx, uploadDir(id))
			}
			continue
		}
		var u upload
		if err := json.Unmarshal(v.raw, &u); err != nil {
			return fmt.Errorf("corrupt upload %s: %w", id, err)
		}
		if _, ok := s.buckets[u.Bucket]; !ok {
			if !s.recent(ctx, uploadDir(id)) {
				s.removeAll(ctx, uploadDir(id))
			}
			continue
		}
		s.uploads[u.UploadID] = &u
	}
	return nil
}

func (s *Set) upload(bucket, key, id string) (*upload, error) {
	if s.opts.Distributed {
		// Another node may have created, completed or aborted it.
		u, err := s.readUpload(context.Background(), id)
		if err != nil {
			return nil, err
		}
		if u.Bucket != bucket || u.Key != key {
			return nil, storage.ErrUploadNotFound
		}
		return u, nil
	}
	s.upMu.Lock()
	defer s.upMu.Unlock()
	u, ok := s.uploads[id]
	if !ok || u.Bucket != bucket || u.Key != key {
		return nil, storage.ErrUploadNotFound
	}
	return u, nil
}

// readUpload reads upload.json by quorum.
func (s *Set) readUpload(ctx context.Context, id string) (*upload, error) {
	if id == "" || strings.ContainsAny(id, "/\\.") {
		return nil, storage.ErrUploadNotFound
	}
	v := s.vote(ctx, uploadDir(id)+"/upload.json")
	if v.votes() < s.readQuorum() {
		if len(s.drives)-v.missing < s.readQuorum() {
			return nil, storage.ErrUploadNotFound
		}
		return nil, storage.ErrReadQuorum
	}
	var u upload
	if err := json.Unmarshal(v.raw, &u); err != nil {
		return nil, err
	}
	return &u, nil
}

func (s *Set) NewMultipartUpload(ctx context.Context, bucket, key string, opts storage.PutOptions) (storage.UploadInfo, error) {
	if _, err := s.getBucket(bucket); err != nil {
		return storage.UploadInfo{}, err
	}
	u := &upload{UploadInfo: storage.UploadInfo{
		Bucket: bucket, Key: key, UploadID: topology.NewID() + topology.NewID()[:16],
		Initiated: s.now(), ContentType: opts.ContentType,
		UserMeta: opts.UserMeta, SysMeta: opts.SysMeta,
		ChecksumAlgorithm: opts.ChecksumAlgorithm, ChecksumType: opts.ChecksumType, Tags: opts.Tags,
		Retention: opts.Retention, LegalHold: opts.LegalHold, Encryption: opts.Encryption,
	}, EC: s.ecFor(key)}
	raw, err := json.Marshal(u)
	if err != nil {
		return storage.UploadInfo{}, err
	}
	errs := s.each(ctx, func(_ int, d drive.Drive) error {
		return d.WriteFile(ctx, uploadDir(u.UploadID)+"/upload.json", raw)
	})
	if countNil(errs) < s.writeQuorum() {
		s.removeAll(ctx, uploadDir(u.UploadID))
		return storage.UploadInfo{}, storage.ErrWriteQuorum
	}
	s.upMu.Lock()
	s.uploads[u.UploadID] = u
	s.upMu.Unlock()
	return u.UploadInfo, nil
}

func (s *Set) GetUpload(_ context.Context, bucket, key, id string) (storage.UploadInfo, error) {
	u, err := s.upload(bucket, key, id)
	if err != nil {
		return storage.UploadInfo{}, err
	}
	return u.UploadInfo, nil
}

func (s *Set) PutObjectPart(ctx context.Context, bucket, key, id string, n int, r io.Reader, popts storage.PartOptions) (storage.PartInfo, error) {
	u, err := s.upload(bucket, key, id)
	if err != nil {
		return storage.PartInfo{}, err
	}
	tmp := tmpDir + "/part-" + topology.NewID()
	size, md5hex, dataErrs, err := s.encodeTo(ctx, r, u.EC, tmp)
	if err != nil {
		return storage.PartInfo{}, err
	}
	defer s.removeAll(ctx, tmp)
	pi := objmeta.PartResult(storage.PartInfo{Number: n, Size: size, ETag: md5hex, ModTime: s.now()}, popts)
	unlock, err := s.lock(ctx, bucket, key)
	if err != nil {
		return storage.PartInfo{}, err
	}
	defer unlock()
	if _, err := s.upload(bucket, key, id); err != nil { // completed or aborted meanwhile
		return storage.PartInfo{}, err
	}
	dir := uploadDir(id)
	old, _ := s.readParts(ctx, dir)
	pf := partFile{PartInfo: pi, File: fmt.Sprintf("part-%05d-%s", n, topology.NewID())}
	raw, err := json.Marshal(pf)
	if err != nil {
		return storage.PartInfo{}, err
	}
	errs := s.each(ctx, func(p int, d drive.Drive) error {
		if dataErrs[p] != nil {
			return dataErrs[p]
		}
		if err := d.Rename(ctx, tmp, dir+"/"+pf.File); err != nil {
			return err
		}
		return d.WriteFile(ctx, dir+"/"+partJSON(n), raw)
	})
	_, wq := quorums(u.EC.K, u.EC.M)
	if countNil(errs) < wq {
		return storage.PartInfo{}, storage.ErrWriteQuorum
	}
	if o, ok := old[n]; ok && o.File != pf.File {
		s.removeAll(ctx, dir+"/"+o.File)
	}
	return pi, nil
}

// readParts resolves the part list of an upload by quorum.
func (s *Set) readParts(ctx context.Context, dir string) (map[int]*partFile, error) {
	var mu sync.Mutex
	nums := map[int]bool{}
	errs := s.each(ctx, func(_ int, d drive.Drive) error {
		ents, err := d.List(ctx, dir)
		if err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		for _, e := range ents {
			name := e.Name
			if !strings.HasPrefix(name, "part-") || !strings.HasSuffix(name, ".json") {
				continue
			}
			if n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(name, "part-"), ".json")); err == nil {
				nums[n] = true
			}
		}
		return nil
	})
	if countNil(errs) < s.readQuorum() {
		allMissing := true
		for _, e := range errs {
			if e == nil || !drive.IsNotFound(e) {
				allMissing = false
			}
		}
		if allMissing {
			return nil, storage.ErrUploadNotFound
		}
		return nil, storage.ErrReadQuorum
	}
	out := map[int]*partFile{}
	for n := range nums {
		v := s.vote(ctx, dir+"/"+partJSON(n))
		if v.votes() < s.readQuorum() {
			continue
		}
		var p partFile
		if err := json.Unmarshal(v.raw, &p); err != nil {
			return nil, err
		}
		out[n] = &p
	}
	return out, nil
}

func (s *Set) ListParts(ctx context.Context, bucket, key, id string) ([]storage.PartInfo, error) {
	if _, err := s.upload(bucket, key, id); err != nil {
		return nil, err
	}
	parts, err := s.readParts(ctx, uploadDir(id))
	if err != nil {
		return nil, err
	}
	out := make([]storage.PartInfo, 0, len(parts))
	for _, p := range parts {
		out = append(out, p.PartInfo)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out, nil
}

func (s *Set) ListUploads(ctx context.Context, bucket, prefix string) ([]storage.UploadInfo, error) {
	if s.opts.Distributed {
		var mu sync.Mutex
		ids := map[string]bool{}
		s.each(ctx, func(_ int, d drive.Drive) error {
			ents, err := d.List(ctx, mpDir)
			if err != nil {
				return err
			}
			mu.Lock()
			defer mu.Unlock()
			for _, e := range ents {
				if e.Dir {
					ids[e.Name] = true
				}
			}
			return nil
		})
		var out []storage.UploadInfo
		for id := range ids {
			if u, err := s.readUpload(ctx, id); err == nil && u.Bucket == bucket && strings.HasPrefix(u.Key, prefix) {
				out = append(out, u.UploadInfo)
			}
		}
		return out, nil
	}
	s.upMu.Lock()
	defer s.upMu.Unlock()
	var out []storage.UploadInfo
	for _, u := range s.uploads {
		if u.Bucket == bucket && strings.HasPrefix(u.Key, prefix) {
			out = append(out, u.UploadInfo)
		}
	}
	return out, nil
}

func (s *Set) AbortMultipartUpload(ctx context.Context, bucket, key, id string) error {
	unlock, err := s.lock(ctx, bucket, key)
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := s.upload(bucket, key, id); err != nil {
		return err
	}
	s.upMu.Lock()
	delete(s.uploads, id)
	s.upMu.Unlock()
	s.removeAll(ctx, uploadDir(id))
	return nil
}

func (s *Set) CompleteMultipartUpload(ctx context.Context, bucket, key, id string, req []storage.CompletePart, opts storage.PutOptions) (storage.ObjectInfo, error) {
	b, err := s.getBucket(bucket)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	unlock, err := s.lock(ctx, bucket, key)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	defer unlock()
	u, err := s.upload(bucket, key, id)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	dir := uploadDir(id)
	stored, err := s.readParts(ctx, dir)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	if len(req) == 0 {
		return storage.ObjectInfo{}, storage.ErrInvalidPart
	}
	var (
		refs      []objmeta.PartRef
		md5s      []byte
		size      int64
		partSums  []string
		partSizes []int64
		algo      = u.ChecksumAlgorithm
	)
	for i, cp := range req {
		if i > 0 && cp.Number <= req[i-1].Number {
			return storage.ObjectInfo{}, storage.ErrInvalidPartOrder
		}
		p, ok := stored[cp.Number]
		if !ok || !strings.EqualFold(objmeta.TrimETag(cp.ETag), p.ETag) {
			return storage.ObjectInfo{}, storage.ErrInvalidPart
		}
		for a, v := range cp.Checksums {
			if sv, ok := p.Checksums[a]; ok && sv != v {
				return storage.ObjectInfo{}, storage.ErrInvalidPart
			}
		}
		if i < len(req)-1 && p.Size < storage.MinPartSize {
			return storage.ObjectInfo{}, storage.ErrPartTooSmall
		}
		raw, _ := hex.DecodeString(p.ETag)
		md5s = append(md5s, raw...)
		size += p.Size
		refs = append(refs, objmeta.PartRefOf(p.PartInfo, p.File))
		if algo != "" {
			partSums = append(partSums, p.Checksums[algo])
			partSizes = append(partSizes, p.Size)
		}
	}
	sum := md5.Sum(md5s)
	e := u.EC
	v := objmeta.Version{
		Size:    size,
		ETag:    hex.EncodeToString(sum[:]) + "-" + strconv.Itoa(len(refs)),
		ModTime: s.now(), ContentType: u.ContentType, UserMeta: u.UserMeta, SysMeta: u.SysMeta,
		Multipart: true, Parts: refs, Tags: u.Tags, EC: &e,
		Retention: u.Retention, LegalHold: u.LegalHold,
	}
	v.Replication = opts.ReplicationStatus
	if u.Encryption != nil {
		c := *u.Encryption
		v.Encryption = &c
		var stored int64
		for _, p := range refs {
			stored += p.Size
		}
		v.StoredSize = stored
	}
	if algo != "" {
		typ := u.ChecksumType
		if typ == "" {
			typ = checksum.DefaultType(algo)
		}
		var sumv string
		ok := true
		if typ == checksum.TypeFullObject && u.Encryption != nil {
			// The stored data is ciphertext: combine the checksums of the
			// parts, which were computed from the plaintext as it arrived.
			sumv, ok = checksum.FullObject(algo, partSums, partSizes)
		} else if typ == checksum.TypeFullObject {
			sumv, err = s.fullObjectChecksum(ctx, bucket, key, dir, algo, refs, e)
			if err != nil {
				return storage.ObjectInfo{}, err
			}
		} else {
			sumv, ok = checksum.Composite(algo, partSums)
		}
		if ok {
			if want, declared := opts.WantChecksums[algo]; declared && !checksum.SameObject(want, sumv) {
				return storage.ObjectInfo{}, storage.ErrChecksumMismatch
			}
			v.Checksums = map[string]string{algo: sumv}
			v.ChecksumType = typ
		}
	}
	// Move part files into the object directory under fresh names. A drive
	// that misses a part file gets the metadata only and is healed later.
	var moves []move
	for i := range v.Parts {
		newName := dataPrefix + topology.NewID()
		moves = append(moves, move{src: dir + "/" + v.Parts[i].File, dst: newName})
		v.Parts[i].File = newName
	}
	dataErrs := s.each(ctx, func(_ int, d drive.Drive) error {
		for _, mv := range moves {
			if _, err := d.Stat(ctx, mv.src); err != nil {
				return err
			}
		}
		return nil
	})
	oi, err := s.commitLocked(ctx, b, key, v, opts, moves, dataErrs)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	s.upMu.Lock()
	delete(s.uploads, id)
	s.upMu.Unlock()
	s.removeAll(ctx, dir)
	return oi, nil
}

func (s *Set) fullObjectChecksum(ctx context.Context, bucket, key, dir, algo string, parts []objmeta.PartRef, e objmeta.EC) (string, error) {
	var total int64
	for _, p := range parts {
		total += p.Size
	}
	rd, err := s.newPartsReader(ctx, bucket, key, dir, parts, e, 0, total)
	if err != nil {
		return "", err
	}
	defer rd.Close()
	h := checksum.New(algo)
	if _, err := io.Copy(h, rd); err != nil {
		return "", err
	}
	return checksum.Encode(h), nil
}
