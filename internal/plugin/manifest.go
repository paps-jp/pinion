// SPDX-License-Identifier: MIT OR Apache-2.0

// Package plugin defines the plugin manifest (pinion-plugin.yaml), its
// validation, and the runtimes that execute plugins: WASM modules in the
// built-in interpreter (internal/wasm) and gRPC plugins as supervised child
// processes. The contract is docs/plugins/abi-v1.md and
// proto/pinion/plugin/v1/plugin.proto.
package plugin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/paps-jp/pinion/internal/yamlite"
)

// Manifest is the content of pinion-plugin.yaml.
type Manifest struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	API     string `json:"api"`
	Runtime string `json:"runtime"`
	Entry   string `json:"entry"`
	// Args are passed to a gRPC plugin's executable.
	Args        []string `json:"args,omitempty"`
	Description string   `json:"description,omitempty"`
	// Config is handed to the plugin with every call.
	Config      map[string]string `json:"config,omitempty"`
	Permissions Permissions       `json:"permissions"`
	Limits      Limits            `json:"limits"`
	OnError     string            `json:"on_error,omitempty"`
	// Build is how `pinion plugin dev` and `pinion plugin test` build the
	// plugin (ignored by the server).
	Build *Build `json:"build,omitempty"`
}

// Build describes a plugin's build command.
type Build struct {
	Command []string          `json:"command"`
	Env     map[string]string `json:"env,omitempty"`
}

// Permissions declares what a plugin may touch.
type Permissions struct {
	Buckets []string `json:"buckets,omitempty"`
	Network []string `json:"network,omitempty"`
	Secrets []string `json:"secrets,omitempty"`
}

// Limits bounds plugin resources.
type Limits struct {
	Memory  string `json:"memory,omitempty"`
	Timeout string `json:"timeout,omitempty"`
	// Fuel is the WASM instruction budget of one call.
	Fuel int64 `json:"fuel,omitempty"`
	// MaxBody limits the object size a transform reads (default 32MiB).
	MaxBody string `json:"max_body,omitempty"`
}

// Extension point contracts (docs/design-study.md §10.2).
var apis = map[string]string{
	"hook/v1": "write hooks", "transform/v1": "object transforms", "event-target/v1": "event targets",
	"metadata/v1": "metadata extraction", "auth/v1": "authentication / authorization", "kms/v1": "key management",
	"backend/v1": "storage backends", "cli/v1": "CLI subcommands", "mcp-tool/v1": "MCP tools",
	"console/v1": "Console extensions", "job/v1": "scheduled jobs", "search/v1": "text search of object contents",
}

var runtimes = map[string]bool{"wasm": true, "grpc": true, "webhook": true, "exec": true, "go": true}

// Available reports what can run in this release.
var Available = map[string]bool{"webhook": true, "exec": true, "go": true, "wasm": true, "grpc": true}

var (
	nameRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,62}$`)
	semverRe = regexp.MustCompile(`^\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
	sizeRe   = regexp.MustCompile(`^(\d+)(KiB|MiB|GiB)$`)
)

// Problem is one validation finding.
type Problem struct {
	Field    string `json:"field"`
	Severity string `json:"severity"` // error | warning
	Message  string `json:"message"`
}

// Load reads and parses a manifest (YAML or JSON).
func Load(path string) (*Manifest, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	js := bytes.TrimSpace(raw)
	if len(js) == 0 || js[0] != '{' {
		v, err := yamlite.Unmarshal(raw)
		if err != nil {
			return nil, err
		}
		js, _ = json.Marshal(v)
	}
	var m Manifest
	dec := json.NewDecoder(bytes.NewReader(js))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("invalid manifest: %w", err)
	}
	return &m, nil
}

// Validate checks a manifest.
func (m *Manifest) Validate() []Problem {
	var ps []Problem
	errf := func(f, format string, a ...any) { ps = append(ps, Problem{f, "error", fmt.Sprintf(format, a...)}) }
	warn := func(f, format string, a ...any) { ps = append(ps, Problem{f, "warning", fmt.Sprintf(format, a...)}) }
	if !nameRe.MatchString(m.Name) {
		errf("name", "must be 2-63 characters of lowercase letters, digits and '-'")
	}
	if !semverRe.MatchString(m.Version) {
		errf("version", "must be a semantic version such as 1.0.0")
	}
	if _, ok := apis[m.API]; !ok {
		errf("api", "unknown extension point %q (see `pinion plugin apis`)", m.API)
	}
	if !runtimes[m.Runtime] {
		errf("runtime", "must be one of wasm, grpc, webhook, exec, go")
	} else if !Available[m.Runtime] {
		warn("runtime", "the %s runtime cannot run on this release", m.Runtime)
	}
	if m.Runtime == "wasm" && !strings.HasSuffix(m.Entry, ".wasm") {
		errf("entry", "a wasm plugin's entry is the .wasm file (relative to the manifest)")
	}
	if m.Runtime == "wasm" && m.API == "kms/v1" {
		errf("runtime", "kms/v1 plugins must use the grpc runtime")
	}
	if m.API == "search/v1" && m.Runtime != "grpc" {
		errf("runtime", "search/v1 plugins must use the grpc runtime (they keep an index on disk)")
	}
	if m.Limits.Fuel < 0 {
		errf("limits.fuel", "must be positive")
	}
	if m.Limits.MaxBody != "" && !sizeRe.MatchString(m.Limits.MaxBody) {
		errf("limits.max_body", "use a size such as 32MiB")
	}
	if m.Entry == "" {
		errf("entry", "is required (file, URL or executable)")
	}
	if m.Runtime == "webhook" && !strings.HasPrefix(m.Entry, "https://") && !strings.HasPrefix(m.Entry, "http://") {
		errf("entry", "a webhook plugin needs an http(s) URL")
	}
	for _, b := range m.Permissions.Buckets {
		if b == "" || strings.HasPrefix(b, "/") {
			errf("permissions.buckets", "%q must be BUCKET or BUCKET/PREFIX* (wildcards allowed)", b)
		}
	}
	for _, h := range m.Permissions.Network {
		if strings.Contains(h, "/") {
			errf("permissions.network", "%q must be a host or host:port", h)
		}
	}
	if m.Limits.Memory != "" {
		if mm := sizeRe.FindStringSubmatch(m.Limits.Memory); mm == nil {
			errf("limits.memory", "use a size such as 64MiB")
		} else if n, _ := strconv.Atoi(mm[1]); n == 0 {
			errf("limits.memory", "must be greater than zero")
		}
	}
	if m.Limits.Timeout != "" {
		if d, err := time.ParseDuration(m.Limits.Timeout); err != nil || d <= 0 {
			errf("limits.timeout", "use a duration such as 2s")
		}
	}
	switch m.OnError {
	case "", "fail-open", "fail-closed":
	default:
		errf("on_error", "must be fail-open or fail-closed")
	}
	if m.OnError == "" {
		warn("on_error", "not set; fail-closed (reject on plugin failure) is used")
	}
	return ps
}

// APIs returns the known extension points and their descriptions.
func APIs() map[string]string { return apis }
