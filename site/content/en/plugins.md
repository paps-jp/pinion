---
title: Plugins
description: Build and install CLI plugins and WASM or gRPC server plugins that check writes, transform downloads, receive events and manage keys externally.
---

Pinion has two kinds of plugins, so you can add features without changing the server. **CLI plugins** add your own subcommands to the `pinion` command. **Server plugins** run inside the server and check writes, transform objects on download, receive events or manage encryption keys in an external system. A server plugin is either a WebAssembly (WASM) module or a child process that speaks gRPC. SDKs for Go, TypeScript and Rust come with commands that scaffold, test and live-reload a plugin. The formal contract between plugins and Pinion is [docs/plugins/abi-v1.md](https://github.com/paps-jp/pinion/blob/main/docs/plugins/abi-v1.md).

## CLI plugins

When you type `pinion foo` and `foo` is not a built-in command, Pinion looks for an executable named `pinion-foo` on PATH and runs it, the way git and kubectl do. The remaining arguments, standard input and output and the exit code pass through unchanged.

1. Create the executable.

   ```sh
   cat > ~/bin/pinion-hello <<'EOF'
   #!/bin/sh
   echo "hello from a plugin (output: $PINION_OUTPUT, args: $*)"
   EOF
   chmod +x ~/bin/pinion-hello
   ```

2. Run it.

   ```sh
   pinion hello world
   ```

   ```text
   hello from a plugin (output: text, args: world)
   ```

3. List the CLI plugins Pinion finds.

   ```sh
   pinion plugin list
   ```

   ```text
   cli      pinion hello            /home/you/bin/pinion-hello
   ```

Besides the normal environment, the plugin receives:

| Variable | Value |
|---|---|
| `PINION_PLUGIN_API` | `cli/v1` |
| `PINION_CONFIG_DIR` | The CLI configuration directory (where the aliases live) |
| `PINION_OUTPUT` | `text`, or `json` when `--output json` was given |

On Windows, `pinion-foo.exe` and `pinion-foo.cmd` are found too.

## Server plugin types

| Type (api) | What it does | WASM | gRPC |
|---|---|---|---|
| `hook/v1` | Allows or denies a write (PutObject, CopyObject, CreateMultipartUpload) | yes | yes |
| `transform/v1` | Rewrites an object while it is downloaded (`GET ...?x-pinion-transform=NAME`) | yes | yes |
| `event-target/v1` | Receives bucket notifications (`arn:pinion:sqs::NAME:plugin`) | yes | yes |
| `kms/v1` | Issues and opens the keys of encrypted objects (`PINION_KMS_PLUGIN=NAME`) | no | yes |

`pinion plugin apis` prints every name a manifest may use. This release of the server runs only the four types above.

### hook/v1: check writes

The plugin receives the write (bucket, key, size, Content-Type, metadata, tags and the user) and allows or denies it. A denial reaches the client as `AccessDenied` with the reason:

```text
pinion: AccessDenied: The write was rejected by the policy hook plugins: guard: executables are not allowed
  hint: guard: executables are not allowed
```

An HTTP hook configured only through environment variables (`PINION_HOOK_PUT_*`) is also available; see [Event notifications and hooks](/events/).

### transform/v1: transform downloads

Add `x-pinion-transform=NAME` to a signed GET (or send the header `X-Pinion-Transform: NAME`) and Pinion returns the plugin's output instead of the stored bytes. Query parameters named `x-pinion-param-<name>=<value>` are passed to the plugin as arguments.

```sh
curl --aws-sigv4 "aws:amz:us-east-1:s3" --user "$AK:$SK" \
  "http://127.0.0.1:9000/docs/contact.txt?x-pinion-transform=pii-mask"
```

```text
Contact: ****e@example.com, ***-****-**78
```

- The GET permission (`s3:GetObject`) is checked as usual.
- Range and `partNumber` cannot be combined with a transform.
- Objects larger than `limits.max_body` (default 32 MiB) are refused.
- The response carries `X-Pinion-Transform: NAME` and no `ETag`.
- When the plugin fails, the GET fails with `TransformFailed`.

### event-target/v1: receive events

An event plugin becomes a notification target with the ARN `arn:pinion:sqs::<plugin name>:plugin`. Like any target, it gets the disk queue, retries, the DLQ and replays.

```sh
pinion events add local/uploads arn:pinion:sqs::slack-notify:plugin --event put
```

> [!NOTE]
> Only the `event-target/v1` plugins loaded when the server starts become targets. Restart the server after adding a new one. Replacing an existing plugin with `pinion plugin reload` needs no restart.

### kms/v1: external key management

The plugin has an external key manager (KMS) issue the key of each object, and Pinion stores only the sealed form. It runs only as gRPC. Set `PINION_KMS_PLUGIN` to the plugin's name and new SSE-S3 and SSE-KMS objects get their keys from it. Without `PINION_PLUGINS_DIR` the server refuses to start. See [Encryption](/encryption/).

```sh
PINION_PLUGINS_DIR=/etc/pinion/plugins PINION_KMS_PLUGIN=kms-file pinion server /data
```

## Install plugins

Each server plugin lives in its own directory with its manifest, `pinion-plugin.yaml`, and its WASM module or executable.

```text
/etc/pinion/plugins/
├── guard/
│   ├── pinion-plugin.yaml
│   └── plugin.wasm
└── pii-mask/
    ├── pinion-plugin.yaml
    └── plugin.wasm
```

1. Start the server with the parent directory (or `--plugins-dir`).

   ```sh
   PINION_PLUGINS_DIR=/etc/pinion/plugins pinion server /data
   ```

2. Check what was loaded.

   ```sh
   pinion plugin status local
   ```

   ```text
   NAME      VERSION  API           RUNTIME  STATE  CALLS  FAILURES  LAST ERROR
   guard     0.1.0    hook/v1       wasm     ready  0      0
   pii-mask  1.0.0    transform/v1  wasm     ready  0      0
   ```

3. Reload after replacing files. With a name, only that plugin is reloaded; without one, the whole directory is read again. Reload without a name to pick up a new directory.

   ```sh
   pinion plugin reload local guard
   pinion plugin reload local
   ```

A plugin that fails to load shows `STATE` `error` with the reason in `LAST ERROR`; the other plugins and the server keep running. `STATE` is one of `ready`, `starting`, `restarting`, `failing` (cannot be started), `circuit-open` (calls paused after repeated failures) and `stopped`.

## Manifest

```yaml
name: guard
version: 1.0.0
api: hook/v1
runtime: wasm            # or grpc
entry: plugin.wasm       # grpc: the executable
args: []                 # grpc: arguments of the executable
description: Denies executables.
on_error: fail-closed    # fail-open lets writes through when the plugin fails
config:                  # handed to the plugin with every call (strings only)
  max_size: "10485760"
permissions:
  buckets: ["uploads", "media/incoming/*"]   # where it applies (default: every bucket)
  secrets: ["VAULT_TOKEN"]                   # grpc: environment variables it may see
limits:
  memory: 64MiB
  fuel: 2000000000
  timeout: 5s
  max_body: 32MiB
build:                   # used by pinion plugin test and dev (ignored by the server)
  command: [go, build, -buildmode=c-shared, -o, plugin.wasm, .]
  env: {GOOS: wasip1, GOARCH: wasm, CGO_ENABLED: "0"}
```

| Field | Required | Meaning |
|---|---|---|
| `name` | yes | 2-63 lowercase letters, digits and `-` |
| `version` | yes | Semantic version such as `1.0.0` |
| `api` | yes | `hook/v1`, `transform/v1`, `event-target/v1` or `kms/v1` |
| `runtime` | yes | `wasm` or `grpc`; `kms/v1` needs `grpc` |
| `entry` | yes | `wasm`: the `.wasm` file; `grpc`: the executable, relative to the manifest. A name without `/` (such as `node`) is looked up on PATH when the plugin directory does not have it |
| `args` | | Arguments of a `grpc` executable |
| `on_error` | | `fail-closed` (default) or `fail-open` |
| `config` | | Settings handed to the plugin (string keys and values) |
| `permissions.buckets` | | `BUCKET` or `BUCKET/PREFIX*` patterns with `*` wildcards; empty means every bucket |
| `permissions.secrets` | | Environment variables a `grpc` plugin may see |
| `limits` | | See "Limits and isolation" below |
| `build` | | Build command and environment used by `pinion plugin test` and `pinion plugin dev` |

The manifest's JSON Schema is [docs/schema/pinion-plugin.schema.json](https://github.com/paps-jp/pinion/blob/main/docs/schema/pinion-plugin.schema.json). Check a manifest before installing it with `pinion plugin validate`:

```sh
pinion plugin validate guard/pinion-plugin.yaml
```

```text
guard 0.1.0 (hook/v1, wasm) is valid.
```

> [!NOTE]
> The schema also has `permissions.network`. In this release it is only checked for its format and does not restrict network access. WASM plugins have no network access in any case.

## Limits and isolation

### WASM

WASM plugins run in Pinion's built-in interpreter (it passes the official WebAssembly 2.0 core test suite; SIMD and threads are not supported). They cannot reach files or the network. The available WASI calls (the system interface a WASM module can call) are arguments, environment (`PINION_PLUGIN=<name>`), clocks, random numbers, stdout and stderr (written to the server log) and sleeping.

| `limits` field | Default | Meaning |
|---|---|---|
| `memory` | `64MiB` | Memory limit |
| `fuel` | `2000000000` | Instructions one call may execute |
| `timeout` | `5s` | Time limit of one call |
| `max_body` | `32MiB` | Largest object a `transform/v1` plugin reads |

Instances (running copies of the module) are reused between calls and replaced after a trap. A plugin may cache data in memory but must not rely on it staying there.

### gRPC

A gRPC plugin is a child process that Pinion starts and supervises.

- It sees only harmless variables such as `PATH`, `HOME` and the temporary directories, plus the names in `permissions.secrets`. The server's own credentials are never passed on.
- It receives `PINION_PLUGIN_TOKEN`, `PINION_PLUGIN_PROTOCOL=1` and `PINION_PLUGIN_NAME`. It listens on a loopback TCP port, prints `pinion-plugin|1|tcp|127.0.0.1:PORT` as its first line, serves `pinion.plugin.v1.Plugin` over HTTP/2 without TLS and rejects calls without `authorization: Bearer <PINION_PLUGIN_TOKEN>`. The SDKs handle all of this.
- Later lines of stdout and all of stderr go to the server log.
- Each call is limited by `limits.timeout` (default 5 seconds).

| Event | What Pinion does |
|---|---|
| No first line within 15 seconds | The start fails |
| The process exits | Restart after 1 second; repeated failures double the delay up to 30 seconds |
| 3 failed health checks in a row (`grpc.health.v1.Health/Check`, every 15 seconds) | Stop the process and restart it |
| 5 failed calls in a row | Stop calling the plugin for 30 seconds (circuit breaker) |

### Behaviour on errors

| Type | When the plugin fails or times out |
|---|---|
| `hook/v1` | `fail-closed`: the write is denied with `AccessDenied`; `fail-open`: it is allowed |
| `transform/v1` | The GET fails with `TransformFailed` |
| `event-target/v1` | The delivery is retried, then moved to the DLQ (`pinion events retry` re-sends it) |
| `kms/v1` | Reads and writes of objects encrypted by the plugin fail |

## SDKs

The SDKs live in [sdk/](https://github.com/paps-jp/pinion/tree/main/sdk) and use only their language's standard library.

| SDK | WASM | gRPC | Other |
|---|---|---|---|
| Go (`github.com/paps-jp/pinion/sdk/go`, Go 1.24+) | yes (`GOOS=wasip1`) | yes (the same program built natively) | Admin API client (`admin`) |
| TypeScript / Node.js (`pinion-sdk`, Node.js 20+) | yes (AssemblyScript, `pinion-sdk/assembly`) | yes | Admin API client (`AdminClient`), HTTP hooks (`webhookHook`) |
| Rust (`pinion-plugin`) | yes (`wasm32-wasip1`) | no | |

| Type | Go | TypeScript (gRPC) | AssemblyScript | Rust |
|---|---|---|---|---|
| `hook/v1` | `plugin.HandleWrite` | `plugin.handleWrite` | `onWrite` | `hook!` |
| `transform/v1` | `plugin.HandleTransform` | `plugin.handleTransform` | `onTransform` | `transform!` |
| `event-target/v1` | `plugin.HandleEvents` | `plugin.handleEvents` | `onEvents` | `events!` |
| `kms/v1` | `plugin.HandleKMS` | `plugin.handleKMS` | no | no |

A panic or exception in a handler does not crash the plugin: it becomes a denial (hooks) or an error (transforms, events). In Rust a panic fails the call and the instance is replaced.

## Create a plugin (Go walk-through)

This walk-through builds a `hook/v1` plugin in Go, tests it and installs it on a server. It needs Go 1.24 or later.

1. Get the repository so the SDK is available locally.

   ```sh
   git clone https://github.com/paps-jp/pinion ~/src/pinion
   ```

2. Create the project. `--sdk` makes it use the local SDK.

   ```sh
   pinion plugin new guard --type hook --lang go --sdk ~/src/pinion/sdk
   cd guard
   ```

   ```text
   Created guard (hook/v1, wasm runtime, go).
   Next: cd guard && pinion plugin test
   ```

   It contains `pinion-plugin.yaml` (the manifest), `pinion-plugin.test.yaml` (example calls), `main.go`, `go.mod`, `README.md` and `AGENTS.md` (instructions for AI coding agents).

3. Write the logic in `main.go`. The scaffold already denies `.exe` files; this adds a size check whose limit comes from the manifest's `config`.

   ```go
   package main

   import (
   	"strconv"
   	"strings"

   	"github.com/paps-jp/pinion/sdk/go/plugin"
   )

   func init() {
   	plugin.SetInfo("guard", "0.1.0")
   	plugin.HandleWrite(func(r *plugin.WriteRequest) *plugin.WriteResponse {
   		if strings.HasSuffix(strings.ToLower(r.Key), ".exe") {
   			return plugin.Deny("executables are not allowed")
   		}
   		if max, err := strconv.ParseInt(r.Config["max_size"], 10, 64); err == nil && r.Size > max {
   			return plugin.Deny("objects larger than " + r.Config["max_size"] + " bytes are not allowed")
   		}
   		return plugin.Allow()
   	})
   }

   func main() { plugin.Main() }
   ```

   Add the value to the manifest's `config`:

   ```yaml
   config:
     max_size: "104857600"
   ```

4. Add example calls. `pinion plugin test` runs every entry of `cases` in `pinion-plugin.test.yaml`.

   ```yaml
   cases:
     - name: allows an ordinary upload
       write: {bucket: uploads, key: docs/report.pdf, size: 1000}
       expect: {allow: true}
     - name: denies executables
       write: {bucket: uploads, key: setup.exe, size: 1000}
       expect: {allow: false, reason_contains: "not allowed"}
     - name: denies large objects
       write: {bucket: uploads, key: big.iso, size: 200000000}
       expect: {allow: false, reason_contains: "larger than"}
   ```

5. Build and test. The command builds with the manifest's `build` section, runs the conformance checks of the plugin type (checks that it behaves as the contract requires) and then the `cases`.

   ```sh
   pinion plugin test
   ```

   ```text
   building guard: go build -buildmode=c-shared -o plugin.wasm .
   PASS  loads                                              68ms
   PASS  hook/v1: decides on an ordinary write                0s
   PASS  hook/v1: answers an empty request                    0s
   PASS  hook/v1: handles concurrent calls                  15ms
   PASS  case: allows an ordinary upload                      0s
   PASS  case: denies executables                             0s
   PASS  case: denies large objects                           0s
   guard 0.1.0 (hook/v1, wasm): all 7 checks passed.
   ```

   Any failure ends with exit code 1. `--no-build` skips the build.

6. Try it against a real server. `pinion plugin dev` starts a dev-mode server with the plugin loaded and rebuilds and reloads it whenever a file changes.

   ```sh
   pinion plugin dev --address 127.0.0.1:9010
   ```

   ```text
   Plugin dev server for guard (hook/v1) at http://127.0.0.1:9010
     credentials: pinionadmin / pinionadmin
     try: pinion alias set dev http://127.0.0.1:9010 pinionadmin pinionadmin
     then: pinion mb dev/test && pinion cp FILE dev/test/  (the hook decides)
   Watching for changes (Ctrl+C to stop).
   ```

   In another terminal, follow the hints:

   ```sh
   pinion alias set dev http://127.0.0.1:9010 pinionadmin pinionadmin
   pinion mb dev/test
   pinion cp ./setup.exe dev/test/     # fails with AccessDenied
   ```

7. Install it. Copy the directory (with the built `plugin.wasm`) into the server's `PINION_PLUGINS_DIR` and reload.

   ```sh
   cp -r ../guard /etc/pinion/plugins/
   pinion plugin reload local
   pinion plugin status local
   ```

| `pinion plugin` subcommand | Flags | Meaning |
|---|---|---|
| `new NAME` | `--type hook\|transform\|sink\|kms` (default `hook`), `--lang go\|rust\|ts` (default `go`), `--dir DIR` (default `.`), `--sdk DIR` | Create a project; `sink` means `event-target/v1` |
| `test [DIR]` | `--no-build` | Build, then run the conformance checks and `pinion-plugin.test.yaml` |
| `dev [DIR]` | `--address` (default `127.0.0.1:9000`), `--no-build` | Run a development server that reloads on changes |
| `validate FILE` | | Check a manifest |
| `status ALIAS` | | Show the plugins loaded by a server |
| `reload ALIAS [NAME]` | | Reload plugins |
| `list` | | Show the CLI plugins on PATH |
| `apis` | | Show the `api` names a manifest may use |

What `plugin new` produces for each language:

| `--lang` | Runtime | Notes |
|---|---|---|
| `go` | WASM (gRPC for `kms`) | Built with `go build` |
| `rust` | WASM | No `kms`; needs `rustup target add wasm32-wasip1` |
| `ts` | gRPC (`entry: node`, `args: [index.mjs]`) | Node.js 20+. There is no scaffold for AssemblyScript WASM plugins; start from the `as-key-guard` sample |

> [!WARNING]
> `pinion plugin dev` does not register `event-target/v1` plugins as notification targets. The hint it prints, `pinion events add dev/BUCKET arn:pinion:sqs::NAME:plugin`, fails with an unknown-ARN error. Test event plugins with `events` cases in `pinion plugin test`, or on a server started with `PINION_PLUGINS_DIR`.

### Writing test cases

Entries of `cases` in `pinion-plugin.test.yaml` depend on the plugin type:

| Type | Input | Expected result (`expect`) |
|---|---|---|
| `hook/v1` | `write: {operation, bucket, key, size, content_type, metadata, tags, principal}` | `allow`, `reason_contains` |
| `transform/v1` | `transform: {bucket, key, content_type, body or body_file, params, metadata}` | `body`, `body_contains`, `content_type`, `error_contains`, `image_width` |
| `event-target/v1` | `events: [{name, bucket, key, size}]` | `{}` (no error), `error_contains` |

For `kms/v1`, the built-in conformance checks cover key generation, decryption and that a key sealed for one object cannot be opened for another.

## WASM ABI (without an SDK)

A WASM module written without an SDK must follow these rules:

- Export its memory and `pinion_alloc(size: i32) -> i32`, which returns a buffer of `size` bytes.
- Export `pinion_hook`, `pinion_transform` or `pinion_event` (by type) as `(ptr: i32, len: i32) -> i64`. Pinion writes the protobuf request into a buffer from `pinion_alloc` and calls the function; the result packs the location and length of the protobuf response as `ptr << 32 | len`.
- Modules that export `_initialize` (such as Go's `-buildmode=c-shared`) are initialized once per instance.
- The host function `pinion.log(level: i32, ptr: i32, len: i32)` writes to the server log (0 debug, 1 info, 2 warn, 3 error).

The messages are defined in [proto/pinion/plugin/v1/plugin.proto](https://github.com/paps-jp/pinion/blob/main/proto/pinion/plugin/v1/plugin.proto).

## Samples

Every sample passes `pinion plugin test` in CI.

| Sample | Type | Language, runtime | What it does |
|---|---|---|---|
| [go/examples/hook-guard](https://github.com/paps-jp/pinion/tree/main/sdk/go/examples/hook-guard) | `hook/v1` | Go, WASM | Denies listed file extensions and oversized objects |
| [go/examples/thumbnail](https://github.com/paps-jp/pinion/tree/main/sdk/go/examples/thumbnail) | `transform/v1` | Go, WASM | PNG thumbnails of PNG, JPEG and GIF images (width via `x-pinion-param-width`) |
| [go/examples/pii-mask](https://github.com/paps-jp/pinion/tree/main/sdk/go/examples/pii-mask) | `transform/v1` | Go, WASM | Masks e-mail addresses, phone numbers and card numbers in text |
| [go/examples/kms-file](https://github.com/paps-jp/pinion/tree/main/sdk/go/examples/kms-file) | `kms/v1` | Go, gRPC | Seals keys with a master key (`KMS_FILE_MASTER_KEY`) and AES-256-GCM |
| [ts/examples/require-tags](https://github.com/paps-jp/pinion/tree/main/sdk/ts/examples/require-tags) | `hook/v1` | Node.js, gRPC | Denies uploads without the required tags |
| [ts/examples/slack-notify](https://github.com/paps-jp/pinion/tree/main/sdk/ts/examples/slack-notify) | `event-target/v1` | Node.js, gRPC | Posts bucket events to Slack (`SLACK_WEBHOOK_URL`) |
| [ts/examples/as-key-guard](https://github.com/paps-jp/pinion/tree/main/sdk/ts/examples/as-key-guard) | `hook/v1` | AssemblyScript, WASM | Allows only keys under configured prefixes |
| [rust/examples/json-minify](https://github.com/paps-jp/pinion/tree/main/sdk/rust/examples/json-minify) | `transform/v1` | Rust, WASM | Minifies JSON on download |
| [rust/examples/content-type-guard](https://github.com/paps-jp/pinion/tree/main/sdk/rust/examples/content-type-guard) | `hook/v1` | Rust, WASM | Allows only listed content types |

## Troubleshooting

- **`STATE` is `error`**: read `LAST ERROR`. For manifest mistakes, `pinion plugin validate` points at the field. For WASM, check that the `entry` file was built.
- **A gRPC plugin keeps `restarting`**: the plugin's stderr is in the server log. Check that it prints `pinion-plugin|1|tcp|...` first and that the variables it needs are listed in `permissions.secrets`.
- **Every write is denied**: a `fail-closed` hook is failing or its circuit breaker is open (`circuit-open`). Check `LAST ERROR` in `pinion plugin status`.
- **A transform answers `InvalidRequest`**: the plugin name is wrong, `permissions.buckets` does not cover the bucket, the object is larger than `max_body`, or the request has a Range.

## Related

- [Event notifications and hooks](/events/)
- [Encryption](/encryption/)
- [AI agents](/ai-agents/)
- [CLI reference](/reference/cli/)
- [Environment variables](/reference/environment/)
- [Plugin contract (abi-v1.md)](https://github.com/paps-jp/pinion/blob/main/docs/plugins/abi-v1.md)
