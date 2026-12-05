// SPDX-License-Identifier: MIT OR Apache-2.0

package disk

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/storage/objmeta"
)

var _ storage.Healer = (*Set)(nil)

// Heal verifies the stored data of a single drive. There is no redundancy to
// repair from, so damage is only reported (state "damaged"). The normal check
// compares file sizes; Deep recomputes the MD5 of every data file and compares
// it with the part ETag.
func (s *Set) Heal(ctx context.Context, o storage.HealOptions, fn func(storage.HealItem)) error {
	s.mu.RLock()
	var names []string
	for name := range s.buckets {
		if o.Bucket == "" || o.Bucket == name {
			names = append(names, name)
		}
	}
	s.mu.RUnlock()
	if o.Bucket != "" && len(names) == 0 {
		return storage.ErrBucketNotFound
	}
	sort.Strings(names)
	for _, name := range names {
		b, err := s.getBucket(name)
		if err != nil {
			continue
		}
		after := ""
		for {
			es, err := b.idx.List(o.Prefix, after, 1000, true)
			if err != nil {
				return err
			}
			if len(es) == 0 {
				break
			}
			for _, e := range es {
				if err := ctx.Err(); err != nil {
					return err
				}
				fn(s.verifyKey(name, e.Key, o.Deep))
				after = e.Key
			}
		}
	}
	return nil
}

func (s *Set) verifyKey(bucketName, key string, deep bool) storage.HealItem {
	it := storage.HealItem{Bucket: bucketName, Key: key, State: storage.HealOK}
	dir := s.objDir(bucketName, key)
	b, err := s.getBucket(bucketName)
	var m *objMeta
	ok := false
	if err == nil {
		m, ok, err = s.readKey(b, key)
	}
	if err == nil && !ok {
		err = fs.ErrNotExist
	}
	if err != nil {
		it.State, it.Detail = storage.HealDamaged, "metadata unreadable: "+err.Error()
		return it
	}
	var problems []string
	for _, v := range m.Versions {
		// Parts copied from MinIO before v1.0.0-rc.9 have no ETag: their
		// MD5s are checked together against the multipart ETag
		// (MD5 of the part MD5s, "-", part count) instead.
		var sums []byte
		unknown := 0
		if v.IsInline() {
			if _, err := v.InlineData(); err != nil {
				problems = append(problems, err.Error())
			}
			continue
		}
		for _, p := range v.Parts {
			path := filepath.Join(dir, p.File)
			fi, err := os.Stat(path)
			if err != nil {
				problems = append(problems, fmt.Sprintf("version %s part %d: data file missing", v.VersionID, p.N))
				continue
			}
			if fi.Size() != p.Size {
				problems = append(problems, fmt.Sprintf("version %s part %d: size %d, expected %d", v.VersionID, p.N, fi.Size(), p.Size))
				continue
			}
			if !deep || v.Encryption != nil {
				// Encrypted data is authenticated (AES-GCM) when it is read.
				continue
			}
			f, err := os.Open(path)
			if err != nil {
				problems = append(problems, fmt.Sprintf("version %s part %d: %v", v.VersionID, p.N, err))
				continue
			}
			h := md5.New()
			_, err = io.Copy(h, f)
			f.Close()
			if err != nil {
				problems = append(problems, fmt.Sprintf("version %s part %d: %v", v.VersionID, p.N, err))
				continue
			}
			sum := h.Sum(nil)
			sums = append(sums, sum...)
			if p.ETag == "" {
				unknown++
				continue
			}
			if got := hex.EncodeToString(sum); !strings.EqualFold(got, p.ETag) {
				problems = append(problems, fmt.Sprintf("version %s part %d: content does not match its MD5 (bitrot)", v.VersionID, p.N))
			}
		}
		if unknown > 0 && len(sums) == md5.Size*len(v.Parts) {
			got := hex.EncodeToString(sums)
			if v.Multipart {
				whole := md5.Sum(sums)
				got = fmt.Sprintf("%s-%d", hex.EncodeToString(whole[:]), len(v.Parts))
			}
			if !strings.EqualFold(objmeta.TrimETag(v.ETag), got) {
				problems = append(problems, fmt.Sprintf("version %s: content does not match its ETag (bitrot)", v.VersionID))
			}
		}
	}
	if len(problems) > 0 {
		it.State = storage.HealDamaged
		it.Drives = []string{s.root}
		it.Detail = strings.Join(problems, "; ") + " (single drive: restore from a copy)"
	}
	return it
}
