// SPDX-License-Identifier: MIT OR Apache-2.0

package server

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/kms"
)

// fileKeyRegistry stores the names of created KMS keys in a JSON file on
// every local drive (single-node servers).
type fileKeyRegistry struct {
	mu    sync.Mutex
	paths []string
}

func (r *fileKeyRegistry) Keys() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	seen := map[string]bool{}
	for _, p := range r.paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var names []string
		if json.Unmarshal(raw, &names) == nil {
			for _, n := range names {
				seen[n] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func (r *fileKeyRegistry) AddKey(name string) error {
	names := append(r.Keys(), name)
	raw, _ := json.Marshal(names)
	r.mu.Lock()
	defer r.mu.Unlock()
	ok := 0
	var first error
	for _, p := range r.paths {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			first = errors.Join(first, err)
			continue
		}
		if err := os.WriteFile(p+".tmp", raw, 0o600); err != nil {
			first = errors.Join(first, err)
			continue
		}
		if err := os.Rename(p+".tmp", p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			first = errors.Join(first, err)
			continue
		}
		ok++
	}
	if ok == 0 {
		return first
	}
	return nil
}

// raftKeyRegistry stores key names in the replicated cluster metadata.
type raftKeyRegistry struct{ c *cluster }

func (r raftKeyRegistry) Keys() []string {
	var out []string
	for k := range r.c.meta.prefix("kms/keys/") {
		out = append(out, strings.TrimPrefix(k, "kms/keys/"))
	}
	sort.Strings(out)
	return out
}

func (r raftKeyRegistry) AddKey(name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return r.c.setMeta(ctx, "kms/keys/"+name, []byte(time.Now().UTC().Format(time.RFC3339)))
}

// kmsAdmin implements admin.Handler.KMS.
type kmsAdmin struct{ k *kms.KMS }

func (a kmsAdmin) Status() map[string]any {
	if a.k == nil {
		return map[string]any{"configured": false,
			"hint": "set PINION_KMS_SECRET_KEY=name:base64-of-32-bytes on every node to enable SSE-S3 and SSE-KMS"}
	}
	return map[string]any{"configured": true, "defaultKey": a.k.DefaultKey(), "keys": a.k.Keys()}
}

func (a kmsAdmin) CreateKey(name string) error {
	if a.k == nil {
		return kms.ErrNotConfigured
	}
	return a.k.CreateKey(name)
}
