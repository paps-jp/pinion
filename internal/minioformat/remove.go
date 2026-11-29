// SPDX-License-Identifier: MIT OR Apache-2.0

package minioformat

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Writable reports whether every drive of the deployment can be written
// (a takeover usually mounts MinIO's data read-only until the conversion).
func (d *Deployment) Writable() error {
	for _, drive := range d.drives() {
		f, err := os.CreateTemp(drive, ".pinion-write-check-")
		if err != nil {
			return err
		}
		f.Close()
		os.Remove(f.Name())
	}
	return nil
}

// RemoveKey deletes the files MinIO keeps for one key on every drive: its
// xl.meta and the data directories its versions name. Keys stored below it
// (a/b next to a) are left alone; directories that become empty are removed
// up to the bucket directory. Used once the key has been copied elsewhere.
func (d *Deployment) RemoveKey(bucket, key string) error {
	var firstErr error
	keep := func(err error) {
		if err != nil && !errors.Is(err, fs.ErrNotExist) && firstErr == nil {
			firstErr = err
		}
	}
	for _, drive := range d.drives() {
		root := filepath.Join(drive, bucket)
		dir := filepath.Join(root, filepath.FromSlash(key))
		meta := filepath.Join(dir, "xl.meta")
		raw, err := os.ReadFile(meta)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			keep(err)
			continue
		}
		if m, err := ParseXLMeta(raw); err == nil {
			for _, v := range m.Versions {
				if v.DataDir != "" && !strings.ContainsAny(v.DataDir, `/\.`) {
					keep(os.RemoveAll(filepath.Join(dir, v.DataDir)))
				}
			}
		}
		keep(os.Remove(meta))
		// Prune empty directories up to (not including) the bucket.
		for p := dir; p != root && strings.HasPrefix(p, root); p = filepath.Dir(p) {
			if os.Remove(p) != nil {
				break // not empty (other keys below), or gone
			}
		}
	}
	return firstErr
}
