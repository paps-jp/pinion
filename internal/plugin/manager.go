// SPDX-License-Identifier: MIT OR Apache-2.0

package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/paps-jp/pinion/internal/ext"
	"github.com/paps-jp/pinion/internal/iam"
	"github.com/paps-jp/pinion/internal/notify"
)

// Plugin is a loaded WASM or gRPC plugin.
type Plugin interface {
	Manifest() *Manifest
	Call(ctx context.Context, method string, req []byte) ([]byte, error)
	Status() Status
	Close() error
}

// ManifestFile is the manifest's file name inside a plugin directory.
const ManifestFile = "pinion-plugin.yaml"

// Manager loads the plugins of a directory (one sub-directory per plugin,
// each with a pinion-plugin.yaml) and adapts them to the server's
// extension points.
type Manager struct {
	Dir string
	// Bundled holds the plugins shipped with Pinion (loaded before Dir; a
	// plugin of the same name in Dir replaces the bundled one).
	Bundled string
	// DataDir, when set, gives every gRPC plugin a directory of its own
	// (DataDir/<name>, passed as PINION_PLUGIN_DATA_DIR) for state such as
	// an index.
	DataDir string
	Log     *slog.Logger
	// Loaded, when set, is called after each plugin is loaded or reloaded
	// (the server registers event-target/v1 plugins loaded after the start).
	// Set it before the manager is used concurrently.
	Loaded func(man *Manifest)

	mu      sync.RWMutex
	plugins map[string]Plugin
	dirs    map[string]string // plugin -> directory
	errs    map[string]string // directory -> load error
}

// NewManager returns an empty manager for dir.
func NewManager(dir string, log *slog.Logger) *Manager {
	return &Manager{Dir: dir, Log: log, plugins: map[string]Plugin{}, dirs: map[string]string{}, errs: map[string]string{}}
}

// Load loads (or reloads) every plugin of the directory. Plugins that
// fail to load are reported by Status and LoadErrors; the others run.
func (m *Manager) Load() error {
	user := map[string]bool{}
	if m.Dir != "" {
		dirs, err := pluginDirs(m.Dir)
		if err != nil {
			return err
		}
		for _, dir := range dirs {
			if man, err := Load(filepath.Join(dir, ManifestFile)); err == nil {
				user[man.Name] = true
			}
		}
	}
	if m.Bundled != "" {
		dirs, err := pluginDirs(m.Bundled)
		if err != nil {
			m.Log.Warn("bundled plugins not loaded", "dir", m.Bundled, "err", err)
		}
		for _, dir := range dirs {
			if man, err := Load(filepath.Join(dir, ManifestFile)); err == nil && user[man.Name] {
				continue // replaced by the plugin of the same name in Dir
			}
			if err := m.LoadPlugin(dir); err != nil {
				m.Log.Warn("bundled plugin not loaded", "dir", dir, "err", err)
			}
		}
	}
	if m.Dir == "" {
		return nil
	}
	dirs, err := pluginDirs(m.Dir)
	if err != nil {
		return err
	}
	for _, dir := range dirs {
		if err := m.LoadPlugin(dir); err != nil {
			m.Log.Warn("plugin not loaded", "dir", dir, "err", err)
		}
	}
	return nil
}

// pluginDirs lists the sub-directories of root holding a manifest.
func pluginDirs(root string) ([]string, error) {
	ents, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(root, e.Name())
		if _, err := os.Stat(filepath.Join(dir, ManifestFile)); err == nil {
			out = append(out, dir)
		}
	}
	return out, nil
}

// LoadPlugin loads (or replaces) the plugin in dir.
func (m *Manager) LoadPlugin(dir string) error {
	err := m.loadPlugin(dir)
	m.mu.Lock()
	if err != nil {
		m.errs[dir] = err.Error()
	} else {
		delete(m.errs, dir)
	}
	m.mu.Unlock()
	return err
}

