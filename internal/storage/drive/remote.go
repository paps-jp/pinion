// SPDX-License-Identifier: MIT OR Apache-2.0

package drive

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/proto"
	"github.com/paps-jp/pinion/internal/rpc"
)

// Drive RPC methods (service pinion.storage.v1.Drive, see
// proto/pinion/storage/v1/drive.proto).
const (
	mReadFile  = "/pinion.storage.v1.Drive/ReadFile"
	mWriteFile = "/pinion.storage.v1.Drive/WriteFile"
	mCreate    = "/pinion.storage.v1.Drive/Create"
	mOpen      = "/pinion.storage.v1.Drive/Open"
	mRename    = "/pinion.storage.v1.Drive/Rename"
	mRemove    = "/pinion.storage.v1.Drive/Remove"
	mList      = "/pinion.storage.v1.Drive/List"
	mStat      = "/pinion.storage.v1.Drive/Stat"
	mInfo      = "/pinion.storage.v1.Drive/Info"
)

// chunkSize is the size of data messages in streams.
const chunkSize = 1 << 20

// request is the common request message of the Drive service.
type request struct {
	Drive string // drive path on the owning node
	Path  string
	Dst   string
	Data  []byte
	Off   int64
	N     int64
}

func (r request) encode() []byte {
	e := proto.NewEncoder(64 + len(r.Data))
	e.String(1, r.Drive)
	e.String(2, r.Path)
	e.String(3, r.Dst)
	e.BytesField(4, r.Data)
	e.Int64(5, r.Off)
	e.Int64(6, r.N)
	return e.Bytes()
}

func decodeRequest(b []byte) (request, error) {
	var r request
	err := proto.Decode(b, func(f proto.Field) error {
		switch f.Num {
		case 1:
			r.Drive = f.String()
		case 2:
			r.Path = f.String()
		case 3:
			r.Dst = f.String()
		case 4:
			r.Data = f.B
		case 5:
			r.Off = f.Int64()
		case 6:
			r.N = f.Int64()
		}
		return nil
	})
	return r, err
}

func dataMsg(b []byte) []byte {
	e := proto.NewEncoder(len(b) + 8)
	e.BytesField(1, b)
	return e.Bytes()
}

func decodeData(m []byte) ([]byte, error) {
	var out []byte
	err := proto.Decode(m, func(f proto.Field) error {
		if f.Num == 1 {
			out = f.B
		}
		return nil
	})
	return out, err
}

// toStatus converts a drive error to an RPC status.
func toStatus(err error) error {
	switch {
	case err == nil:
		return nil
	case IsNotFound(err):
		return rpc.Errorf(rpc.NotFound, "%v", err)
	case errors.Is(err, ErrOffline):
		return rpc.Errorf(rpc.Unavailable, "%v", err)
	}
	return rpc.Errorf(rpc.Internal, "%v", err)
}

// fromStatus converts an RPC error back to a drive error.
func fromStatus(err error) error {
	if err == nil {
		return nil
	}
	switch rpc.Code(err) {
	case rpc.NotFound:
		return fmt.Errorf("%w: %v", ErrNotFound, err)
	case rpc.Unavailable, rpc.DeadlineExceeded, rpc.Unauthenticated:
		return fmt.Errorf("%w: %v", ErrOffline, err)
	}
	return err
}

// ---------------------------------------------------------------- service

// Service exposes local drives over RPC.
type Service struct {
	mu     sync.RWMutex
	drives map[string]Drive
}

// NewService returns a service for the given drives, keyed by their path as
// written in the cluster's endpoint list.
func NewService(drives map[string]Drive) *Service { return &Service{drives: drives} }

// Set replaces a drive (e.g. to wrap it for chaos testing).
func (s *Service) Set(path string, d Drive) {
	s.mu.Lock()
	s.drives[path] = d
	s.mu.Unlock()
}

func (s *Service) drive(name string) (Drive, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	d, ok := s.drives[name]
	if !ok {
		// Not NotFound: a misconfigured node must not look like an empty drive.
		return nil, rpc.Errorf(9, "this node has no drive %q (check that every node uses the same endpoint list)", name)
	}
	return d, nil
}

