// SPDX-License-Identifier: MIT OR Apache-2.0

// Package sandbox runs the extractors of complex binary formats (Office,
// PDF) in a worker process: an object that makes a reader crash, hang or
// use too much memory costs that object (skipped as extract-failed), never
// the plugin. The other formats are extracted in the plugin's process.
package sandbox

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"runtime/debug"
	"runtime/metrics"
	"sync"
	"time"

	"github.com/paps-jp/pinion/plugins/search-text/extract"
)

// Defaults.
const (
	DefaultTimeout     = 30 * time.Second
	DefaultMemoryLimit = 1 << 30
	maxFrame           = 128 << 20
)

// ReasonFailed is the skip reason of an object the worker could not
// extract (it crashed, ran out of time or memory).
const ReasonFailed = "extract-failed"

// Pool extracts objects, the isolated formats in a worker process (one at
// a time; the worker is started on demand and again after a failure).
type Pool struct {
	// Command starts the worker (this program with its worker argument).
	Command func() *exec.Cmd
	// Timeout bounds one extraction (default DefaultTimeout).
	Timeout time.Duration
	Log     *slog.Logger

	mu sync.Mutex
	w  *worker
}

type worker struct {
	cmd  *exec.Cmd
	in   io.WriteCloser
	out  *bufio.Reader
	dead chan struct{}
}

func (p *Pool) log() *slog.Logger {
	if p.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return p.Log
}

// Extract is extract.Extract, with the isolated formats read by the
// worker.
func (p *Pool) Extract(contentType, key string, body []byte) ([]extract.Text, error) {
	if k, _ := extract.KindOf(contentType, key); !k.Isolated() {
		return extract.Extract(contentType, key, body)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	ts, err := p.call(contentType, key, body)
	var se *extract.SkipError
	if err != nil && !errors.As(err, &se) {
		p.log().Warn("extraction failed in the worker; the object is skipped", "key", key, "err", err)
		return nil, &extract.SkipError{Reason: ReasonFailed}
	}
	return ts, err
}

func (p *Pool) start() error {
	cmd := p.Command()
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	w := &worker{cmd: cmd, in: in, out: bufio.NewReaderSize(out, 1<<16), dead: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(w.dead)
	}()
	p.w = w
	return nil
}

func (p *Pool) kill() {
	if p.w == nil {
		return
	}
	_ = p.w.cmd.Process.Kill()
	<-p.w.dead
	p.w = nil
}

// Close stops the worker.
func (p *Pool) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.w != nil {
		p.w.in.Close()
		select {
		case <-p.w.dead:
		case <-time.After(2 * time.Second):
			p.kill()
		}
		p.w = nil
	}
}

func (p *Pool) call(contentType, key string, body []byte) ([]extract.Text, error) {
	if p.w == nil {
		if err := p.start(); err != nil {
			return nil, fmt.Errorf("start the extraction worker: %w", err)
		}
	}
	w := p.w
	var req []byte
	req = putStr(req, contentType)
	req = putStr(req, key)
	req = putStr(req, string(body))
	if err := writeFrame(w.in, req); err != nil {
		p.kill()
		return nil, fmt.Errorf("worker: %w", err)
	}
	type result struct {
		b   []byte
		err error
	}
	ch := make(chan result, 1)
	go func() {
		b, err := readFrame(w.out)
		ch <- result{b, err}
	}()
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	select {
	case r := <-ch:
		if r.err != nil {
			p.kill()
			return nil, fmt.Errorf("worker: %w", r.err)
		}
		return decodeResult(r.b)
	case <-time.After(timeout):
		p.kill()
		return nil, fmt.Errorf("worker: no answer within %v", timeout)
	}
}

// Response statuses.
const (
	statusOK   = 0
	statusSkip = 1
	statusErr  = 2
)