func (m *Manager) loadPlugin(dir string) error {
	man, err := Load(filepath.Join(dir, ManifestFile))
	if err != nil {
		return err
	}
	for _, p := range man.Validate() {
		if p.Severity == "error" {
			return fmt.Errorf("%s: %s %s", man.Name, p.Field, p.Message)
		}
	}
	var p Plugin
	switch man.Runtime {
	case "wasm":
		p, err = LoadWASM(man, filepath.Join(dir, man.Entry), m.Log)
	case "grpc":
		var env []string
		if m.DataDir != "" {
			data := filepath.Join(m.DataDir, man.Name)
			if err := os.MkdirAll(data, 0o700); err != nil {
				return fmt.Errorf("%s: data directory: %w", man.Name, err)
			}
			env = append(env, "PINION_PLUGIN_DATA_DIR="+data)
		}
		if man.API == "search/v1" {
			// A search plugin keeps its index in its data directory, so the
			// process it replaces stops before the new one opens it: two
			// processes never write one index. Calls fail meanwhile
			// (searches with SearchUnavailable); events are retried from
			// the queue and backfills resume.
			m.stop(man.Name)
		}
		p, err = startGRPC(man, dir, m.Log, env)
	default:
		return fmt.Errorf("%s: the %s runtime is configured elsewhere (webhooks: PINION_HOOK_*; CLI plugins: pinion-<name> on PATH)", man.Name, man.Runtime)
	}
	if err != nil {
		return err
	}
	m.mu.Lock()
	old := m.plugins[man.Name]
	m.plugins[man.Name] = p
	m.dirs[man.Name] = dir
	m.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	m.Log.Info("plugin loaded", "name", man.Name, "version", man.Version, "api", man.API, "runtime", man.Runtime)
	if m.Loaded != nil {
		m.Loaded(man)
	}
	return nil
}

// stop stops and forgets the plugin of a name, if one is loaded.
func (m *Manager) stop(name string) {
	m.mu.Lock()
	old := m.plugins[name]
	delete(m.plugins, name)
	m.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
}

// Reload reloads one plugin by name, or all of them when name is empty.
func (m *Manager) Reload(name string) error {
	if name == "" {
		return m.Load()
	}
	m.mu.RLock()
	dir, ok := m.dirs[name]
	m.mu.RUnlock()
	if !ok {
		return fmt.Errorf("no plugin named %q", name)
	}
	return m.LoadPlugin(dir)
}

// Get returns a plugin by name.
func (m *Manager) Get(name string) (Plugin, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	p, ok := m.plugins[name]
	return p, ok
}

func (m *Manager) byAPI(api string) []Plugin {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []Plugin
	for _, p := range m.plugins {
		if p.Manifest().API == api {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Manifest().Name < out[j].Manifest().Name })
	return out
}

