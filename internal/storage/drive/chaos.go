// SPDX-License-Identifier: MIT OR Apache-2.0

package drive

import (
	"context"
	"fmt"
	"io"
	"sync"
	"time"
)

// Chaos modes.
const (
	ChaosOK      = "ok"
	ChaosOffline = "offline" // every call fails with ErrOffline
	ChaosSlow    = "slow"    // every call is delayed
)

// Chaos wraps a drive for fault injection (`pinion chaos`). It is only
// installed when chaos testing is enabled.
type Chaos struct {
	Drive

	mu    sync.RWMutex
	mode  string
	delay time.Duration
}

// NewChaos wraps d.
func NewChaos(d Drive) *Chaos { return &Chaos{Drive: d, mode: ChaosOK} }

// SetMode changes the fault mode; delay applies to ChaosSlow.
func (c *Chaos) SetMode(mode string, delay time.Duration) error {
	switch mode {
	case ChaosOK, ChaosOffline, ChaosSlow:
	default:
		return fmt.Errorf("unknown chaos mode %q", mode)
	}
	c.mu.Lock()
	c.mode, c.delay = mode, delay
	c.mu.Unlock()
	return nil
}

// Mode returns the fault mode and delay.
func (c *Chaos) Mode() (string, time.Duration) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.mode, c.delay
}

// SetIdentity forwards to the wrapped drive when it supports identity checks.
func (c *Chaos) SetIdentity(path, id string) {
	if i, ok := c.Drive.(interface{ SetIdentity(path, id string) }); ok {
		i.SetIdentity(path, id)
	}
}

func (c *Chaos) fault(ctx context.Context) error {
	mode, delay := c.Mode()
	switch mode {
	case ChaosOffline:
		return fmt.Errorf("%w: %s (chaos: drive killed)", ErrOffline, c.Drive)
	case ChaosSlow:
		t := time.NewTimer(delay)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
	return nil
}

func (c *Chaos) ReadFile(ctx context.Context, p string) ([]byte, error) {
	if err := c.fault(ctx); err != nil {
		return nil, err
	}
	return c.Drive.ReadFile(ctx, p)
}

func (c *Chaos) WriteFile(ctx context.Context, p string, data []byte) error {
	if err := c.fault(ctx); err != nil {
		return err
	}
	return c.Drive.WriteFile(ctx, p, data)
}

func (c *Chaos) Create(ctx context.Context, p string) (io.WriteCloser, error) {
	if err := c.fault(ctx); err != nil {
		return nil, err
	}
	return c.Drive.Create(ctx, p)
}

func (c *Chaos) Open(ctx context.Context, p string, off, n int64) (io.ReadCloser, error) {
	if err := c.fault(ctx); err != nil {
		return nil, err
	}
	return c.Drive.Open(ctx, p, off, n)
}

func (c *Chaos) Rename(ctx context.Context, src, dst string) error {
	if err := c.fault(ctx); err != nil {
		return err
	}
	return c.Drive.Rename(ctx, src, dst)
}

func (c *Chaos) Remove(ctx context.Context, p string) error {
	if err := c.fault(ctx); err != nil {
		return err
	}
	return c.Drive.Remove(ctx, p)
}

func (c *Chaos) List(ctx context.Context, dir string) ([]Entry, error) {
	if err := c.fault(ctx); err != nil {
		return nil, err
	}
	return c.Drive.List(ctx, dir)
}

func (c *Chaos) Stat(ctx context.Context, p string) (FileInfo, error) {
	if err := c.fault(ctx); err != nil {
		return FileInfo{}, err
	}
	return c.Drive.Stat(ctx, p)
}

func (c *Chaos) Info(ctx context.Context) (Info, error) {
	if err := c.fault(ctx); err != nil {
		return Info{Endpoint: c.Drive.String()}, err
	}
	return c.Drive.Info(ctx)
}
