// SPDX-License-Identifier: MIT OR Apache-2.0

package plugin

import (
	"context"
	"errors"
	"fmt"
)

// ---------------------------------------------------------------- search/v1

// ErrNoTextSearch reports that no search/v1 plugin is loaded.
var ErrNoTextSearch = errors.New("no text search plugin (search/v1) is loaded")

// TextSearch adapts the search/v1 plugin. Calls look the plugin up by name,
// so reloads take effect.
type TextSearch struct {
	m    *Manager
	name string
}

// TextSearch returns the search/v1 plugin (the first by name when several
// are loaded), or nil.
func (m *Manager) TextSearch() *TextSearch {
	if m == nil {
		return nil
	}
	ps := m.byAPI("search/v1")
	if len(ps) == 0 {
		return nil
	}
	return &TextSearch{m: m, name: ps[0].Manifest().Name}
}

// Name returns the plugin's name.
func (t *TextSearch) Name() string { return t.name }

// Status returns the plugin's runtime status.
func (t *TextSearch) Status() (Status, bool) {
	p, ok := t.m.Get(t.name)
	if !ok {
		return Status{}, false
	}
	return p.Status(), true
}

func (t *TextSearch) call(ctx context.Context, method string, req []byte) ([]byte, error) {
	p, ok := t.m.Get(t.name)
	if !ok || p.Manifest().API != "search/v1" {
		return nil, fmt.Errorf("%w (plugin %s)", ErrNoTextSearch, t.name)
	}
	return p.Call(ctx, method, req)
}

// Index sends object contents (or removals) to the plugin.
func (t *TextSearch) Index(ctx context.Context, req IndexRequest) error {
	if p, ok := t.m.Get(t.name); ok {
		req.Config = p.Manifest().Config
	}
	out, err := t.call(ctx, "IndexObjects", req.Marshal())
	if err != nil {
		return err
	}
	var r IndexResponse
	if err := r.Unmarshal(out); err != nil {
		return fmt.Errorf("plugin %s: bad response: %w", t.name, err)
	}
	if r.Error != "" {
		return fmt.Errorf("plugin %s: %s", t.name, r.Error)
	}
	return nil
}

// Search asks for the objects of a bucket whose contents hold term.
func (t *TextSearch) Search(ctx context.Context, req SearchTextRequest) (SearchTextResponse, error) {
	if p, ok := t.m.Get(t.name); ok {
		req.Config = p.Manifest().Config
	}
	out, err := t.call(ctx, "SearchText", req.Marshal())
	if err != nil {
		return SearchTextResponse{}, err
	}
	var r SearchTextResponse
	if err := r.Unmarshal(out); err != nil {
		return SearchTextResponse{}, fmt.Errorf("plugin %s: bad response: %w", t.name, err)
	}
	return r, nil
}

// IndexStatus returns the state of the plugin's indexes (bucket "" for all).
func (t *TextSearch) IndexStatus(ctx context.Context, bucket string) ([]BucketIndexStatus, error) {
	out, err := t.call(ctx, "IndexStatus", (&IndexStatusRequest{Bucket: bucket}).Marshal())
	if err != nil {
		return nil, err
	}
	var r IndexStatusResponse
	if err := r.Unmarshal(out); err != nil {
		return nil, fmt.Errorf("plugin %s: bad response: %w", t.name, err)
	}
	return r.Buckets, nil
}

// ListSkipped lists objects the plugin did not index.
func (t *TextSearch) ListSkipped(ctx context.Context, req ListSkippedRequest) (ListSkippedResponse, error) {
	out, err := t.call(ctx, "ListSkipped", req.Marshal())
	if err != nil {
		return ListSkippedResponse{}, err
	}
	var r ListSkippedResponse
	if err := r.Unmarshal(out); err != nil {
		return ListSkippedResponse{}, fmt.Errorf("plugin %s: bad response: %w", t.name, err)
	}
	return r, nil
}

// Count counts documents by day and group.
func (t *TextSearch) Count(ctx context.Context, req CountRequest) (CountResponse, error) {
	out, err := t.call(ctx, "Count", req.Marshal())
	if err != nil {
		return CountResponse{}, err
	}
	var r CountResponse
	if err := r.Unmarshal(out); err != nil {
		return CountResponse{}, fmt.Errorf("plugin %s: bad response: %w", t.name, err)
	}
	return r, nil
}

// DropIndex discards a bucket's index.
func (t *TextSearch) DropIndex(ctx context.Context, bucket string) error {
	out, err := t.call(ctx, "DropIndex", (&DropIndexRequest{Bucket: bucket}).Marshal())
	if err != nil {
		return err
	}
	var r DropIndexResponse
	if err := r.Unmarshal(out); err != nil {
		return fmt.Errorf("plugin %s: bad response: %w", t.name, err)
	}
	if r.Error != "" {
		return fmt.Errorf("plugin %s: %s", t.name, r.Error)
	}
	return nil
}
