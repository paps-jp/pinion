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
	// InlineMax is the largest object kept inside its metadata instead of
	// a data file (0: the backend's default, negative: off). Backends that
	// do not store inline data ignore it.
	InlineMax int64
	// NoMetaLog makes the single-drive backend sync each meta.json on its
	// own instead of logging it in the key index's WAL (PINION_META_LOG=off).
	NoMetaLog bool
	// Pack keeps the metadata of new small keys in the key index's log of
	// the single-drive backend (PINION_PACK=on; the drive becomes format v5).
	Pack bool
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
	VersionID string
	SourceIP  string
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

// ---------------------------------------------------------------- write hooks

// WriteRequest describes a write that a hook may allow or reject.
type WriteRequest struct {
	Version     int               `json:"version"`
	Operation   string            `json:"operation"` // PutObject, CopyObject, CreateMultipartUpload
	Bucket      string            `json:"bucket"`
	Key         string            `json:"key"`
	Size        int64             `json:"size"` // -1 when unknown (multipart)
	ContentType string            `json:"contentType,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
	Tags        map[string]string `json:"tags,omitempty"`
	Principal   string            `json:"principal"`
	SourceIP    string            `json:"sourceIp,omitempty"`
}

// WriteDecision is a hook's answer.
type WriteDecision struct {
	Allow  bool   `json:"allow"`
	Reason string `json:"reason,omitempty"`
}

// WriteHook runs before an object is written (extension point "hook/v1").
type WriteHook interface {
	Name() string
	// Applies reports whether the hook is interested in bucket/key.
	Applies(bucket, key string) bool
	BeforeWrite(ctx context.Context, r WriteRequest) (WriteDecision, error)
	// FailOpen reports whether a failing hook lets the write through.
	FailOpen() bool
}

// MultiSink fans an event out to several sinks.
type MultiSink []EventSink

// Emit implements EventSink.
func (m MultiSink) Emit(ctx context.Context, e Event) {
	for _, s := range m {
		if s != nil {
			s.Emit(ctx, e)
		}
	}
}
