// SPDX-License-Identifier: MIT OR Apache-2.0

package server

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/iam"
	"github.com/paps-jp/pinion/internal/replication"
)

// Replication targets hold credentials of other servers, so they are stored
// encrypted under the root secret, like the IAM data.

type fileTargetStore struct {
	mu     sync.Mutex
	paths  []string
	secret string
}

func (s *fileTargetStore) Targets() ([]replication.Target, error) {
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
		pt, err := iam.OpenSealed(raw, s.secret)
		if err != nil {
			return nil, err
		}
		var ts []replication.Target
		if err := json.Unmarshal(pt, &ts); err != nil {
			return nil, err
		}
		return ts, nil
	}
	return nil, nil
}

func (s *fileTargetStore) SaveTargets(ts []replication.Target) error {
	pt, err := json.Marshal(ts)
	if err != nil {
		return err
	}
	ct, err := iam.Seal(pt, s.secret)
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
	secret string
}

func (s raftTargetStore) Targets() ([]replication.Target, error) {
	raw, ok := s.c.meta.get("replication/targets")
	if !ok {
		return nil, nil
	}
	pt, err := iam.OpenSealed(raw, s.secret)
	if err != nil {
		return nil, err
	}
	var ts []replication.Target
	return ts, json.Unmarshal(pt, &ts)
}

func (s raftTargetStore) SaveTargets(ts []replication.Target) error {
	pt, err := json.Marshal(ts)
	if err != nil {
		return err
	}
	ct, err := iam.Seal(pt, s.secret)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return s.c.setMeta(ctx, "replication/targets", ct)
}