func decodeResult(b []byte) ([]extract.Text, error) {
	if len(b) == 0 {
		return nil, errors.New("worker: empty answer")
	}
	st, b := b[0], b[1:]
	switch st {
	case statusSkip:
		s, _, err := getStr(b)
		if err != nil {
			return nil, err
		}
		return nil, &extract.SkipError{Reason: s}
	case statusErr:
		s, _, _ := getStr(b)
		return nil, errors.New(s)
	}
	n, k := binary.Uvarint(b)
	if k <= 0 || n > uint64(len(b)) {
		return nil, errors.New("worker: bad answer")
	}
	b = b[k:]
	out := make([]extract.Text, 0, n)
	for i := uint64(0); i < n; i++ {
		if len(b) == 0 || b[0] >= byte(extract.NumFields) {
			return nil, errors.New("worker: bad answer")
		}
		f := extract.Field(b[0])
		s, rest, err := getStr(b[1:])
		if err != nil {
			return nil, err
		}
		out = append(out, extract.Text{Field: f, S: s})
		b = rest
	}
	return out, nil
}

// Serve is the worker: it reads requests from in, extracts them with fn
// and writes the answers to out, until in ends. memoryLimit bounds the
// heap: past twice the limit the worker exits (the object is skipped).
func Serve(in io.Reader, out io.Writer, fn func(contentType, key string, body []byte) ([]extract.Text, error), memoryLimit int64) error {
	if memoryLimit <= 0 {
		memoryLimit = DefaultMemoryLimit
	}
	debug.SetMemoryLimit(memoryLimit)
	go watchMemory(2 * memoryLimit)
	r := bufio.NewReaderSize(in, 1<<16)
	w := bufio.NewWriter(out)
	for {
		req, err := readFrame(r)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		ct, rest, err1 := getStr(req)
		key, rest, err2 := getStr(rest)
		body, _, err3 := getStr(rest)
		var resp []byte
		if err := errors.Join(err1, err2, err3); err != nil {
			resp = putStr([]byte{statusErr}, "bad request")
		} else {
			resp = answer(fn, ct, key, []byte(body))
		}
		if err := writeFrame(w, resp); err != nil {
			return err
		}
		if err := w.Flush(); err != nil {
			return err
		}
	}
}

func answer(fn func(string, string, []byte) ([]extract.Text, error), ct, key string, body []byte) (resp []byte) {
	defer func() {
		if r := recover(); r != nil {
			resp = putStr([]byte{statusErr}, fmt.Sprintf("panic: %v", r))
		}
	}()
	ts, err := fn(ct, key, body)
	var se *extract.SkipError
	switch {
	case errors.As(err, &se):
		return putStr([]byte{statusSkip}, se.Reason)
	case err != nil:
		return putStr([]byte{statusErr}, err.Error())
	}
	resp = append([]byte{statusOK}, binary.AppendUvarint(nil, uint64(len(ts)))...)
	for _, t := range ts {
		resp = append(resp, byte(t.Field))
		resp = putStr(resp, t.S)
	}
	return resp
}

// watchMemory ends the worker when its heap grows past limit.
func watchMemory(limit int64) {
	s := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	for range time.Tick(50 * time.Millisecond) {
		metrics.Read(s)
		if s[0].Value.Kind() == metrics.KindUint64 && int64(s[0].Value.Uint64()) > limit {
			fmt.Fprintln(os.Stderr, "pinion-search-text extract worker: memory limit exceeded")
			os.Exit(70)
		}
	}
}

func putStr(b []byte, s string) []byte {
	b = binary.AppendUvarint(b, uint64(len(s)))
	return append(b, s...)
}

func getStr(b []byte) (string, []byte, error) {
	n, k := binary.Uvarint(b)
	if k <= 0 || n > uint64(len(b)-k) {
		return "", nil, errors.New("truncated")
	}
	return string(b[k : k+int(n)]), b[k+int(n):], nil
}

func writeFrame(w io.Writer, b []byte) error {
	var h [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(h[:], uint64(len(b)))
	if _, err := w.Write(h[:n]); err != nil {
		return err
	}
	_, err := w.Write(b)
	return err
}

func readFrame(r *bufio.Reader) ([]byte, error) {
	n, err := binary.ReadUvarint(r)
	if err != nil {
		return nil, err
	}
	if n > maxFrame {
		return nil, errors.New("frame too large")
	}
	b := make([]byte, n)
	_, err = io.ReadFull(r, b)
	return b, err
}
