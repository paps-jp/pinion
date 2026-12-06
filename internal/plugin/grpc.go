// SPDX-License-Identifier: MIT OR Apache-2.0

package plugin

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/paps-jp/pinion/internal/rpc"
)

// gRPC plugins (ABI v1): Pinion starts the plugin's executable with
// PINION_PLUGIN_TOKEN and PINION_PLUGIN_PROTOCOL=1 in its environment. The
// plugin listens on a loopback port, prints one handshake line
//
//	pinion-plugin|1|tcp|127.0.0.1:PORT
//
// to stdout and serves pinion.plugin.v1.Plugin over h2c, requiring
// "authorization: Bearer <token>". Pinion checks its health, restarts it
// when it exits and stops calling it for a while after repeated failures
// (circuit breaker), so a broken plugin cannot take the server down.

const (
	handshakePrefix  = "pinion-plugin|1|"
	breakerThreshold = 5
	breakerOpenFor   = 30 * time.Second
	healthEvery      = 15 * time.Second
)

// handshakeDeadline bounds a plugin's start; a variable so that tests on
// slow machines can lengthen it.
var handshakeDeadline = 15 * time.Second

// ErrCircuitOpen reports a plugin that failed repeatedly.
var ErrCircuitOpen = errors.New("the plugin failed repeatedly; calls are paused (circuit open)")

// GRPC is a supervised gRPC plugin.
type GRPC struct {
	manifest *Manifest
	dir      string
	log      *slog.Logger
	timeout  time.Duration
	env      []string // extra environment (PINION_PLUGIN_DATA_DIR)

	mu          sync.Mutex
	cmd         *exec.Cmd
	client      *rpc.Client
	state       string
	consecutive int
	openUntil   time.Time
	stopping    bool
	exited      chan struct{}

	calls, failures, restarts atomic.Int64
	lastErr                   atomic.Value
	stop                      chan struct{}
	done                      chan struct{}
}

// StartGRPC starts and supervises a gRPC plugin.
func StartGRPC(m *Manifest, dir string, log *slog.Logger) (*GRPC, error) {
	return startGRPC(m, dir, log, nil)
}

func startGRPC(m *Manifest, dir string, log *slog.Logger, env []string) (*GRPC, error) {
	timeout := DefaultTimeout
	if d, err := time.ParseDuration(m.Limits.Timeout); err == nil && d > 0 {
		timeout = d
	}
	p := &GRPC{manifest: m, dir: dir, log: log.With("plugin", m.Name), timeout: timeout, env: env,
		stop: make(chan struct{}), done: make(chan struct{}), state: "starting"}
	if err := p.start(); err != nil {
		return nil, err
	}
	go p.supervise()
	return p, nil
}

// Manifest returns the plugin's manifest.
func (p *GRPC) Manifest() *Manifest { return p.manifest }

// pluginEnv passes only harmless variables and the secrets the manifest
// names, never the server's own credentials.
func pluginEnv(m *Manifest, token string) []string {
	keep := map[string]bool{"PATH": true, "HOME": true, "TMPDIR": true, "TMP": true, "TEMP": true, "LANG": true, "TZ": true,
		"SYSTEMROOT": true, "SystemRoot": true, "USERPROFILE": true, "LOCALAPPDATA": true, "APPDATA": true, "WINDIR": true, "COMSPEC": true}
	for _, s := range m.Permissions.Secrets {
		keep[s] = true
	}
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if keep[k] || (runtime.GOOS == "windows" && keep[strings.ToUpper(k)]) {
			env = append(env, kv)
		}
	}
	return append(env, "PINION_PLUGIN_TOKEN="+token, "PINION_PLUGIN_PROTOCOL=1", "PINION_PLUGIN_NAME="+m.Name)
}

