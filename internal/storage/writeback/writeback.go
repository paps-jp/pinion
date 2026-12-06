// SPDX-License-Identifier: MIT OR Apache-2.0

// Package writeback starts writing a file's data to disk while the file is
// still being written, so that the fsync at its end has little left to do.
//
// A server that fsyncs each object before answering otherwise lets the
// whole object pile up in the page cache and then waits for all of it at
// once: the disk idles while the body arrives, and the network idles while
// the disk writes. On Linux, Writer asks the kernel to start the write-back
// of every Stride bytes as soon as they are written (sync_file_range(2)
// with SYNC_FILE_RANGE_WRITE, which does not wait and gives no durability
// by itself); the final fsync still makes the file durable. Elsewhere it
// only writes.
package writeback

import "os"

// Stride is how much data is written before its write-back is started.
const Stride = 1 << 20

// Writer writes to a file and starts the write-back of what it wrote.
type Writer struct {
	f       *os.File
	off     int64 // bytes written
	started int64 // bytes whose write-back has been started
}

// New returns a Writer for f, which is written from its start.
func New(f *os.File) *Writer { return &Writer{f: f} }

// Write writes p to the file. A failure to start the write-back is ignored:
// the final fsync reports any error of the data.
func (w *Writer) Write(p []byte) (int, error) {
	n, err := w.f.Write(p)
	w.off += int64(n)
	if w.off-w.started >= Stride {
		start(w.f, w.started, w.off-w.started)
		w.started = w.off
	}
	return n, err
}