// Register installs the Drive methods on srv.
func (s *Service) Register(srv *rpc.Server) {
	unary := func(m string, fn func(ctx context.Context, d Drive, r request) ([]byte, error)) {
		srv.Unary(m, func(ctx context.Context, raw []byte) ([]byte, error) {
			r, err := decodeRequest(raw)
			if err != nil {
				return nil, rpc.Errorf(rpc.InvalidArgument, "%v", err)
			}
			d, err := s.drive(r.Drive)
			if err != nil {
				return nil, err
			}
			out, err := fn(ctx, d, r)
			return out, toStatus(err)
		})
	}
	unary(mReadFile, func(ctx context.Context, d Drive, r request) ([]byte, error) {
		b, err := d.ReadFile(ctx, r.Path)
		if err != nil {
			return nil, err
		}
		e := proto.NewEncoder(len(b) + 8)
		e.BytesAlways(1, b)
		return e.Bytes(), nil
	})
	unary(mWriteFile, func(ctx context.Context, d Drive, r request) ([]byte, error) {
		return nil, d.WriteFile(ctx, r.Path, r.Data)
	})
	unary(mRename, func(ctx context.Context, d Drive, r request) ([]byte, error) {
		return nil, d.Rename(ctx, r.Path, r.Dst)
	})
	unary(mRemove, func(ctx context.Context, d Drive, r request) ([]byte, error) {
		return nil, d.Remove(ctx, r.Path)
	})
	unary(mList, func(ctx context.Context, d Drive, r request) ([]byte, error) {
		ents, err := d.List(ctx, r.Path)
		if err != nil {
			return nil, err
		}
		e := proto.NewEncoder(32 * len(ents))
		for _, en := range ents {
			e.Message(1, func(m *proto.Encoder) {
				m.String(1, en.Name)
				m.Bool(2, en.Dir)
			})
		}
		return e.Bytes(), nil
	})
	unary(mStat, func(ctx context.Context, d Drive, r request) ([]byte, error) {
		fi, err := d.Stat(ctx, r.Path)
		if err != nil {
			return nil, err
		}
		e := proto.NewEncoder(32)
		e.Int64(1, fi.Size)
		e.Int64(2, fi.ModTime.UnixNano())
		e.Bool(3, fi.Dir)
		return e.Bytes(), nil
	})
	unary(mInfo, func(ctx context.Context, d Drive, r request) ([]byte, error) {
		info, err := d.Info(ctx)
		if err != nil {
			return nil, err
		}
		e := proto.NewEncoder(64)
		e.String(1, info.Endpoint)
		e.Uint64(2, info.Total)
		e.Uint64(3, info.Free)
		e.Bool(4, info.Online)
		return e.Bytes(), nil
	})
	srv.Handle(mOpen, func(st *rpc.Stream) error {
		raw, err := st.Recv()
		if err != nil {
			return rpc.Errorf(rpc.InvalidArgument, "missing request")
		}
		r, err := decodeRequest(raw)
		if err != nil {
			return rpc.Errorf(rpc.InvalidArgument, "%v", err)
		}
		d, err := s.drive(r.Drive)
		if err != nil {
			return err
		}
		rd, err := d.Open(st.Context(), r.Path, r.Off, r.N)
		if err != nil {
			return toStatus(err)
		}
		defer rd.Close()
		buf := make([]byte, chunkSize)
		for {
			n, err := io.ReadFull(rd, buf)
			if n > 0 {
				if serr := st.Send(dataMsg(buf[:n])); serr != nil {
					return serr
				}
			}
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				return nil
			}
			if err != nil {
				return toStatus(err)
			}
		}
	})
	srv.Handle(mCreate, func(st *rpc.Stream) error {
		raw, err := st.Recv()
		if err != nil {
			return rpc.Errorf(rpc.InvalidArgument, "missing request")
		}
		r, err := decodeRequest(raw)
		if err != nil {
			return rpc.Errorf(rpc.InvalidArgument, "%v", err)
		}
		d, err := s.drive(r.Drive)
		if err != nil {
			return err
		}
		w, err := d.Create(st.Context(), r.Path)
		if err != nil {
			return toStatus(err)
		}
		for {
			m, err := st.Recv()
			if err == io.EOF {
				break
			}
			if err != nil {
				w.Close()
				_ = d.Remove(context.Background(), r.Path)
				return rpc.Errorf(rpc.Canceled, "upload interrupted: %v", err)
			}
			b, err := decodeData(m)
			if err == nil {
				_, err = w.Write(b)
			}
			if err != nil {
				w.Close()
				_ = d.Remove(context.Background(), r.Path)
				return toStatus(err)
			}
		}
		if err := w.Close(); err != nil {
			return toStatus(err)
		}
		return st.Send(nil)
	})
}

// ---------------------------------------------------------------- client

// Remote is a drive on another node.
type Remote struct {
	c        *rpc.Client
	path     string
	endpoint string

	mu        sync.Mutex
	downUntil time.Time
}

// offlineBackoff is how long a failed node is reported offline without
// trying to reach it.
const offlineBackoff = time.Second

// NewRemote returns the drive at path on the node reached by c.
func NewRemote(c *rpc.Client, path string) *Remote {
	return &Remote{c: c, path: path, endpoint: c.Base() + path}
}

func (d *Remote) String() string { return d.endpoint }

func (d *Remote) check() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if time.Now().Before(d.downUntil) {
		return fmt.Errorf("%w: %s (node unreachable)", ErrOffline, d.endpoint)
	}
	return nil
}

func (d *Remote) result(err error) error {
	err = fromStatus(err)
	if errors.Is(err, ErrOffline) {
		d.mu.Lock()
		d.downUntil = time.Now().Add(offlineBackoff)
		d.mu.Unlock()
	}
	return err
}

