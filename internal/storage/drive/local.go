// SPDX-License-Identifier: MIT OR Apache-2.0

package drive

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/metrics"
	"github.com/paps-jp/pinion/internal/storage/writeback"
)

// Local is a drive on a local directory.
type Local struct {
	root  string
	fsync bool

	// Identity checking: once SetIdentity is called, every operation
	// verifies (at most once per identityTTL) that the directory still holds
	// the expected format, so a wiped or swapped disk is reported offline
	// instead of silently receiving writes.
	mu        sync.Mutex
	id        string
	checked   time.Time
	identErr  error
	identPath string
}

const identityTTL = time.Second

// NewLocal returns a drive rooted at dir (created if missing).
func NewLocal(dir string, fsync bool) (*Local, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return nil, err
	}
	return &Local{root: abs, fsync: fsync}, nil
}

// Root returns the absolute root directory.
func (d *Local) Root() string { return d.root }

func (d *Local) String() string { return d.root }

// SetIdentity makes the drive check that the JSON file at path (relative,
// e.g. ".pinion.sys/format.json") has "driveId" == id. An empty id disables
// the check.
func (d *Local) SetIdentity(path, id string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.identPath, d.id, d.checked, d.identErr = path, id, time.Time{}, nil
}

func (d *Local) checkIdentity() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.id == "" {
		return nil
	}
	if time.Since(d.checked) < identityTTL {
		return d.identErr
	}
	d.checked = time.Now()
	raw, err := os.ReadFile(filepath.Join(d.root, filepath.FromSlash(d.identPath)))
	var f struct {
		DriveID string `json:"driveId"`
	}
	switch {
	case err != nil:
		d.identErr = fmt.Errorf("%w: %s has no format file (wiped or replaced disk; restart the server to format and heal it)", ErrOffline, d.root)
	case json.Unmarshal(raw, &f) != nil || f.DriveID != d.id:
		d.identErr = fmt.Errorf("%w: %s holds a different drive (expected %s)", ErrOffline, d.root, d.id)
	default:
		d.identErr = nil
	}
	return d.identErr
}

func (d *Local) abs(p string) (string, error) {
	if strings.Contains(p, "\\") {
		return "", fmt.Errorf("invalid drive path %q", p)
	}
	// Cleaning against "/" removes any ".." that would escape the root.
	c := path.Clean("/" + p)
	return filepath.Join(d.root, filepath.FromSlash(c[1:])), nil
}

func wrap(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %v", ErrNotFound, err)
	}
	return err
}

func (d *Local) ReadFile(_ context.Context, p string) ([]byte, error) {
	if err := d.checkIdentity(); err != nil {
		return nil, err
	}
	a, err := d.abs(p)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(a)
	return b, wrap(err)
}

func tmpSuffix() string {
	var b [8]byte
	rand.Read(b[:])
	return ".tmp-" + hex.EncodeToString(b[:])
}

func (d *Local) WriteFile(_ context.Context, p string, data []byte) error {
	if err := d.checkIdentity(); err != nil {
		return err
	}
	a, err := d.abs(p)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(a), 0o755); err != nil {
		return err
	}
	tmp := a + tmpSuffix()
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if d.fsync {
		if err := f.Sync(); err != nil {
			f.Close()
			os.Remove(tmp)
			return err
		}
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := renameRetry(tmp, a); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

type localFile struct {
	f     *os.File
	w     io.Writer // f, or a writeback.Writer for it with fsync
	fsync bool
}

func (w *localFile) Write(p []byte) (int, error) { return w.w.Write(p) }

func (w *localFile) Close() error {
	if w.fsync {
		if err := w.f.Sync(); err != nil {
			w.f.Close()
			return err
		}
	}
	return w.f.Close()
}

func (d *Local) Create(_ context.Context, p string) (io.WriteCloser, error) {
	if err := d.checkIdentity(); err != nil {
		return nil, err
	}
	a, err := d.abs(p)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(a), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(a, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, err
	}
	lf := &localFile{f: f, w: f, fsync: d.fsync}
	if d.fsync {
		lf.w = writeback.New(f) // the disk writes while the shard is written
	}
	return lf, nil
}

type section struct {
	io.Reader
	f *os.File
}

func (s section) Close() error { return s.f.Close() }

func (d *Local) Open(_ context.Context, p string, off, n int64) (io.ReadCloser, error) {
	if err := d.checkIdentity(); err != nil {
		return nil, err
	}
	a, err := d.abs(p)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(a)
	if err != nil {
		return nil, wrap(err)
	}
	if n < 0 {
		if off > 0 {
			if _, err := f.Seek(off, io.SeekStart); err != nil {
				f.Close()
				return nil, err
			}
		}
		return f, nil
	}
	return section{Reader: io.NewSectionReader(f, off, n), f: f}, nil
}

func (d *Local) Rename(_ context.Context, src, dst string) error {
	if err := d.checkIdentity(); err != nil {
		return err
	}
	as, err := d.abs(src)
	if err != nil {
		return err
	}
	ad, err := d.abs(dst)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(ad), 0o755); err != nil {
		return err
	}
	return wrap(renameRetry(as, ad))
}

func (d *Local) Remove(_ context.Context, p string) error {
	if err := d.checkIdentity(); err != nil {
		return err
	}
	a, err := d.abs(p)
	if err != nil {
		return err
	}
	if a == d.root {
		return errors.New("refusing to remove the drive root")
	}
	err = os.RemoveAll(a)
	if err != nil && runtime.GOOS == "windows" {
		// A reader may still hold a file open; retry briefly.
		for i := 0; i < 10 && err != nil; i++ {
			time.Sleep(time.Duration(i+1) * 5 * time.Millisecond)
			err = os.RemoveAll(a)
		}
	}
	return err
}

func (d *Local) List(_ context.Context, dir string) ([]Entry, error) {
	if err := d.checkIdentity(); err != nil {
		return nil, err
	}
	a, err := d.abs(dir)
	if err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(a)
	if err != nil {
		return nil, wrap(err)
	}
	out := make([]Entry, 0, len(ents))
	for _, e := range ents {
		out = append(out, Entry{Name: e.Name(), Dir: e.IsDir()})
	}
	return out, nil
}

func (d *Local) Stat(_ context.Context, p string) (FileInfo, error) {
	if err := d.checkIdentity(); err != nil {
		return FileInfo{}, err
	}
	a, err := d.abs(p)
	if err != nil {
		return FileInfo{}, err
	}
	fi, err := os.Stat(a)
	if err != nil {
		return FileInfo{}, wrap(err)
	}
	return FileInfo{Size: fi.Size(), ModTime: fi.ModTime(), Dir: fi.IsDir()}, nil
}

func (d *Local) Info(context.Context) (Info, error) {
	if err := d.checkIdentity(); err != nil {
		return Info{Endpoint: d.root}, err
	}
	total, free, err := metrics.DiskUsage(d.root)
	if err != nil {
		return Info{Endpoint: d.root}, err
	}
	return Info{Endpoint: d.root, Total: total, Free: free, Online: true}, nil
}

// renameRetry renames, retrying briefly on Windows where a concurrent reader
// holding the target open causes a transient sharing violation.
func renameRetry(src, dst string) error {
	var err error
	for i := 0; i < 20; i++ {
		err = os.Rename(src, dst)
		if err == nil || runtime.GOOS != "windows" || errors.Is(err, fs.ErrNotExist) {
			return err
		}
		time.Sleep(time.Duration(i+1) * 5 * time.Millisecond)
	}
	return err
}
