// SPDX-License-Identifier: MIT OR Apache-2.0

package disk

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/paps-jp/pinion/internal/checksum"
	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/storage/objmeta"
	"github.com/paps-jp/pinion/internal/topology"
)

type partFile struct {
	storage.PartInfo
	File string `json:"file"`
}

func (s *Set) uploadDir(id string) string { return filepath.Join(s.mpDir(), id) }

func (s *Set) loadUploads() error {
	ents, err := os.ReadDir(s.mpDir())
	if err != nil {
		return err
	}
	for _, e := range ents {
		raw, err := os.ReadFile(filepath.Join(s.mpDir(), e.Name(), "upload.json"))
		if err != nil {
			_ = os.RemoveAll(filepath.Join(s.mpDir(), e.Name()))
			continue
		}
		var u storage.UploadInfo
		if err := json.Unmarshal(raw, &u); err != nil {
			return fmt.Errorf("corrupt upload %s: %w", e.Name(), err)
		}
		if _, ok := s.buckets[u.Bucket]; !ok {
			_ = os.RemoveAll(filepath.Join(s.mpDir(), e.Name()))
			continue
		}
		s.uploads[u.UploadID] = &u
	}
	return nil
}

func (s *Set) upload(bucket, key, id string) (*storage.UploadInfo, error) {
	s.upMu.Lock()
	defer s.upMu.Unlock()
	u, ok := s.uploads[id]
	if !ok || u.Bucket != bucket || u.Key != key {
		return nil, storage.ErrUploadNotFound
	}
	return u, nil
}

func (s *Set) NewMultipartUpload(_ context.Context, bucket, key string, opts storage.PutOptions) (storage.UploadInfo, error) {
	if _, err := s.getBucket(bucket); err != nil {
		return storage.UploadInfo{}, err
	}
	u := storage.UploadInfo{
		Bucket: bucket, Key: key, UploadID: topology.NewID() + topology.NewID()[:16],
		Initiated: s.now(), ContentType: opts.ContentType,
		UserMeta: opts.UserMeta, SysMeta: opts.SysMeta,
		ChecksumAlgorithm: opts.ChecksumAlgorithm, ChecksumType: opts.ChecksumType, Tags: opts.Tags,
		Retention: opts.Retention, LegalHold: opts.LegalHold, Encryption: opts.Encryption,
	}
	dir := s.uploadDir(u.UploadID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return storage.UploadInfo{}, err
	}
	if err := s.writeJSON(filepath.Join(dir, "upload.json"), u); err != nil {
		return storage.UploadInfo{}, err
	}
	s.upMu.Lock()
	s.uploads[u.UploadID] = &u
	s.upMu.Unlock()
	return u, nil
}

func (s *Set) GetUpload(_ context.Context, bucket, key, id string) (storage.UploadInfo, error) {
	u, err := s.upload(bucket, key, id)
	if err != nil {
		return storage.UploadInfo{}, err
	}
	return *u, nil
}

func (s *Set) PutObjectPart(_ context.Context, bucket, key, id string, n int, r io.Reader, popts storage.PartOptions) (storage.PartInfo, error) {
	if _, err := s.upload(bucket, key, id); err != nil {
		return storage.PartInfo{}, err
	}
	tmp, size, md5hex, err := s.writeTemp(r)
	if err != nil {
		return storage.PartInfo{}, err
	}
	defer os.Remove(tmp)
	pi := objmeta.PartResult(storage.PartInfo{Number: n, Size: size, ETag: md5hex, ModTime: s.now()}, popts)
	l := s.lockFor(bucket, key)
	l.Lock()
	defer l.Unlock()
	if _, err := s.upload(bucket, key, id); err != nil { // completed or aborted meanwhile
		return storage.PartInfo{}, err
	}
	dir := s.uploadDir(id)
	old, _ := readPart(dir, n)
	pf := partFile{PartInfo: pi, File: fmt.Sprintf("part-%05d-%s", n, topology.NewID())}
	if err := renameRetry(tmp, filepath.Join(dir, pf.File)); err != nil {
		return storage.PartInfo{}, err
	}
	if err := s.writeJSON(filepath.Join(dir, fmt.Sprintf("part-%05d.json", n)), pf); err != nil {
		return storage.PartInfo{}, err
	}
	if s.opts.Fsync {
		// The renames of the part and its record: an acknowledged part
		// must survive a crash.
		if err := syncDirs(dir); err != nil {
			return storage.PartInfo{}, err
		}
	}
	if old != nil {
		_ = os.Remove(filepath.Join(dir, old.File))
	}
	return pi, nil
}