func (d *Remote) unary(ctx context.Context, m string, r request) ([]byte, error) {
	if err := d.check(); err != nil {
		return nil, err
	}
	r.Drive = d.path
	resp, err := d.c.Unary(ctx, m, r.encode())
	return resp, d.result(err)
}

func (d *Remote) ReadFile(ctx context.Context, p string) ([]byte, error) {
	resp, err := d.unary(ctx, mReadFile, request{Path: p})
	if err != nil {
		return nil, err
	}
	b, err := decodeData(resp)
	if b == nil {
		b = []byte{}
	}
	return b, err
}

func (d *Remote) WriteFile(ctx context.Context, p string, data []byte) error {
	_, err := d.unary(ctx, mWriteFile, request{Path: p, Data: data})
	return err
}

func (d *Remote) Rename(ctx context.Context, src, dst string) error {
	_, err := d.unary(ctx, mRename, request{Path: src, Dst: dst})
	return err
}

func (d *Remote) Remove(ctx context.Context, p string) error {
	_, err := d.unary(ctx, mRemove, request{Path: p})
	return err
}

func (d *Remote) List(ctx context.Context, dir string) ([]Entry, error) {
	resp, err := d.unary(ctx, mList, request{Path: dir})
	if err != nil {
		return nil, err
	}
	out := []Entry{}
	err = proto.Decode(resp, func(f proto.Field) error {
		if f.Num != 1 {
			return nil
		}
		var en Entry
		if err := proto.Decode(f.B, func(g proto.Field) error {
			switch g.Num {
			case 1:
				en.Name = g.String()
			case 2:
				en.Dir = g.Bool()
			}
			return nil
		}); err != nil {
			return err
		}
		out = append(out, en)
		return nil
	})
	return out, err
}

func (d *Remote) Stat(ctx context.Context, p string) (FileInfo, error) {
	resp, err := d.unary(ctx, mStat, request{Path: p})
	if err != nil {
		return FileInfo{}, err
	}
	var fi FileInfo
	err = proto.Decode(resp, func(f proto.Field) error {
		switch f.Num {
		case 1:
			fi.Size = f.Int64()
		case 2:
			fi.ModTime = time.Unix(0, f.Int64())
		case 3:
			fi.Dir = f.Bool()
		}
		return nil
	})
	return fi, err
}

func (d *Remote) Info(ctx context.Context) (Info, error) {
	resp, err := d.unary(ctx, mInfo, request{})
	if err != nil {
		return Info{Endpoint: d.endpoint}, err
	}
	info := Info{Endpoint: d.endpoint}
	err = proto.Decode(resp, func(f proto.Field) error {
		switch f.Num {
		case 2:
			info.Total = f.U
		case 3:
			info.Free = f.U
		case 4:
			info.Online = f.Bool()
		}
		return nil
	})
	return info, err
}

type remoteReader struct {
	d   *Remote
	ss  *rpc.ServerStream
	buf []byte
	err error
}

func (r *remoteReader) Read(p []byte) (int, error) {
	for len(r.buf) == 0 {
		if r.err != nil {
			return 0, r.err
		}
		m, err := r.ss.Recv()
		if err != nil {
			if err != io.EOF {
				err = r.d.result(err)
			}
			r.err = err
			continue
		}
		b, err := decodeData(m)
		if err != nil {
			r.err = err
			continue
		}
		r.buf = b
	}
	n := copy(p, r.buf)
	r.buf = r.buf[n:]
	return n, nil
}

func (r *remoteReader) Close() error { return r.ss.Close() }

func (d *Remote) Open(ctx context.Context, p string, off, n int64) (io.ReadCloser, error) {
	if err := d.check(); err != nil {
		return nil, err
	}
	ss, err := d.c.RecvStream(ctx, mOpen, request{Drive: d.path, Path: p, Off: off, N: n}.encode())
	if err != nil {
		return nil, d.result(err)
	}
	return &remoteReader{d: d, ss: ss}, nil
}

type remoteWriter struct {
	d  *Remote
	cs *rpc.ClientStream
}

func (w *remoteWriter) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		n := min(len(p), chunkSize)
		if err := w.cs.Send(dataMsg(p[:n])); err != nil {
			return total, w.d.result(err)
		}
		total += n
		p = p[n:]
	}
	return total, nil
}

func (w *remoteWriter) Close() error {
	_, err := w.cs.CloseAndRecv()
	return w.d.result(err)
}

func (d *Remote) Create(ctx context.Context, p string) (io.WriteCloser, error) {
	if err := d.check(); err != nil {
		return nil, err
	}
	cs, err := d.c.SendStream(ctx, mCreate)
	if err != nil {
		return nil, d.result(err)
	}
	if err := cs.Send(request{Drive: d.path, Path: p}.encode()); err != nil {
		cs.Abort(err)
		return nil, d.result(err)
	}
	return &remoteWriter{d: d, cs: cs}, nil
}
