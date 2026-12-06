# Plugin contract v1

Pinion runs plugins in two runtimes: **WASM** (in its own interpreter, sandboxed, no files, no network) and **gRPC** (a child process Pinion starts and supervises). Both use the same protobuf messages: [`proto/pinion/plugin/v1/plugin.proto`](../../proto/pinion/plugin/v1/plugin.proto).

| Extension point | What it does | WASM export | gRPC method |
|---|---|---|---|
| `hook/v1` | Allows or denies a write (PutObject, CopyObject, CreateMultipartUpload) | `pinion_hook` | `BeforeWrite` |
| `transform/v1` | Rewrites an object while it is downloaded (`GET ...?x-pinion-transform=NAME`) | `pinion_transform` | `Transform` |
| `event-target/v1` | Receives bucket notifications (`arn:pinion:sqs::NAME:plugin`) | `pinion_event` | `OnEvents` |
| `kms/v1` | Issues and opens the keys of encrypted objects (`PINION_KMS_PLUGIN=NAME`) | — | `GenerateKey`, `Decrypt` |
| `search/v1` | Indexes the contents of objects and answers `text:` searches (`pinion search ... 'text:WORD'`); Pinion ships one, `pinion-search-text` | — | `IndexObjects`, `SearchText`, `IndexStatus`, `DropIndex`, `ListSkipped`, `Count` (optional) |

## SDKs and tools

