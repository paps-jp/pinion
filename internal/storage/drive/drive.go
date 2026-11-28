// SPDX-License-Identifier: MIT OR Apache-2.0

// Package drive abstracts one storage drive as a small set of file
// operations. Erasure sets are built on Drives, so the same set code runs on
// local directories, drives of other nodes (over the internal RPC) and
// fault-injecting wrappers used by `pinion chaos`.
//
// Paths are slash-separated and relative to the drive root; they never
// contain ".." elements.
package drive

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"time"
)

// Errors returned by drives. Implementations wrap them so errors.Is works.
var (
	// ErrNotFound reports a missing file or directory (fs.ErrNotExist matches).
	ErrNotFound = notFound{}
	// ErrOffline reports a drive that cannot be reached or is failed.
	ErrOffline = errors.New("drive offline")
	// ErrCorrupt reports data that fails an integrity check.
	ErrCorrupt = errors.New("drive data corrupt")
)

type notFound struct{}

func (notFound) Error() string        { return "file not found" }
func (notFound) Is(target error) bool { return target == fs.ErrNotExist }

// Entry is one directory entry.
type Entry struct {
	Name string
	Dir  bool
}

// FileInfo describes a file.
type FileInfo struct {
	Size    int64
	ModTime time.Time
	Dir     bool
}

// Info describes the drive.
type Info struct {
	Endpoint string `json:"endpoint"`
	Total    uint64 `json:"total"`
	Free     uint64 `json:"free"`
	Online   bool   `json:"online"`
}

// Drive is one storage location.
type Drive interface {
	// String returns the endpoint (a path or a URL).
	String() string

	// ReadFile returns the content of a small file.
	ReadFile(ctx context.Context, path string) ([]byte, error)
	// WriteFile atomically replaces a small file (temp file + rename),
	// creating parent directories.
	WriteFile(ctx context.Context, path string, data []byte) error
	// Create opens a new file for streaming writes, creating parent
	// directories. The data is durable once Close returns nil.
	Create(ctx context.Context, path string) (io.WriteCloser, error)
	// Open reads n bytes starting at off (n < 0 reads to the end).
	Open(ctx context.Context, path string, off, n int64) (io.ReadCloser, error)
	// Rename moves a file or directory, creating the parent of dst and
	// replacing dst if it is a file.
	Rename(ctx context.Context, src, dst string) error
	// Remove deletes a file or a directory tree; a missing path is not an
	// error.
	Remove(ctx context.Context, path string) error
	// List returns the entries of a directory (ErrNotFound if missing).
	List(ctx context.Context, dir string) ([]Entry, error)
	// Stat describes a file or directory.
	Stat(ctx context.Context, path string) (FileInfo, error)
	// Info reports capacity and health.
	Info(ctx context.Context) (Info, error)
}

// IsNotFound reports whether err is a not-found error.
func IsNotFound(err error) bool { return errors.Is(err, fs.ErrNotExist) }