func (p *GRPC) entry() string {
	e := ExecutableName(p.manifest.Entry)
	if !filepath.IsAbs(e) && (strings.Contains(e, "/") || strings.Contains(e, `\`) || strings.HasPrefix(e, ".")) {
		return filepath.Join(p.dir, e)
	}
	exe := ""
	if runtime.GOOS == "windows" && filepath.Ext(e) == "" {
		exe = ".exe"
	}
	if _, err := os.Stat(filepath.Join(p.dir, e)); err == nil {
		return filepath.Join(p.dir, e)
	}
	if _, err := os.Stat(filepath.Join(p.dir, e+exe)); err == nil {
		return filepath.Join(p.dir, e+exe)
	}
	// Plugins shipped with Pinion keep their executable next to pinion's.
	if self, err := os.Executable(); err == nil {
		if r, err := filepath.EvalSymlinks(self); err == nil {
			self = r
		}
		if c := filepath.Join(filepath.Dir(self), e+exe); fileExists(c) {
			return c
		}
	}
	return e // looked up on PATH
}

func (p *GRPC) start() error {
	var tb [16]byte
	_, _ = rand.Read(tb[:])
	token := hex.EncodeToString(tb[:])
	cmd := exec.Command(p.entry(), p.manifest.Args...)
	cmd.Dir = p.dir
	cmd.Env = append(pluginEnv(p.manifest, token), p.env...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = &logWriter{log: p.log, level: slog.LevelWarn}
	if err := startProcess(cmd); err != nil { // ends with the server, where the OS allows
		return fmt.Errorf("plugin %s: start %s: %w", p.manifest.Name, p.manifest.Entry, err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	addr := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		first := true
		for sc.Scan() {
			line := sc.Text()
			if first {
				first = false
				if rest, ok := strings.CutPrefix(line, handshakePrefix); ok {
					addr <- rest
					continue
				}
				addr <- ""
			}
			p.log.Info(line)
		}
		if first {
			addr <- ""
		}
	}()
	var hs string
	select {
	case hs = <-addr:
	case <-exited:
		return fmt.Errorf("plugin %s exited before the handshake", p.manifest.Name)
	case <-time.After(handshakeDeadline):
		_ = cmd.Process.Kill()
		return fmt.Errorf("plugin %s did not print its handshake line (%s1|tcp|127.0.0.1:PORT) within %v", p.manifest.Name, handshakePrefix, handshakeDeadline)
	}
	network, address, ok := strings.Cut(hs, "|")
	if !ok || network != "tcp" || !strings.HasPrefix(address, "127.0.0.1:") && !strings.HasPrefix(address, "[::1]:") && !strings.HasPrefix(address, "localhost:") {
		_ = cmd.Process.Kill()
		return fmt.Errorf("plugin %s: bad handshake %q (it must listen on loopback TCP)", p.manifest.Name, hs)
	}
	c := rpc.NewClient("http://"+address, nil, rpc.NewTransport(nil))
	c.Header = http.Header{"Authorization": {"Bearer " + token}}
	p.mu.Lock()
	p.cmd, p.client, p.exited, p.state, p.consecutive = cmd, c, exited, "ready", 0
	p.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := c.Unary(ctx, "/pinion.plugin.v1.Plugin/Info", nil); err != nil && rpc.Code(err) != rpc.Unimplemented {
		_ = cmd.Process.Kill()
		return fmt.Errorf("plugin %s does not answer: %w", p.manifest.Name, err)
	}
	return nil
}

// supervise restarts the plugin when it exits and checks its health.
func (p *GRPC) supervise() {
	defer close(p.done)
	backoff := time.Second
	tick := time.NewTicker(healthEvery)
	defer tick.Stop()
	healthFails := 0
	for {
		p.mu.Lock()
		exited := p.exited
		p.mu.Unlock()
		select {
		case <-p.stop:
			return
		case <-tick.C:
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_, err := p.rawCall(ctx, "/grpc.health.v1.Health/Check", nil)
			cancel()
			if err != nil && rpc.Code(err) != rpc.Unimplemented {
				healthFails++
				if healthFails >= 3 {
					p.log.Warn("plugin is unhealthy; restarting it", "err", err)
					p.kill()
					healthFails = 0
				}
			} else {
				healthFails = 0
			}
		case <-exited:
			p.mu.Lock()
			stopping := p.stopping
			p.state, p.client = "restarting", nil
			p.mu.Unlock()
			if stopping {
				return
			}
			p.log.Warn("plugin exited; restarting it", "in", backoff)
			select {
			case <-p.stop:
				return
			case <-time.After(backoff):
			}
			p.restarts.Add(1)
			if err := p.start(); err != nil {
				p.lastErr.Store(err.Error())
				p.log.Warn("plugin restart failed", "err", err)
				backoff = min(2*backoff, 30*time.Second)
				// Wait for the next attempt through a closed channel.
				ch := make(chan struct{})
				close(ch)
				p.mu.Lock()
				p.exited, p.state = ch, "failing"
				p.mu.Unlock()
				continue
			}
			backoff = time.Second
		}
	}
}

func (p *GRPC) kill() {
	p.mu.Lock()
	cmd := p.cmd
	p.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

func (p *GRPC) rawCall(ctx context.Context, method string, req []byte) ([]byte, error) {
	p.mu.Lock()
	c := p.client
	p.mu.Unlock()
	if c == nil {
		return nil, errors.New("the plugin is not running")
	}
	return c.Unary(ctx, method, req)
}

// ErrRestarting reports a plugin process that is being restarted.
var ErrRestarting = errors.New("the plugin is restarting")

// Call runs one method of pinion.plugin.v1.Plugin.
func (p *GRPC) Call(ctx context.Context, method string, req []byte) ([]byte, error) {
	p.mu.Lock()
	if time.Now().Before(p.openUntil) {
		p.mu.Unlock()
		return nil, fmt.Errorf("plugin %s: %w", p.manifest.Name, ErrCircuitOpen)
	}
	if p.client == nil {
		p.mu.Unlock()
		return nil, fmt.Errorf("plugin %s: %w", p.manifest.Name, ErrRestarting)
	}
	p.mu.Unlock()
	p.calls.Add(1)
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	out, err := p.rawCall(ctx, "/pinion.plugin.v1.Plugin/"+method, req)
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		if rpc.Code(err) == rpc.Unimplemented {
			return nil, fmt.Errorf("%w: %s", ErrNotProvided, method)
		}
		if p.client == nil || p.state != "ready" {
			// The process died during the call: not the plugin's logic failing.
			return nil, fmt.Errorf("plugin %s: %w", p.manifest.Name, ErrRestarting)
		}
		p.failures.Add(1)
		p.lastErr.Store(err.Error())
		p.consecutive++
		if p.consecutive >= breakerThreshold {
			p.openUntil = time.Now().Add(breakerOpenFor)
			p.consecutive = 0
			p.log.Warn("plugin failed repeatedly; pausing calls", "for", breakerOpenFor, "err", err)
		}
		return nil, fmt.Errorf("plugin %s: %w", p.manifest.Name, err)
	}
	p.consecutive = 0
	return out, nil
}

// Status describes the plugin.
func (p *GRPC) Status() Status {
	p.mu.Lock()
	state := p.state
	if time.Now().Before(p.openUntil) {
		state = "circuit-open"
	}
	p.mu.Unlock()
	s := Status{Name: p.manifest.Name, Version: p.manifest.Version, API: p.manifest.API, Runtime: "grpc", State: state,
		Calls: p.calls.Load(), Failures: p.failures.Load(), Restarts: p.restarts.Load()}
	if v, ok := p.lastErr.Load().(string); ok {
		s.LastError = v
	}
	return s
}

// Close stops the plugin.
func (p *GRPC) Close() error {
	p.mu.Lock()
	if p.stopping {
		p.mu.Unlock()
		return nil
	}
	p.stopping = true
	p.state = "stopped"
	p.mu.Unlock()
	close(p.stop)
	p.kill()
	<-p.done
	return nil
}

var _ io.Writer = (*logWriter)(nil)

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}
