# Pinion SDKs

Each SDK uses only its language's standard library. The plugin contract is [docs/plugins/abi-v1.md](../docs/plugins/abi-v1.md).

| SDK | WASM plugins | gRPC plugins | Admin API client | Other |
|---|---|---|---|---|
| [Go](go/) (`github.com/paps-jp/pinion/sdk/go`) | ✓ (`GOOS=wasip1`, `//go:wasmexport`) | ✓ (the same program, built natively) | ✓ (`admin`) | |
| [TypeScript / Node.js](ts/) (`pinion-sdk`) | ✓ AssemblyScript (`pinion-sdk/assembly`) | ✓ (`node:http2`) | ✓ (`AdminClient`) | webhook hooks (`webhookHook`) |
| [Rust](rust/) (`pinion-plugin`) | ✓ (`wasm32-wasip1`, `hook!` / `transform!` / `events!`) | | | |

## Start a plugin

```sh
pinion plugin new guard --type hook --lang go      # or --lang rust / --lang ts; --type transform|sink|kms
cd guard
pinion plugin test                                 # build + conformance checks + pinion-plugin.test.yaml
pinion plugin dev                                  # dev server on 127.0.0.1:9000, rebuilds and reloads on change
```

`--sdk PATH/TO/pinion/sdk` makes the new project use a local checkout of these SDKs.

## Samples

Every sample passes `pinion plugin test` in CI.

| Sample | Extension point | Language, runtime | What it does |
|---|---|---|---|
| [go/examples/hook-guard](go/examples/hook-guard) | hook/v1 | Go, WASM | Blocks file extensions and oversized objects |
| [go/examples/thumbnail](go/examples/thumbnail) | transform/v1 | Go, WASM | PNG thumbnails of PNG/JPEG/GIF images (hand-written bilinear scaling) |
| [go/examples/pii-mask](go/examples/pii-mask) | transform/v1 | Go, WASM | Masks e-mail addresses, phone and card numbers in text |
| [go/examples/kms-file](go/examples/kms-file) | kms/v1 | Go, gRPC | External key manager sealing keys with AES-256-GCM |
| [ts/examples/require-tags](ts/examples/require-tags) | hook/v1 | Node.js, gRPC | Requires tags (`x-amz-tagging`) on uploads |
| [ts/examples/slack-notify](ts/examples/slack-notify) | event-target/v1 | Node.js, gRPC | Posts bucket events to Slack |
| [ts/examples/as-key-guard](ts/examples/as-key-guard) | hook/v1 | AssemblyScript, WASM | Allows only configured key prefixes |
| [rust/examples/json-minify](rust/examples/json-minify) | transform/v1 | Rust, WASM | Minifies JSON on download |
| [rust/examples/content-type-guard](rust/examples/content-type-guard) | hook/v1 | Rust, WASM | Allows only configured content types |
