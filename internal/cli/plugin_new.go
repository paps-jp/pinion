// SPDX-License-Identifier: MIT OR Apache-2.0

package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"text/template"
)

// `pinion plugin new NAME --type hook|transform|sink|kms --lang go|rust|ts`

type scaffold struct {
	Name, Type, Lang, API, Runtime, Entry string
	Module                                string // Go module path
	SDK                                   string // local SDK directory ("" = released SDK)
	BuildCommand                          string // YAML flow list
	BuildEnv                              string // YAML flow map ("" = none)
}

var apiOfType = map[string]string{"hook": "hook/v1", "transform": "transform/v1", "sink": "event-target/v1", "kms": "kms/v1"}

const manifestTmpl = `# yaml-language-server: $schema=https://raw.githubusercontent.com/paps-jp/pinion/main/docs/schema/pinion-plugin.schema.json
name: {{.Name}}
version: 0.1.0
api: {{.API}}
runtime: {{.Runtime}}
entry: {{.Entry}}
{{- if eq .Lang "ts"}}
args: [index.mjs]
{{- end}}
description: TODO describe what {{.Name}} does.
on_error: fail-closed
config:
  example: "value"
{{- if eq .Type "kms"}}
permissions:
  secrets: [MASTER_KEY]
{{- else}}
permissions:
  buckets: []          # e.g. ["uploads", "media/incoming/*"]; empty = every bucket
{{- end}}
limits:
  timeout: 5s
{{- if eq .Runtime "wasm"}}
  memory: 64MiB
{{- end}}
{{- if .BuildCommand}}
build:
  command: {{.BuildCommand}}
{{- if .BuildEnv}}
  env: {{.BuildEnv}}
{{- end}}
{{- end}}
`

const testTmpl = `# Example calls checked by ` + "`pinion plugin test`" + ` (next to the built-in checks).
{{- if eq .Type "kms"}}
cases: []   # kms/v1 is covered by the built-in checks (generate, decrypt, context binding)
{{- else}}
cases:
{{- end}}
{{- if eq .Type "hook"}}
  - name: allows an ordinary upload
    write: {bucket: uploads, key: docs/report.pdf, size: 1000}
    expect: {allow: true}
  - name: denies executables
    write: {bucket: uploads, key: setup.exe, size: 1000}
    expect: {allow: false, reason_contains: "not allowed"}
{{- else if eq .Type "transform"}}
  - name: upper-cases text
    transform: {key: notes.txt, content_type: text/plain, body: "hello"}
    expect: {body: "HELLO"}
{{- else if eq .Type "sink"}}
  - name: accepts an upload event
    events: [{name: "s3:ObjectCreated:Put", bucket: uploads, key: a.txt, size: 3}]
    expect: {}
{{- end}}
`

const agentsTmpl = `# AGENTS.md — {{.Name}}

This is a Pinion plugin ({{.API}}, {{.Runtime}} runtime, {{.Lang}}). Instructions for AI coding agents:

- The contract is docs/plugins/abi-v1.md in the Pinion repository; the manifest is pinion-plugin.yaml
  (JSON Schema: docs/schema/pinion-plugin.schema.json). Keep ` + "`api`" + `, ` + "`runtime`" + ` and ` + "`entry`" + ` consistent.
- Build and check with ` + "`pinion plugin test`" + ` (builds with the manifest's build command, then runs the
  conformance checks and the cases in pinion-plugin.test.yaml). Add a case for every behaviour you add.
- Try it against a real server with ` + "`pinion plugin dev`" + ` (rebuilds and reloads on every change).
{{- if eq .Runtime "wasm"}}
- WASM plugins have no files and no network; use config values from the manifest instead. Keep calls fast:
  every call has an instruction budget (limits.fuel) and a timeout.
{{- else}}
- gRPC plugins run as a child process. They only see the environment variables listed in permissions.secrets.
{{- end}}
- Never log secrets or object contents. Return a clear reason when denying a write; it is shown to the client.
- Use only the standard library and the Pinion SDK.
`

const readmeTmpl = `# {{.Name}}

A Pinion {{.API}} plugin written in {{.Lang}}.

` + "```sh" + `
pinion plugin test          # build + conformance checks + pinion-plugin.test.yaml
pinion plugin dev           # dev server on 127.0.0.1:9000 that reloads on change
` + "```" + `

Install it by copying this directory (with the built {{.Entry}}) into the server's PINION_PLUGINS_DIR and running
` + "`pinion plugin reload ALIAS {{.Name}}`" + `.
`

