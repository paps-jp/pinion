// SPDX-License-Identifier: MIT OR Apache-2.0

package raft

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/paps-jp/pinion/internal/proto"
)

// FileStorage persists a node's Raft state in a directory:
//
//	state     hard state (term, vote, commit), replaced atomically
//	log       append-only records: length (4) | CRC-32C (4) | entry
//	snapshot  latest snapshot, replaced atomically
//
// A record with a higher or equal index than an earlier one replaces it and
// everything after it (log truncation is appended, not rewritten). A torn
// record at the end (crash during a write) is discarded.
type FileStorage struct {
	dir  string
	log  *os.File
	sync bool
}

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// OpenStorage opens (or creates) the storage in dir.
func OpenStorage(dir string, fsync bool) (*FileStorage, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &FileStorage{dir: dir, sync: fsync}, nil
}

// Load returns the persisted state.
func (s *FileStorage) Load() (HardState, *Snapshot, []Entry, error) {
	var hs HardState
	if raw, err := os.ReadFile(filepath.Join(s.dir, "state")); err == nil {
		err = proto.Decode(raw, func(f proto.Field) error {
			switch f.Num {
			case 1:
				hs.Term = f.U
			case 2:
				hs.Vote = f.String()
			case 3:
				hs.Commit = f.U
			}
			return nil
		})
		if err != nil {
			return hs, nil, nil, fmt.Errorf("raft state: %w", err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return hs, nil, nil, err
	}
	var snap *Snapshot
	if raw, err := os.ReadFile(filepath.Join(s.dir, "snapshot")); err == nil {
		if snap, err = DecodeSnapshot(raw); err != nil {
			return hs, nil, nil, fmt.Errorf("raft snapshot: %w", err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return hs, nil, nil, err
	}
	f, err := os.OpenFile(filepath.Join(s.dir, "log"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return hs, nil, nil, err
	}
	var ents []Entry
	r := bufio.NewReader(f)
	var good int64
	for {
		var hdr [8]byte
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			break
		}
		n := binary.LittleEndian.Uint32(hdr[:4])
		if n > 256<<20 {
			break
		}
		buf := make([]byte, n)
		if _, err := io.ReadFull(r, buf); err != nil {
			break
		}
		if crc32.Checksum(buf, castagnoli) != binary.LittleEndian.Uint32(hdr[4:]) {
			break
		}
		e, err := DecodeEntry(buf)
		if err != nil {
			break
		}
		good += int64(8 + n)
		// Truncate on overwrite.
		for len(ents) > 0 && ents[len(ents)-1].Index >= e.Index {
			ents = ents[:len(ents)-1]
		}
		ents = append(ents, e)
	}
	// Drop a torn tail.
	if err := f.Truncate(good); err != nil {
		f.Close()
		return hs, nil, nil, err
	}
	if _, err := f.Seek(good, io.SeekStart); err != nil {
		f.Close()
		return hs, nil, nil, err
	}
	s.log = f
	if snap != nil {
		keep := ents[:0]
		for _, e := range ents {
			if e.Index > snap.Index {
				keep = append(keep, e)
			}
		}
		ents = keep
	}
	return hs, snap, ents, nil
}

func (s *FileStorage) writeAtomic(name string, data []byte) error {
	tmp := filepath.Join(s.dir, name+".tmp")
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if s.sync {
		if err := f.Sync(); err != nil {
			f.Close()
			return err
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(s.dir, name))
}

// SaveHard persists the hard state.
func (s *FileStorage) SaveHard(hs HardState) error {
	e := proto.NewEncoder(32)
	e.Uint64(1, hs.Term)
	e.String(2, hs.Vote)
	e.Uint64(3, hs.Commit)
	return s.writeAtomic("state", e.Bytes())
}

func record(e Entry) []byte {
	body := EncodeEntry(e)
	out := make([]byte, 8, 8+len(body))
	binary.LittleEndian.PutUint32(out[:4], uint32(len(body)))
	binary.LittleEndian.PutUint32(out[4:], crc32.Checksum(body, castagnoli))
	return append(out, body...)
}

// Append writes entries (replacing stored entries with the same or higher
// index when the log is replayed).
func (s *FileStorage) Append(es []Entry) error {
	if len(es) == 0 {
		return nil
	}
	var buf []byte
	for _, e := range es {
		buf = append(buf, record(e)...)
	}
	if _, err := s.log.Write(buf); err != nil {
		return err
	}
	if s.sync {
		return s.log.Sync()
	}
	return nil
}

// SaveSnapshot persists a snapshot and rewrites the log with the entries
// after it.
func (s *FileStorage) SaveSnapshot(snap *Snapshot, rest []Entry) error {
	if err := s.writeAtomic("snapshot", EncodeSnapshot(snap)); err != nil {
		return err
	}
	var buf []byte
	for _, e := range rest {
		buf = append(buf, record(e)...)
	}
	if err := s.writeAtomic("log.new", buf); err != nil {
		return err
	}
	s.log.Close()
	if err := os.Rename(filepath.Join(s.dir, "log.new"), filepath.Join(s.dir, "log")); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(s.dir, "log"), os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	s.log = f
	return nil
}

// Close closes the log file.
func (s *FileStorage) Close() error {
	if s.log != nil {
		return s.log.Close()
	}
	return nil
}