// Status lists the plugins and load errors.
func (m *Manager) Status() []Status {
	m.mu.RLock()
	var out []Status
	for _, p := range m.plugins {
		s := p.Status()
		s.Buckets = p.Manifest().Permissions.Buckets
		out = append(out, s)
	}
	for dir, e := range m.errs {
		out = append(out, Status{Name: filepath.Base(dir), State: "error", LastError: e})
	}
	m.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Close stops every plugin.
func (m *Manager) Close() {
	m.mu.Lock()
	ps := m.plugins
	m.plugins = map[string]Plugin{}
	m.mu.Unlock()
	for _, p := range ps {
		_ = p.Close()
	}
}

// Applies reports whether a manifest's bucket permissions cover bucket/key
// (BUCKET or BUCKET/PREFIX*, wildcards allowed; none means every bucket).
func Applies(man *Manifest, bucket, key string) bool {
	if len(man.Permissions.Buckets) == 0 {
		return true
	}
	for _, pat := range man.Permissions.Buckets {
		b, prefix, hasPrefix := strings.Cut(pat, "/")
		if !iam.Wildcard(b, bucket) {
			continue
		}
		if !hasPrefix || iam.Wildcard(prefix, key) {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- hook/v1

// Hook returns a write hook that asks every hook/v1 plugin whose buckets
// cover the write. A failing plugin denies the write unless its manifest
// says on_error: fail-open.
func (m *Manager) Hook() ext.WriteHook { return hookSet{m} }

type hookSet struct{ m *Manager }

func (h hookSet) Name() string   { return "plugins" }
func (h hookSet) FailOpen() bool { return false }

func (h hookSet) Applies(bucket, key string) bool {
	for _, p := range h.m.byAPI("hook/v1") {
		if Applies(p.Manifest(), bucket, key) {
			return true
		}
	}
	return false
}

func (h hookSet) BeforeWrite(ctx context.Context, r ext.WriteRequest) (ext.WriteDecision, error) {
	for _, p := range h.m.byAPI("hook/v1") {
		man := p.Manifest()
		if !Applies(man, r.Bucket, r.Key) {
			continue
		}
		req := WriteRequest{Operation: r.Operation, Bucket: r.Bucket, Key: r.Key, Size: r.Size, ContentType: r.ContentType,
			Metadata: r.Metadata, Tags: r.Tags, Principal: r.Principal, SourceIP: r.SourceIP, Config: man.Config}
		out, err := p.Call(ctx, "BeforeWrite", req.Marshal())
		var resp WriteResponse
		if err == nil {
			err = resp.Unmarshal(out)
		}
		if err != nil {
			if man.OnError == "fail-open" {
				h.m.Log.Warn("hook plugin failed; allowing the write (fail-open)", "plugin", man.Name, "err", err)
				continue
			}
			return ext.WriteDecision{Allow: false, Reason: fmt.Sprintf("plugin %s failed: %v", man.Name, err)}, nil
		}
		if !resp.Allow {
			reason := resp.Reason
			if reason == "" {
				reason = "denied"
			}
			return ext.WriteDecision{Allow: false, Reason: man.Name + ": " + reason}, nil
		}
	}
	return ext.WriteDecision{Allow: true}, nil
}

// ---------------------------------------------------------------- transform/v1

// ErrNoTransform reports an unknown transform or one not enabled for the
// object.
var ErrNoTransform = errors.New("no such transform")

// DefaultMaxBody is the largest object a transform reads by default.
const DefaultMaxBody = 32 << 20

// TransformLimit returns the largest object the transform accepts for
// bucket/key, or ErrNoTransform.
func (m *Manager) TransformLimit(name, bucket, key string) (int64, error) {
	p, ok := m.Get(name)
	if !ok || p.Manifest().API != "transform/v1" || !Applies(p.Manifest(), bucket, key) {
		return 0, fmt.Errorf("%w %q for %s/%s", ErrNoTransform, name, bucket, key)
	}
	if n := parseSize(p.Manifest().Limits.MaxBody); n > 0 {
		return n, nil
	}
	return DefaultMaxBody, nil
}

// Transform runs a transform/v1 plugin.
func (m *Manager) Transform(ctx context.Context, name string, req TransformRequest) (TransformResponse, error) {
	p, ok := m.Get(name)
	if !ok || p.Manifest().API != "transform/v1" {
		return TransformResponse{}, fmt.Errorf("%w %q", ErrNoTransform, name)
	}
	req.Config = p.Manifest().Config
	out, err := p.Call(ctx, "Transform", req.Marshal())
	if err != nil {
		return TransformResponse{}, err
	}
	var resp TransformResponse
	if err := resp.Unmarshal(out); err != nil {
		return TransformResponse{}, fmt.Errorf("plugin %s: bad response: %w", name, err)
	}
	return resp, nil
}

// ---------------------------------------------------------------- event-target/v1

// EventTargets returns notification targets for the event-target/v1
// plugins loaded now (ARN arn:pinion:sqs::<name>:plugin). Deliveries look
// the plugin up by name, so reloads take effect.
func (m *Manager) EventTargets() []notify.Target {
	var out []notify.Target
	for _, p := range m.byAPI("event-target/v1") {
		out = append(out, m.EventTarget(p.Manifest().Name))
	}
	return out
}

// EventTarget returns the notification target of the event-target/v1
// plugin name.
func (m *Manager) EventTarget(name string) notify.Target {
	return notify.Target{ID: name, Type: notify.TypePlugin, Deliver: func(ctx context.Context, payload []byte) error {
		return m.deliver(ctx, name, payload)
	}}
}

type s3Record struct {
	EventName string `json:"eventName"`
	EventTime string `json:"eventTime"`
	User      struct {
		PrincipalID string `json:"principalId"`
	} `json:"userIdentity"`
	Request struct {
		SourceIP string `json:"sourceIPAddress"`
	} `json:"requestParameters"`
	Response struct {
		RequestID string `json:"x-amz-request-id"`
	} `json:"responseElements"`
	S3 struct {
		Bucket struct {
			Name string `json:"name"`
		} `json:"bucket"`
		Object struct {
			Key       string `json:"key"`
			Size      int64  `json:"size"`
			ETag      string `json:"eTag"`
			VersionID string `json:"versionId"`
		} `json:"object"`
	} `json:"s3"`
}

func (m *Manager) deliver(ctx context.Context, name string, payload []byte) error {
	p, ok := m.Get(name)
	if !ok {
		return fmt.Errorf("plugin %s is not loaded", name)
	}
	var doc struct {
		Records []s3Record `json:"Records"`
	}
	if err := json.Unmarshal(payload, &doc); err != nil {
		return err
	}
	req := EventRequest{Config: p.Manifest().Config}
	for _, r := range doc.Records {
		// The record carries the key URL-escaped, S3 style ("+" for a
		// space); plugins get the object key itself.
		key, err := url.QueryUnescape(r.S3.Object.Key)
		if err != nil {
			key = r.S3.Object.Key
		}
		ev := Event{Name: "s3:" + r.EventName, Bucket: r.S3.Bucket.Name, Key: key, Size: r.S3.Object.Size,
			ETag: r.S3.Object.ETag, RequestID: r.Response.RequestID, Principal: r.User.PrincipalID,
			VersionID: r.S3.Object.VersionID, SourceIP: r.Request.SourceIP}
		if t, err := time.Parse(time.RFC3339Nano, r.EventTime); err == nil {
			ev.TimeUnixNano = t.UnixNano()
		}
		if !Applies(p.Manifest(), ev.Bucket, ev.Key) {
			continue
		}
		req.Events = append(req.Events, ev)
	}
	if len(req.Events) == 0 {
		return nil
	}
	out, err := p.Call(ctx, "OnEvents", req.Marshal())
	if err != nil {
		return err
	}
	var resp EventResponse
	if err := resp.Unmarshal(out); err != nil {
		return err
	}
	if resp.Error != "" {
		return errors.New(resp.Error)
	}
	return nil
}

// ---------------------------------------------------------------- kms/v1

// KMS adapts a kms/v1 plugin to the S3 layer's external key manager.
type KMS struct {
	m    *Manager
	name string
}

// KMS returns the kms/v1 plugin called name.
func (m *Manager) KMS(name string) (*KMS, error) {
	p, ok := m.Get(name)
	if !ok {
		return nil, fmt.Errorf("no plugin named %q is loaded", name)
	}
	if p.Manifest().API != "kms/v1" {
		return nil, fmt.Errorf("plugin %s implements %s, not kms/v1", name, p.Manifest().API)
	}
	return &KMS{m: m, name: name}, nil
}

// Name returns the plugin's name.
func (k *KMS) Name() string { return k.name }

// GenerateKey asks the plugin for a new key-encryption key.
func (k *KMS) GenerateKey(ctx context.Context, keyID, context string) ([]byte, []byte, error) {
	p, ok := k.m.Get(k.name)
	if !ok {
		return nil, nil, fmt.Errorf("the KMS plugin %s is not loaded", k.name)
	}
	out, err := p.Call(ctx, "GenerateKey", (&GenerateKeyRequest{KeyID: keyID, Context: []byte(context)}).Marshal())
	if err != nil {
		return nil, nil, err
	}
	var r GenerateKeyResponse
	if err := r.Unmarshal(out); err != nil {
		return nil, nil, err
	}
	if len(r.Ciphertext) == 0 {
		return nil, nil, fmt.Errorf("the KMS plugin %s returned no sealed key", k.name)
	}
	return r.Plaintext, r.Ciphertext, nil
}

// Decrypt asks the plugin to open a sealed key-encryption key.
func (k *KMS) Decrypt(ctx context.Context, keyID string, sealed []byte, context string) ([]byte, error) {
	p, ok := k.m.Get(k.name)
	if !ok {
		return nil, fmt.Errorf("the KMS plugin %s is not loaded", k.name)
	}
	out, err := p.Call(ctx, "Decrypt", (&DecryptRequest{KeyID: keyID, Ciphertext: sealed, Context: []byte(context)}).Marshal())
	if err != nil {
		return nil, err
	}
	var r DecryptResponse
	if err := r.Unmarshal(out); err != nil {
		return nil, err
	}
	return r.Plaintext, nil
}