var langFiles = map[string]map[string]string{
	"go": {
		"go.mod": `module {{.Module}}

go 1.24

require github.com/paps-jp/pinion/sdk/go v0.0.0
{{- if .SDK}}

replace github.com/paps-jp/pinion/sdk/go => {{.SDK}}/go
{{- end}}
`,
		"main.go": `// Command {{.Name}} is a Pinion {{.API}} plugin.
package main

import (
{{- if eq .Type "hook"}}
	"strings"
{{- else if eq .Type "transform"}}
	"bytes"
{{- else if eq .Type "kms"}}
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os"
{{- end}}

	"github.com/paps-jp/pinion/sdk/go/plugin"
)

func init() {
	plugin.SetInfo("{{.Name}}", "0.1.0")
{{- if eq .Type "hook"}}
	plugin.HandleWrite(func(r *plugin.WriteRequest) *plugin.WriteResponse {
		if strings.HasSuffix(strings.ToLower(r.Key), ".exe") {
			return plugin.Deny("executables are not allowed")
		}
		return plugin.Allow()
	})
{{- else if eq .Type "transform"}}
	plugin.HandleTransform(func(r *plugin.TransformRequest) *plugin.TransformResponse {
		return &plugin.TransformResponse{Body: bytes.ToUpper(r.Body)}
	})
{{- else if eq .Type "sink"}}
	plugin.HandleEvents(func(r *plugin.EventRequest) *plugin.EventResponse {
		for _, e := range r.Events {
			plugin.Logf(plugin.LevelInfo, "%s %s/%s (%d bytes)", e.Name, e.Bucket, e.Key, e.Size)
		}
		return &plugin.EventResponse{}
	})
{{- else}}
	plugin.HandleKMS(func(r *plugin.GenerateKeyRequest) (*plugin.GenerateKeyResponse, error) {
		a, err := aead()
		if err != nil {
			return nil, err
		}
		key, nonce := make([]byte, 32), make([]byte, a.NonceSize())
		rand.Read(key)
		rand.Read(nonce)
		return &plugin.GenerateKeyResponse{Plaintext: key, Ciphertext: a.Seal(nonce, nonce, key, r.Context)}, nil
	}, func(r *plugin.DecryptRequest) (*plugin.DecryptResponse, error) {
		a, err := aead()
		if err != nil {
			return nil, err
		}
		n := a.NonceSize()
		if len(r.Ciphertext) < n {
			return nil, errors.New("sealed key too short")
		}
		key, err := a.Open(nil, r.Ciphertext[:n], r.Ciphertext[n:], r.Context)
		return &plugin.DecryptResponse{Plaintext: key}, err
	})
{{- end}}
}
{{- if eq .Type "kms"}}

// aead seals keys with MASTER_KEY (base64 of 32 bytes). Replace it with
// calls to your key manager.
func aead() (cipher.AEAD, error) {
	k, err := base64.StdEncoding.DecodeString(os.Getenv("MASTER_KEY"))
	if err != nil || len(k) != 32 {
		return nil, errors.New("MASTER_KEY must be base64 of 32 bytes")
	}
	b, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}
{{- end}}

func main() { plugin.Main() }
`,
		".gitignore": "*.wasm\n{{.Name}}\n{{.Name}}.exe\n",
	},
	"rust": {
		"Cargo.toml": `[package]
name = "{{.Name}}"
version = "0.1.0"
edition = "2021"

[lib]
crate-type = ["cdylib"]

[dependencies]
{{- if .SDK}}
pinion-plugin = { path = "{{.SDK}}/rust" }
{{- else}}
pinion-plugin = { git = "https://github.com/paps-jp/pinion" }
{{- end}}

[profile.release]
opt-level = "s"
lto = true
`,
		"src/lib.rs": `//! {{.Name}}: a Pinion {{.API}} plugin.
{{- if eq .Type "hook"}}
use pinion_plugin::{WriteRequest, WriteResponse};

fn decide(req: &WriteRequest) -> WriteResponse {
    if req.key.to_lowercase().ends_with(".exe") {
        return WriteResponse::deny("executables are not allowed");
    }
    WriteResponse::allow()
}

pinion_plugin::hook!(decide);
{{- else if eq .Type "transform"}}
use pinion_plugin::{TransformRequest, TransformResponse};

fn transform(req: &TransformRequest) -> TransformResponse {
    TransformResponse::body(req.body.to_ascii_uppercase())
}

pinion_plugin::transform!(transform);
{{- else}}
use pinion_plugin::{EventRequest, EventResponse};

fn on_events(req: &EventRequest) -> EventResponse {
    for e in &req.events {
        pinion_plugin::log(pinion_plugin::INFO, &format!("{} {}/{} ({} bytes)", e.name, e.bucket, e.key, e.size));
    }
    EventResponse::ok()
}

pinion_plugin::events!(on_events);
{{- end}}
`,
		".gitignore": "target/\n*.wasm\n",
	},
	"ts": {
		"package.json": `{
  "name": "{{.Name}}",
  "version": "0.1.0",
  "private": true,
  "type": "module",
  "dependencies": {
{{- if .SDK}}
    "pinion-sdk": "file:{{.SDK}}/ts"
{{- else}}
    "pinion-sdk": "^0.1.0"
{{- end}}
  }
}
`,
		"index.mjs": `// {{.Name}}: a Pinion {{.API}} plugin (gRPC runtime, Node.js 20+).
import { plugin } from "pinion-sdk";

plugin.setInfo("{{.Name}}", "0.1.0");
{{- if eq .Type "hook"}}
plugin.handleWrite(async (req) => {
  if (req.key.toLowerCase().endsWith(".exe")) return plugin.deny("executables are not allowed");
  return plugin.allow();
});
{{- else if eq .Type "transform"}}
plugin.handleTransform(async (req) => ({ body: Buffer.from(req.body.toString("utf8").toUpperCase()) }));
{{- else if eq .Type "sink"}}
plugin.handleEvents(async (req) => {
  for (const e of req.events) plugin.log("info", e.name + " " + e.bucket + "/" + e.key);
  return {};
});
{{- else}}
import { createCipheriv, createDecipheriv, randomBytes } from "node:crypto";
const master = Buffer.from(process.env.MASTER_KEY ?? "", "base64"); // replace with your key manager
plugin.handleKMS({
  async generateKey(req) {
    const key = randomBytes(32), iv = randomBytes(12);
    const c = createCipheriv("aes-256-gcm", master, iv).setAAD(req.context);
    const sealed = Buffer.concat([iv, c.update(key), c.final(), c.getAuthTag()]);
    return { plaintext: key, ciphertext: sealed };
  },
  async decrypt(req) {
    const s = req.ciphertext, d = createDecipheriv("aes-256-gcm", master, s.subarray(0, 12)).setAAD(req.context);
    d.setAuthTag(s.subarray(s.length - 16));
    return { plaintext: Buffer.concat([d.update(s.subarray(12, s.length - 16)), d.final()]) };
  },
});
{{- end}}

plugin.main();
`,
		".gitignore": "node_modules/\n",
	},
}

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,62}$`)

func runPluginNew(a *App, args []string) error {
	fl := newFlags()
	typ := fl.String("type", "hook")
	lang := fl.String("lang", "go")
	parent := fl.String("dir", ".")
	sdk := fl.String("sdk", "")
	pos, err := fl.Parse(args)
	if err != nil {
		return err
	}
	if len(pos) != 1 || !nameRe.MatchString(pos[0]) {
		return usagef("expected `pinion plugin new NAME --type hook|transform|sink|kms --lang go|rust|ts` (NAME: lowercase letters, digits and '-')")
	}
	s := scaffold{Name: pos[0], Type: *typ, Lang: *lang, Module: "example.com/" + pos[0]}
	var ok bool
	if s.API, ok = apiOfType[s.Type]; !ok {
		return usagef("--type must be hook, transform, sink or kms")
	}
	if _, ok := langFiles[s.Lang]; !ok {
		return usagef("--lang must be go, rust or ts")
	}
	if *sdk != "" {
		abs, err := filepath.Abs(*sdk)
		if err != nil {
			return err
		}
		if _, err := os.Stat(filepath.Join(abs, s.Lang)); err != nil {
			return usagef("--sdk must be Pinion's sdk directory (with go/, rust/ and ts/): %v", err)
		}
		s.SDK = filepath.ToSlash(abs)
	}
	exe := s.Name
	switch {
	case s.Lang == "ts":
		s.Runtime, s.Entry = "grpc", "node"
	case s.Lang == "rust" && s.Type == "kms":
		return usagef("kms plugins use the gRPC runtime: choose --lang go or --lang ts")
	case s.Lang == "rust":
		s.Runtime = "wasm"
		s.Entry = "target/wasm32-wasip1/release/" + strings.ReplaceAll(s.Name, "-", "_") + ".wasm"
		s.BuildCommand = "[cargo, build, --release, --target, wasm32-wasip1]"
	case s.Type == "kms":
		s.Runtime, s.Entry = "grpc", "./"+exe
		s.BuildCommand = "[go, build, -o, " + exe + ", .]"
	default:
		s.Runtime, s.Entry = "wasm", "plugin.wasm"
		s.BuildCommand = "[go, build, -buildmode=c-shared, -o, plugin.wasm, .]"
		s.BuildEnv = `{GOOS: wasip1, GOARCH: wasm, CGO_ENABLED: "0"}`
	}
	if s.Lang == "ts" && s.SDK != "" {
		s.BuildCommand = "[npm, install, --no-audit, --no-fund]"
	}
	dir := filepath.Join(*parent, s.Name)
	if _, err := os.Stat(dir); err == nil {
		return fmt.Errorf("%s already exists", dir)
	}
	files := map[string]string{"pinion-plugin.yaml": manifestTmpl, "pinion-plugin.test.yaml": testTmpl, "AGENTS.md": agentsTmpl, "README.md": readmeTmpl}
	for k, v := range langFiles[s.Lang] {
		files[k] = v
	}
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		t, err := template.New(n).Parse(files[n])
		if err != nil {
			return err
		}
		var b strings.Builder
		if err := t.Execute(&b, s); err != nil {
			return err
		}
		p := filepath.Join(dir, filepath.FromSlash(n))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
			return err
		}
	}
	a.emit(map[string]any{"dir": dir, "name": s.Name, "api": s.API, "runtime": s.Runtime, "lang": s.Lang},
		fmt.Sprintf("Created %s (%s, %s runtime, %s).\nNext: cd %s && pinion plugin test", dir, s.API, s.Runtime, s.Lang, dir))
	return nil
}