func readPart(dir string, n int) (*partFile, error) {
	raw, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("part-%05d.json", n)))
	if err != nil {
		return nil, err
	}
	var p partFile
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

func readParts(dir string) (map[int]*partFile, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, storage.ErrUploadNotFound
		}
		return nil, err
	}
	out := map[int]*partFile{}
	for _, e := range ents {
		name := e.Name()
		if !strings.HasPrefix(name, "part-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(name, "part-"), ".json"))
		if err != nil {
			continue
		}
		p, err := readPart(dir, n)
		if err != nil {
			return nil, err
		}
		out[n] = p
	}
	return out, nil
}

func (s *Set) ListParts(_ context.Context, bucket, key, id string) ([]storage.PartInfo, error) {
	if _, err := s.upload(bucket, key, id); err != nil {
		return nil, err
	}
	parts, err := readParts(s.uploadDir(id))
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

func (s *Set) ListUploads(_ context.Context, bucket, prefix string) ([]storage.UploadInfo, error) {
	s.upMu.Lock()
	defer s.upMu.Unlock()
	var out []storage.UploadInfo
	for _, u := range s.uploads {
		if u.Bucket == bucket && strings.HasPrefix(u.Key, prefix) {
			out = append(out, *u)
		}
	}
	return out, nil
}

func (s *Set) AbortMultipartUpload(_ context.Context, bucket, key, id string) error {
	l := s.lockFor(bucket, key)
	l.Lock()
	defer l.Unlock()
	if _, err := s.upload(bucket, key, id); err != nil {
		return err
	}
	s.upMu.Lock()
	delete(s.uploads, id)
	s.upMu.Unlock()
	return os.RemoveAll(s.uploadDir(id))
}

func (s *Set) CompleteMultipartUpload(_ context.Context, bucket, key, id string, req []storage.CompletePart, opts storage.PutOptions) (storage.ObjectInfo, error) {
	b, err := s.getBucket(bucket)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	l := s.lockFor(bucket, key)
	l.Lock()
	defer l.Unlock()
	u, err := s.upload(bucket, key, id)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	dir := s.uploadDir(id)
	stored, err := readParts(dir)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	if len(req) == 0 {
		return storage.ObjectInfo{}, storage.ErrInvalidPart
	}
	var (
		refs      []partRef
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
	v := version{
		Size:    size,
		ETag:    hex.EncodeToString(sum[:]) + "-" + strconv.Itoa(len(refs)),
		ModTime: s.now(), ContentType: u.ContentType, UserMeta: u.UserMeta, SysMeta: u.SysMeta,
		Multipart: true, Parts: refs, Tags: u.Tags,
		Retention: u.Retention, LegalHold: u.LegalHold,
	}
	encryptedParts(&v, u.Encryption)
	v.Replication = opts.ReplicationStatus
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
			sumv, err = s.fullObjectChecksum(dir, algo, refs)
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
	// Move part files into the object directory under fresh names.
	moves := map[string]string{}
	for i := range v.Parts {
		newName := "d-" + topology.NewID()
		moves[filepath.Join(dir, v.Parts[i].File)] = newName
		v.Parts[i].File = newName
	}
	oi, err := s.commitLocked(b, key, v, opts, moves)
	if err != nil {
		return storage.ObjectInfo{}, err
	}
	s.upMu.Lock()
	delete(s.uploads, id)
	s.upMu.Unlock()
	_ = os.RemoveAll(dir)
	return oi, nil
}

func (s *Set) fullObjectChecksum(dir, algo string, parts []partRef) (string, error) {
	h := checksum.New(algo)
	for _, p := range parts {
		f, err := os.Open(filepath.Join(dir, p.File))
		if err != nil {
			return "", err
		}
		_, err = io.Copy(h, f)
		f.Close()
		if err != nil {
			return "", err
		}
	}
	return checksum.Encode(h), nil
}

// encryptedParts sets the stored and plaintext sizes of an encrypted
// multipart version.
func encryptedParts(v *version, e *storage.Encryption) {
	if e == nil {
		return
	}
	c := *e
	v.Encryption = &c
	var stored int64
	for _, p := range v.Parts {
		stored += p.Size
	}
	v.StoredSize = stored
}
