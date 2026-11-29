// SPDX-License-Identifier: MIT OR Apache-2.0

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/paps-jp/pinion/internal/iam"
	"github.com/paps-jp/pinion/internal/replication"
)

// Replication targets hold credentials of other servers, so they are stored
// encrypted under the root secret, like the IAM data.

// rootSealer seals data with the root secret. After a root password change
// (PINION_ROOT_PASSWORD_OLD set) it also opens data sealed with the previous
// one and says so, so that the caller re-seals it with the current one.
type rootSealer struct {
	secret string
	old    string
}

func (k rootSealer) seal(pt []byte) ([]byte, error) { return iam.Seal(pt, k.secret) }

// open returns the plaintext and whether raw was sealed with the old secret.
func (k rootSealer) open(raw []byte) ([]byte, bool, error) {
	pt, err := iam.OpenSealed(raw, k.secret)
	if errors.Is(err, iam.ErrDecrypt) && k.old != "" && k.old != k.secret {
		if pt, err := iam.OpenSealed(raw, k.old); err == nil {
			return pt, true, nil
		}
	}
	return pt, false, err
}

// resealer runs one re-seal at a time in the background: the cluster
// metadata may have no leader yet, and a later read tries again.
type resealer struct {
	running atomic.Bool
	log     *slog.Logger
}

func (r *resealer) start(what string, f func(ctx context.Context) error) {
	if !r.running.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer r.running.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		logReseal(r.log, what, f(ctx))
	}()
}

func logReseal(log *slog.Logger, what string, err error) {
	switch {
	case log == nil:
	case err != nil:
		log.Warn("re-encrypt "+what+" with the new root password", "err", err)
	default:
		log.Info("re-encrypted " + what + " with the new root password")
	}
}

type fileTargetStore struct {
	mu    sync.Mutex
	paths []string
	key   rootSealer
	log   *slog.Logger
}

func (s *fileTargetStore) Targets() ([]replication.Target, error) {
	ts, old, err := s.read()
	if err == nil && old {
		logReseal(s.log, "replication targets", s.SaveTargets(ts))
	}
	return ts, err
}

// read returns the targets and whether they were sealed with the old root
// secret.
func (s *fileTargetStore) read() ([]replication.Target, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.paths {
		raw, err := os.ReadFile(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			continue
		}
		pt, old, err := s.key.open(raw)
		if err != nil {
			return nil, false, err
		}
		var ts []replication.Target
		if err := json.Unmarshal(pt, &ts); err != nil {
			return nil, false, err
		}
		return ts, old, nil
	}
	return nil, false, nil
}

func (s *fileTargetStore) SaveTargets(ts []replication.Target) error {
	pt, err := json.Marshal(ts)
	if err != nil {
		return err
	}
	ct, err := s.key.seal(pt)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var first error
	ok := 0
	for _, p := range s.paths {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			first = errors.Join(first, err)
			continue
		}
		if err := os.WriteFile(p+".tmp", ct, 0o600); err == nil {
			err = os.Rename(p+".tmp", p)
			if err == nil {
				ok++
				continue
			}
			first = errors.Join(first, err)
		}
	}
	if ok == 0 {
		return first
	}
	return nil
}

// raftTargetStore keeps the sealed targets in the cluster metadata.
type raftTargetStore struct {
	c      *cluster
	key    rootSealer
	reseal *resealer
}

const raftTargetsKey = "replication/targets"

func (s raftTargetStore) Targets() ([]replication.Target, error) {
	raw, ok := s.c.meta.get(raftTargetsKey)
	if !ok {
		return nil, nil
	}
	pt, old, err := s.key.open(raw)
	if err != nil {
		return nil, err
	}
	var ts []replication.Target
	if err := json.Unmarshal(pt, &ts); err != nil {
		return nil, err
	}
	if old && s.reseal != nil {
		s.reseal.start("replication targets", func(ctx context.Context) error {
			ct, err := s.key.seal(pt)
			if err != nil {
				return err
			}
			// Leave targets changed in the meantime alone.
			if cur, ok := s.c.meta.get(raftTargetsKey); !ok || !bytes.Equal(cur, raw) {
				return nil
			}
			return s.c.setMeta(ctx, raftTargetsKey, ct)
		})
	}
	return ts, nil
}

func (s raftTargetStore) SaveTargets(ts []replication.Target) error {
	pt, err := json.Marshal(ts)
	if err != nil {
		return err
	}
	ct, err := s.key.seal(pt)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return s.c.setMeta(ctx, raftTargetsKey, ct)
}
