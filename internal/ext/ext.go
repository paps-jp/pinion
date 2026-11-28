// SPDX-License-Identifier: MIT OR Apache-2.0

// Package ext holds Pinion's extension points. Built-in features are
// registered through the same interfaces that plugins will use (see
// docs/design-study.md §10), so the contracts are exercised by Pinion itself.
//
// Status: experimental. The Go interfaces may change before 1.0; the
// versioned plugin contracts (gRPC / WASM) will be derived from them.
package ext

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/storage"
	"github.com/paps-jp/pinion/internal/topology"
)

// ---------------------------------------------------------------- backends

// BackendOptions configures a storage backend.
type BackendOptions struct {
	DeploymentID string
	Fsync        bool
}

// BackendFactory opens the backend for one set.
type BackendFactory func(set topology.Set, opts BackendOptions) (storage.SetBackend, error)

var (
	mu       sync.RWMutex
	backends = map[string]BackendFactory{}
)

// RegisterBackend registers a storage backend under name.
func RegisterBackend(name string, f BackendFactory) {
	mu.Lock()
	defer mu.Unlock()
	if _, dup := backends[name]; dup {
		panic("ext: duplicate backend " + name)
	}
	backends[name] = f
}

// Backend returns the factory registered under name.
func Backend(name string) (BackendFactory, error) {
	mu.RLock()
	defer mu.RUnlock()
	f, ok := backends[name]
	if !ok {
		return nil, fmt.Errorf("unknown storage backend %q (available: %v)", name, backendNames())
	}
	return f, nil
}

func backendNames() []string {
	var n []string
	for k := range backends {
		n = append(n, k)
	}
	sort.Strings(n)
	return n
}

// ---------------------------------------------------------------- events

// Event is a bucket notification in the spirit of S3 event notifications.
type Event struct {
	Name      string // e.g. "s3:ObjectCreated:Put"
	Bucket    string
	Key       string
	Size      int64
	ETag      string
	Time      time.Time
	RequestID string
	AccessKey string
}

// EventSink receives bucket events. Implementations must not block the
// request path; queueing and retries belong inside the sink.
type EventSink interface {
	Emit(ctx context.Context, e Event)
}

// NopSink discards events.
type NopSink struct{}

// Emit implements EventSink.
func (NopSink) Emit(context.Context, Event) {}

// LogSink writes events to a structured logger (enable with PINION_EVENT_LOG=1).
type LogSink struct{ Logger *slog.Logger }

// Emit implements EventSink.
func (s LogSink) Emit(_ context.Context, e Event) {
	s.Logger.Info("event", "event", e.Name, "bucket", e.Bucket, "key", e.Key,
		"size", e.Size, "etag", e.ETag, "requestId", e.RequestID)
}
