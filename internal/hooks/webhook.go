// SPDX-License-Identifier: MIT OR Apache-2.0

// Package hooks provides built-in write hooks (extension point hook/v1).
package hooks

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/ext"
	"github.com/paps-jp/pinion/internal/iam"
)

// Webhook asks an HTTP endpoint whether a write may proceed. The endpoint
// receives an ext.WriteRequest as JSON and answers {"allow": bool, "reason"}.
type Webhook struct {
	ID        string
	Endpoint  string
	AuthToken string
	// Buckets are bucket name patterns (* wildcard); empty means all.
	Buckets []string
	// Prefix limits the hook to keys with this prefix.
	Prefix  string
	Timeout time.Duration
	Open    bool // fail-open instead of fail-closed
	HTTP    *http.Client
}

var _ ext.WriteHook = (*Webhook)(nil)

// Name implements ext.WriteHook.
func (h *Webhook) Name() string { return "webhook:" + h.ID }

// FailOpen implements ext.WriteHook.
func (h *Webhook) FailOpen() bool { return h.Open }

// Applies implements ext.WriteHook.
func (h *Webhook) Applies(bucket, key string) bool {
	if !strings.HasPrefix(key, h.Prefix) {
		return false
	}
	if len(h.Buckets) == 0 {
		return true
	}
	for _, p := range h.Buckets {
		if iam.Wildcard(p, bucket) {
			return true
		}
	}
	return false
}

// BeforeWrite implements ext.WriteHook.
func (h *Webhook) BeforeWrite(ctx context.Context, r ext.WriteRequest) (ext.WriteDecision, error) {
	to := h.Timeout
	if to <= 0 {
		to = 2 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, to)
	defer cancel()
	r.Version = 1
	body, _ := json.Marshal(r)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.Endpoint, bytes.NewReader(body))
	if err != nil {
		return ext.WriteDecision{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Pinion-Hook/1")
	if h.AuthToken != "" {
		req.Header.Set("Authorization", "Bearer "+h.AuthToken)
	}
	c := h.HTTP
	if c == nil {
		c = http.DefaultClient
	}
	resp, err := c.Do(req)
	if err != nil {
		return ext.WriteDecision{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ext.WriteDecision{}, fmt.Errorf("hook answered HTTP %d", resp.StatusCode)
	}
	var d ext.WriteDecision
	if err := json.NewDecoder(resp.Body).Decode(&d); err != nil {
		return ext.WriteDecision{}, fmt.Errorf("hook answered invalid JSON: %w", err)
	}
	return d, nil
}