SDKs for Go, TypeScript (Node.js gRPC plugins and AssemblyScript WASM plugins) and Rust live in [`sdk/`](../../sdk/) with nine samples. `pinion plugin new NAME --type hook|transform|sink|kms --lang go|rust|ts` creates a project (manifest, code, test cases, AGENTS.md); `pinion plugin test` builds it (the manifest's `build` section) and runs the conformance checks of its extension point plus the cases in `pinion-plugin.test.yaml`; `pinion plugin dev` runs a development server that rebuilds and reloads the plugin on every change.

## Installing

Each plugin is a directory with a manifest, `pinion-plugin.yaml` ([JSON Schema](../schema/pinion-plugin.schema.json)), next to its module or executable. Start the server with the parent directory:

```sh
PINION_PLUGINS_DIR=/etc/pinion/plugins pinion server /data
pinion plugin status local          # loaded plugins, calls, failures, last error
pinion plugin reload local guard    # after replacing the files
```

```yaml
name: guard
version: 1.0.0
api: hook/v1
runtime: wasm            # or grpc
entry: guard.wasm        # grpc: the executable (args: [...] for arguments)
on_error: fail-closed    # fail-open lets writes through when the plugin fails
config:                  # handed to the plugin with every call
  max_size: "10485760"
permissions:
  buckets: ["uploads", "media/incoming/*"]   # where it applies (default: everywhere)
  secrets: ["VAULT_TOKEN"]                   # gRPC: environment variables it may see
limits:
  memory: 64MiB          # WASM memory (default 64MiB)
  fuel: 2000000000       # WASM instructions per call (default 2e9)
  timeout: 5s            # per call (default 5s)
  max_body: 32MiB        # transform: largest object read (default 32MiB)
```

A plugin that fails to load is listed with its error; the other plugins and the server keep running.

## WASM plugins

The module must:

- export its memory and `pinion_alloc(size: i32) -> i32`, which returns a buffer of `size` bytes in linear memory;
- export one function per extension point it implements, `(ptr: i32, len: i32) -> i64`. Pinion writes the protobuf request into the buffer from `pinion_alloc` and calls the function; the result packs the protobuf response as `ptr << 32 | len`. The response must stay valid until the next call.

Reactor modules (with `_initialize`, such as Go's `-buildmode=c-shared`) are initialized once per instance. Instances are reused between calls and thrown away after a trap, so a plugin may keep caches in memory but must not rely on them.

Host functions (import module `pinion`):

| Function | Signature | Meaning |
|---|---|---|
| `log` | `(level: i32, ptr: i32, len: i32)` | Writes to the server log (0 debug, 1 info, 2 warn, 3 error) |

WASI preview 1 is available in part: arguments, environment (`PINION_PLUGIN=<name>`), clocks, random numbers, stdout and stderr (into the server log) and sleeping. There is no file system and no network; other WASI calls return `ENOSYS`.

The interpreter supports WebAssembly 2.0 (MVP, sign extension, non-trapping float-to-int, bulk memory, multi-value, reference types) and passes the official core test suite. SIMD and threads are not supported.

Building:

```sh
GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -o guard.wasm .   # Go 1.24+, //go:wasmexport
cargo build --release --target wasm32-wasip1                           # Rust (crate-type cdylib)
```

## gRPC plugins

Pinion starts `entry` with the environment variables `PINION_PLUGIN_TOKEN`, `PINION_PLUGIN_PROTOCOL=1` and `PINION_PLUGIN_NAME` (plus only `PATH`, `HOME`, temporary directories and the names listed in `permissions.secrets`, never the server's own credentials). The plugin:

1. listens on a loopback TCP port,
2. prints the handshake line `pinion-plugin|1|tcp|127.0.0.1:PORT` as the first line on stdout (later lines go to the server log),
3. serves `pinion.plugin.v1.Plugin` over HTTP/2 without TLS (h2c) and rejects calls whose `authorization` header is not `Bearer <PINION_PLUGIN_TOKEN>`.

A plugin should exit when the server that started it is gone. Pinion ends its plugins when it stops; when it is killed or crashes, Windows and Linux end them too (a job object, a parent-death signal), but other systems leave them running. The Go SDK's `plugin.Main` watches the parent process and exits when it changes (an orphan is handed to another process); a plugin written otherwise can do the same with `getppid`.

Methods a plugin does not implement answer `UNIMPLEMENTED`. `grpc.health.v1.Health/Check` is called every 15 seconds; a plugin that exits or stays unhealthy is restarted (backoff 1–30 s). After 5 failed calls in a row, Pinion stops calling the plugin for 30 seconds (circuit breaker); writes are then denied (`fail-closed`) or allowed (`fail-open`).

## search/v1

A text search plugin keeps an index of the buckets where text search is enabled (`pinion search-text enable ALIAS/BUCKET`, or `PUT /pinion/admin/v1/text-index/BUCKET`). It never reads objects and receives no credentials: Pinion reads the objects and sends their contents.

- `IndexObjects` carries objects (key, version, ETag, content type, size, time and the whole body), removals (`removed`) and objects whose body is not sent (`skipped`: `too-large` above 50 MiB, `encrypted`). A later item for the same key wins. Pinion sends every change of an enabled bucket through its event queue (so changes made while the plugin is down are sent later), and the objects that existed before with a *backfill*: listing pages with `backfill_bucket`, `backfill_after` (the last key) and `backfill_done`. The plugin stores the cursor with the items; when `IndexStatus` reports an unfinished backfill (a lost or rebuilt index), Pinion continues it, so an index can always be rebuilt from the objects.
- `SearchText` gets one `text:` term as typed (the plugin normalizes it) and returns candidates in key order after `after` (or among `keys`); with `sort: "relevance"`, in the plugin's order of relevance (`rank` of the field, `boundary`, newer first) and paged by `offset`. In relevance order the response may carry a `cursor` (field 5) naming the ranking; Pinion sends it back in the request (`cursor`, field 15) with the next `offset`, so that the plugin goes on with that ranking instead of ranking again. A plugin that does not know a cursor answers from `offset` as without one; a plugin need not return one. With `verify` the plugin drops candidates whose stored text does not hold the term; with `snippets` it returns the text around it (pieces, the term marked). Pinion combines the terms with the other conditions, drops candidates whose ETag is not the current one, merges the rankings of several buckets, and returns only objects the caller may read (`s3:GetObject`). Snippets are object contents: neither side logs them.
- A term the plugin cannot search is answered with `error` and `hint` (shown to the caller); `error` must not repeat the term. **A plugin must never log search terms.**
- *Encrypted indexes*: for a bucket whose objects are encrypted by default with the built-in KMS, Pinion sends a 32-byte key for the bucket's index with every call about it (`index_key` of `SearchText`, `Count` and `ListSkipped`; `index_keys`, by bucket, of `IndexObjects` and `IndexStatus`), and decrypts the objects it sends. The plugin must encrypt everything it writes about the bucket with it, keep it in memory only, and not use an index made with another key or plain (pinion-search-text rebuilds it): the key changes when the bucket's default encryption does. `IndexStatus` may leave out the key of a bucket whose key Pinion cannot make; the plugin then reports what it can without opening that index, and must not rebuild it.
- `DropIndex` discards a bucket's index (text search disabled, or rebuilt: `POST /pinion/admin/v1/text-index/BUCKET/reindex`).
- *Bundles* are objects holding many documents: JSON Lines, a document a line (pages a crawler collected, say). pinion-search-text also reads them compressed with gzip; Pinion sends a bundle's contents whatever its type. Their rules are the bucket's settings, sent as JSON in `settings` with every `IndexObjects` (`{"bundles": [{"match": "crawl/*.jsonl", "key": "url", "group": "site", "time": "at", "fields": {"title": "title", "heading": ["h1", "ld.name"], "body": "text"}, "attrs": ["lang"]}]}`; a field names one member or several, whose texts follow each other); new rules rebuild the index (`DropIndex`, then the backfill). Each line is searched on its own: a candidate that is a bundle carries its matching `documents` (key, group, time, line, rank, fields, `attrs` as a JSON object, snippets), best first, at most `per_object` (default 10), and `documents_matched`; the candidate is ranked by its best document. `dedupe` keeps only the newest document of each document key (`time`, then the later object or line); `per_group` keeps at most that many documents of a group, best first. Permissions and metadata conditions still apply to the object.
- `Count` (optional; a plugin without it answers `UNIMPLEMENTED`) counts documents, the lines of bundles and one per other object, optionally only those holding `term` (`verify` checks each against its text), within `from`/`to` (Unix nanoseconds, of the document's time or the object's modification time), split `by` `day` (in the IANA zone `tz`) and/or `group`, the largest counts first, at most `limit` rows (`truncated` says more exist); with `dedupe` (field 9) a document key counts once in each row. A check against the text that cannot end within the call timeout should answer with `error` and `hint` (pinion-search-text stops after 45 s) rather than time out: a timeout counts as a failure of the plugin. Pinion offers it as `POST /pinion/admin/v1/search/count` to callers whose IAM policies allow `s3:ListBucket` on the bucket and `s3:GetObject` on every object of it, with no Deny or condition that may reach a part of it.
- `ListSkipped` lists the objects not indexed and why (`too-large`, `unsupported-format`, ...). `IndexStatus` reports `retry`: objects skipped by an older version of the plugin's extractors that the current version may read (`extractor_version`); Pinion lists them with `retry_only` and sends them again, so a plugin that learns a format (PDF, Office) indexes the old objects without a rebuild.

Pinion gives every gRPC plugin a data directory, `PINION_PLUGIN_DATA_DIR` (`<drive>/.pinion.sys/plugin-data/<name>`). Plugins shipped with Pinion are loaded from `plugins/` next to the `pinion` executable (`PINION_BUNDLED_PLUGINS_DIR`; `PINION_BUNDLED_PLUGINS=off` loads none; a plugin of the same name in `PINION_PLUGINS_DIR` replaces the bundled one); their executables may sit next to `pinion`. When a `search/v1` plugin is reloaded (`pinion plugin reload NAME`), the old process is stopped before the new one starts, so two processes never use its data directory at once; calls fail in between (searches with `SearchUnavailable`), events are retried from the queue and backfills resume. In a cluster only the plugin of the metadata (Raft) leader is called: the other nodes pass their calls to it over the cluster's internal RPC, so a plugin keeps one index however many nodes there are. When another node becomes the leader, its plugin is asked to drop what it holds (`DropIndex`) and gets the enabled buckets again by a backfill; the former leader's plugin is asked to drop its indexes too.

## Behaviour on errors

| Extension point | The plugin fails or times out |
|---|---|
| `hook/v1` | `fail-closed`: the write is denied with `AccessDenied` and the plugin's name; `fail-open`: allowed |
| `transform/v1` | The GET fails with `TransformFailed` |
| `event-target/v1` | The delivery is retried, then moved to the dead-letter queue (`pinion events retry`) |
| `kms/v1` | Writes and reads of objects encrypted by the plugin fail |
| `search/v1` | Searches with `text:` fail with `SearchUnavailable` (other searches are not affected); changes stay queued (target `pinion.text-index`) and are sent when the plugin is back; they never go to the dead-letter queue. An object Pinion cannot read is sent as skipped (`read-failed`) after 8 attempts, so it does not hold up the others |
