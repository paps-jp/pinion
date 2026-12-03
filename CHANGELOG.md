# Changelog

## Unreleased

- Text search of object contents (stage 1): `pinion search ALIAS/BUCKET 'text:請求書 AND modified<30d'` finds objects whose contents hold the words, combined freely with the metadata conditions (AND, OR, NOT). Text search is enabled per bucket by an administrator, `pinion search-text enable ALIAS/BUCKET` (an estimate of the objects, index size and time first; `status` and `disable` too; admin API `/pinion/admin/v1/text-index/BUCKET`, permission `admin:TextIndex`); nothing is indexed before. The work is done by `pinion-search-text`, a plugin shipped with Pinion in the release archives and the image (`plugins/search-text/`, its own module, standard library only): it indexes plain text, Markdown, HTML and JSON with N-grams (2- and 3-character windows for CJK and other scripts written without spaces, words and word pairs otherwise), without a dictionary, and searches with only the N-grams a term needs. It runs as a supervised child process, so its failures never take Pinion down: searches with `text:` then fail with `SearchUnavailable` and the others are not affected. Pinion reads the objects and sends their contents through its event queue (the plugin holds no credentials); objects written before enabling are sent by a backfill, and a lost or damaged index is rebuilt from the objects. Results include only objects the caller may read (`s3:GetObject`, besides `s3:ListBucket`), and where the words appear (`textFields`: title, heading, description, alt, body). Search words stay out of URLs and logs: `text:` queries go in the body of the new `POST /pinion/admin/v1/search` (the CLI and MCP `search_objects` use it), `GET /search` refuses them (`TextSearchNeedsPost`), and the request log redacts the query of the search endpoint. Single node only for now; buckets with default encryption are refused (`BucketEncrypted`) until the index can be encrypted.
- Text search, stage 2: matches are checked against the text (the index keeps the extracted text, up to 1 MiB per object; N-grams scattered over a long text no longer match), results come in order of relevance (title before body, whole words, newer first; `sort=key` keeps the key order) with snippets of the contents, the term marked. PDF (text layer: ToUnicode maps, Adobe-Japan1/GB1/CNS1/Korea1 CID tables for fonts without one, UTF-16 and simple encodings; damaged cross-reference tables tolerated) and Office documents (docx, xlsx, pptx) are read, in a worker process with time and memory limits, so a file that crashes or hangs a reader is skipped (`extract-failed`) and nothing else is affected. Objects skipped before a format was supported are sent again by themselves. `pinion search-text skipped|reindex` and the admin API (`/text-index/BUCKET/skipped`, `/text-index/BUCKET/reindex`) list what is not indexed and rebuild; `status` shows the progress. The segments of a month are merged once it is over, when the disk has room. Console: "Search contents too" on the search pages, snippets, a Text search section on the bucket page (enable with the estimate, progress, objects not indexed, rebuild, disable), the plugins on the About page; text searches never go in the address. The CID tables are made from Adobe's CMap resources (BSD-3-Clause; the notice ships in `plugins/search-text/`).
- Text search, stage 3a: *bundles*, objects holding many documents (JSON Lines, a document a line, such as the pages a crawler collected), are searched document by document. A bucket's bundle rules (`pinion search-text enable ALIAS/BUCKET --bundles FILE`, or a body `{"bundles": [...]}` on `PUT /text-index/BUCKET`) name the key pattern and the JSON members holding a document's key, group (a site, say), time, fields (title, heading, description, alt, body; a field may take several members, `"heading": ["h1", "ld.name"]`) and attributes returned with it; new rules rebuild the index. Search results list the matching documents under their object (`documents`, best first, `perObject` of them, 10 by default; `documentsMatched`), keep only the newest document of a key (`dedupe`, on by default), and can keep at most `perGroup` documents of a group. `POST /pinion/admin/v1/search/count` (and `pinion search-text count`, MCP `count_documents`) counts documents, optionally holding a `text:` term, within a time range, by day in a time zone and by group; it needs `s3:ListBucket` and `s3:GetObject` on the whole bucket, and is refused (`AccessDenied`) when an IAM policy denies reading a part of it or allows or denies it only under a condition (counts tell about every object; searching still shows each user the objects they may read). `pinion search` takes `--per-object`, `--per-group` and `--all-documents`; the Console shows the documents under their objects. The index format is `.ngp` v3 (v1 and v2 are still read). N-gram windows now cross white space, line ends and `・ - _ . / |` next to CJK characters, and so does the check against the text, so `text:山田花子` finds "山田 花子"; other punctuation (`、。「」#` ...) keeps them apart in both. Counts take `dedupe` (a document key once in each row; `--dedupe`), everything after `text:` in a count is the term (`text:new york`), and a date for `pinion search-text count --to` includes that day. Checks against the text look only at the candidates within the time range, let indexing go on meanwhile (they no longer hold the index's lock throughout, which paused indexing behind a long count), run two at a time, and stop after 45 s with an error rather than time out. Normalization drops the long vowel mark ー (`text:ラメン` finds "ラーメン" and the other way round); the index records the version of its tokens and is rebuilt once when it changes.
- Plugins: the new extension point `search/v1` (gRPC; `IndexObjects`, `SearchText`, `IndexStatus`, `DropIndex`, `ListSkipped` and the optional `Count`, in `proto/pinion/plugin/v1/plugin.proto` and the Go SDK). gRPC plugins get a data directory of their own (`PINION_PLUGIN_DATA_DIR`). Plugins shipped with Pinion load from `plugins/` next to the executable (`PINION_BUNDLED_PLUGINS_DIR`; `PINION_BUNDLED_PLUGINS=off` loads none; a plugin of the same name in `PINION_PLUGINS_DIR` wins), and `pinion NAME` also finds `pinion-NAME` next to the `pinion` executable. Reloading a `search/v1` plugin stops the old process before starting the new one, so two never write one index.

- `pinion search`: a query is read as UTF-8, so non-ASCII words and values are no longer cut where a byte of a character happens to be a Latin-1 space (0x85 or 0xA0: `key^報告/` was read as part of 報 and failed); Unicode spaces such as U+3000 separate terms.

## v1.0.0-rc.11

- Pools: a deployment grows by adding drives as a new pool (`pinion server /data{1...4} /data{5...8}`; the drives of the existing pools are recognized from their formats). Every key lives in one pool with all its versions; new keys go to a pool picked by free space. `pinion admin pool decommission ALIAS N` drains a pool in the background, moving every key with its versions unchanged (IDs, dates, ETags, metadata, tags, Object Lock, encryption) to the other pools while S3 traffic continues; it resumes after a restart, and once the pool is `decommissioned` its drives can be removed from the command line. `pinion admin pool ls|cancel` and the admin API (`/pinion/admin/v1/pools`) report and control it. Adding a pool writes `.pinion.sys/pools.json` and raises the on-disk format to v4 (older builds refuse such drives). Single server with local drives only for now; no rebalancing.
- Event notifications to Elasticsearch and OpenSearch, Redis, PostgreSQL, MQTT and AMQP (RabbitMQ), configured with MinIO's variables (`MINIO_NOTIFY_ELASTICSEARCH_*`, `MINIO_NOTIFY_REDIS_*`, `MINIO_NOTIFY_POSTGRES_*`, `MINIO_NOTIFY_MQTT_*`, `MINIO_NOTIFY_AMQP_*`, or `PINION_NOTIFY_*`) and ARNs (`arn:minio:sqs::ID:elasticsearch` and so on). Elasticsearch, Redis and PostgreSQL keep one entry per object (`FORMAT=namespace`: upserted on creation, deleted on removal) or every event (`FORMAT=access`); PostgreSQL creates the table when missing. The clients are built in (standard library only): Redis RESP with ACL users, PostgreSQL with SCRAM-SHA-256, MD5 and TLS, MQTT 3.1.1 with QoS 0 and 1, AMQP 0-9-1 with exchange declaration and publisher confirms. Events go through the same disk queue, retries, DLQ and replay as the other targets.
- Bucket quotas: `pinion quota set ALIAS/BUCKET --size 500GiB` sets a hard upper limit on the size of a bucket (the latest versions of its objects); a write that would take the bucket above it is refused with `BucketQuotaExceeded` (HTTP 400). PutObject, POST uploads and CopyObject check the new object, UploadPart and UploadPartCopy each part, and CompleteMultipartUpload the whole object. `pinion quota info|clear`, the bucket page of the Console, `quota:` in pinion.yaml and the admin API (`/pinion/admin/v1/buckets/BUCKET/quota`, permissions `admin:GetBucketQuota` and `admin:SetBucketQuota`) read and change it. Quotas set on MinIO are not carried over yet.

## v1.0.0-rc.10

- Documentation site: English is now at the root (https://paps-jp.github.io/pinion/) and Japanese under `/ja/`. The old English URLs under `/en/` redirect to the new ones. The README and the documents in `docs/` are now in English.
- Release: the image is also pushed to Docker Hub as `papsjp/pinion`. The repository variable `DOCKERHUB_IMAGE` names it and the secrets `DOCKERHUB_USERNAME` and `DOCKERHUB_TOKEN` hold the credentials; without them only ghcr.io is used.
- Console: the object list is shown in pages with First, Previous and Next instead of Show more appending to one long list, and Per page picks 50, 100, 200, 500 or 1,000 entries (100 by default, remembered by the browser). Only the page shown is listed, so a folder with millions of entries, slow below a MinIO takeover, opens quickly. The console API takes `limit=` on `/buckets/NAME/objects` and reports `truncated` from the server instead of guessing it from a full page.
- MinIO takeover: directories that hold no object (MinIO leaves the directories of deleted objects behind) are walked once and then skipped. A folder view whose entries are on the Pinion side walked every such directory again for each entry: 52 s for the first 100 entries of a folder with 3,700 of them, now well under a second. Directories from 1,024 entries up keep their sorted listing.
- MinIO takeover: walking a MinIO directory with millions of entries no longer reads and sorts the whole directory again for every listing page and every conversion batch. The walk sorts the names once (about 6 times faster: 20 s to 3 s for 2.4 million entries) and, below a takeover, keeps the sorted listings of large directories (up to 8 million names), so later walks through them take milliseconds. Console and `ls` folder views of such a bucket stayed loading, and the conversion crawled at a fraction of its rate while the server used every core.
- MinIO takeover imports the MinIO service accounts at start too, with the same access key, secret key, parent (root or an imported user), name, embedded policy, expiry and status, so backups and applications that use them keep working. The embedded policy is read from the account's session token, which MinIO updates when the policy is edited (the separate `claims` copy can be stale). An account whose policy or parent cannot be determined is skipped and logged instead of being given broader rights; accounts that already exist on Pinion are left alone. Format notes: `docs/minio-format.md`.

## v1.0.0-rc.9

- Listings with a delimiter (folder views: the Console, `pinion ls`, `aws s3 ls`) fetch about one key per common prefix instead of a batch of 1000 that a seek then skipped. Below a MinIO takeover every fetched key costs a read of its xl.meta, so listing the top of a bucket with large folders read every key under them and never finished; it now takes one read per folder. The MinIO walk also skips a whole folder when the listing seeks past it.
- Console: images, video, audio, PDF and text files open in a preview (the name or Preview; the arrow keys move to the previous and next file). Previews are served with a type chosen from the extension, never the stored one, and sandboxed, so HTML and SVG cannot run scripts; text shows the first 256 KiB. The object list loads 1,000 entries at a time with Show more, instead of stopping at 5,000.
- DeleteObjects (used by `pinion rm` and `aws s3 rm --recursive`) emits `s3:ObjectRemoved:DeleteMarkerCreated` when it creates a delete marker, as DeleteObject does, instead of `s3:ObjectRemoved:Delete`. Notifications carry the right event name, and replication with `--delete-markers` now sends these delete markers.
- Root password change: starting with `PINION_ROOT_PASSWORD_OLD` re-encrypts the credentials of replication targets and the approval requests of AI agents too, not only the IAM data. Before, the targets became unreadable and replication stopped.
- IAM policies: `${aws:username}` and `${aws:userid}` are substituted in the values of string conditions (`StringEquals`, `StringLike`, ...) as in AWS, not only in `Resource` and `NotResource`, so `"s3:prefix": ["${aws:username}/*"]` matches.
- `pinion status`: the note "(keeps deleted/overwritten data recoverable)" is shown on the `pinion trash enable` suggestion (and in its `--output json` text) instead of on every bucket suggestion, including the Object Lock one.
- Plugins: an `event-target/v1` plugin becomes a notification target when it is loaded, including by `pinion plugin reload` and `pinion plugin dev`, without a restart. Before, only the plugins loaded at the start were targets, and the ARN suggested by `pinion plugin dev` did not exist.
- `docs/schema/pinion.schema.json`: buckets accept `notifications`, which `pinion apply` reads but the schema rejected, and the `lock` pattern no longer uses `(?i)`, which is not valid in JSON Schema (ECMA-262) regular expressions. A test keeps the schema in step with the fields `pinion apply` reads.
- README: the `pinion cluster init` join token is not one-time; it can be used for any number of joins until `pinion cluster token` replaces it (as the documentation site says). Run `pinion cluster token` once every node has joined.
- `pinion alias set --region REGION` sets the region requests are signed for (before, only by editing `config.json`); `pinion alias ls` shows it.
- Documentation site in Japanese and English (https://paps-jp.github.io/pinion/), built from `site/` by `scripts/sitegen` (standard library only) and published by the `pages` workflow; the README links to it and to the released binaries and image.
- MinIO takeover conversion: the parts of converted multipart objects now record their MD5 (part ETag). A deep `pinion verify` checks the parts converted by earlier versions against the multipart ETag instead of reporting them as bitrot.
- MinIO takeover conversion: pausing or restarting while a bucket's last keys waited for their delayed removal no longer ends the bucket with MinIO files left behind; an interrupted pass is always followed by a full pass (`recheck` in `convert.json`).
- Console: the setup wizard's "Backups" card mentions the Object Lock it enables. Docker image: `EXPOSE 9000 9001`. CLI reference: the usage of `encrypt`, `lock`, `retention`, `legalhold` and `dev` (it showed constant names).
- Benchmarks: Go benchmarks for the erasure codec and shard streams, SigV4 verification, both storage backends (one shared suite in `internal/storage/storagebench`: PUT, GET, degraded GET, HEAD, LIST by object size, with and without fsync) and whole S3 requests; `scripts/bench.sh` runs warp load tests against Pinion (or any S3 server) in Docker. Baseline numbers and how to compare runs: `docs/performance.md`. CI runs every benchmark once.
- Erasure sets: writes hash and write every shard in parallel (one goroutine per drive) while the next block is read, hashed and encoded; reads fetch and verify the shards of a block in parallel and decode the next block in the background; block buffers are reused. Single-stream encoding is 2.6–3.3 times as fast and decoding 4–6 times, with 89–99.9% fewer allocations; a 4-drive set serves 1 MiB and 16 MiB GETs about 1.8 times as fast under warp, and a 1 MiB S3 PUT takes a third of the time. The Reed–Solomon codec processes shards in cache-sized chunks and splits large shards across up to 8 goroutines. The on-disk format is unchanged. Numbers: `docs/performance.md`.
- SigV4: the signing key is cached per secret key, date, region and service, which cuts the cost of verifying a header-signed request by about 37%.

## v1.0.0-rc.8

- Single-drive sets: the key index WAL no longer holds its lock during the fsync of every record; concurrent writers of a bucket share one fsync (group commit). Writes and the MinIO takeover conversion no longer queue behind one fsync at a time (about 2.4 times the logging throughput with 8 writers on an SSD).

## v1.0.0-rc.7

- MinIO takeover conversion: the saved progress (`.pinion.sys/convert.json`) now records the current rate instead of always 0, and the rate drops to 0 when no key finished in the last 10 seconds (paused or waiting).

## v1.0.0-rc.6

- Console: a new layout with an app bar (logo, global object search with Ctrl+K or /, user menu with the language and sign out) and a sidebar with icons and a count of pending approvals; a search page across every bucket, an About page (version, uptime, deployment), empty states, dark mode and a drawer on narrow screens.
- MinIO takeover conversion: `pinion admin convert start|pause|status ALIAS [--rate N] [--workers N]` (admin API `/convert`) copies the MinIO keys into the Pinion set one by one (all versions unchanged), deletes their MinIO files 30 seconds later, saves its progress (`.pinion.sys/convert.json`) and resumes after a restart, pauses below 5% free disk space, and ends a bucket when a full pass finds nothing left. It refuses read-only MinIO data. Usage reports subtract the converted keys from MinIO's counts.

## v1.0.0-rc.5

- Single-drive servers keep the key index of every bucket on disk (format v3, `internal/storage/kindex`, `docs/disk-format.md`): sorted run files with block indexes and bloom filters, a write-ahead log of changed keys, background merges of runs of a similar size. Startup no longer reads every meta.json, and memory does not grow with the number of keys. A v2 drive is indexed once and upgraded; older builds refuse v3 drives. A damaged index is rebuilt from meta.json.
- MinIO takeover: the lifecycle scan covers only the keys Pinion holds (MinIO's objects are expired when they are converted), so the hourly scan no longer walks the whole deployment.
- The server closes its storage on shutdown.

## v1.0.0-rc.4

- MinIO takeover imports the MinIO IAM users at start (same access key, secret key, status and attached policies; users that already exist on Pinion are left alone), so applications keep their credentials.
- `migrate plan` sends its first progress report at once.

## v1.0.0-rc.3

- MinIO takeover: `pinion server DIR --minio-takeover MINIO_DRIVES` serves a stopped MinIO deployment in place (`internal/storage/overlay`). Its objects are read where they are, in MinIO's format, and every change goes to the Pinion data directory. Before a MinIO key is first changed, its versions are copied unchanged (IDs, dates, ETags, metadata, Object Lock); unversioned overwrites and deletes of plain objects only record a whiteout. Listings merge both sides in key order. Buckets are imported with their settings on the first start. The MinIO files are never written, so MinIO can be started again on them.
- `pinion minio check DRIVE...` reads a sample (or all) of a MinIO deployment and reports the formats, encrypted or compressed objects, keys below another key, ETag mismatches and the IAM entries to recreate. Read-only; MinIO may keep running.
- meta.json may carry `lowerHidden` (a key that replaces or hides a MinIO key); the index keeps whiteouts, which are never listed.

## v1.0.0-rc.2

- `pinion migrate import DRIVE... TARGET` imports a stopped MinIO deployment straight from its drives (formats `xl-single` and `xl`, xl.meta 1.3), without the MinIO process: read-only, missing drives rebuilt from parity, every object checked against its ETag. `--plan` gives the migration plan. The format was derived from black-box observation of the files a released MinIO writes (`scripts/minio-observe.sh`, `docs/minio-format.md`; `internal/minioformat`).
- `migrate run`, `sync` and `import` now copy bucket policies, bucket tags, lifecycle and CORS rules, the default encryption, the Object Lock configuration and the versioning status (after the objects; settings the target already has are kept), create Object Lock buckets with Object Lock, and carry over unexpired object retention and legal holds. New `config` events and the `configs` and `configErrors` summary fields report them.
- `migrate run --versions all` no longer turns versioning on for target buckets whose source is unversioned.
- `migrate plan` notes are up to date with what Pinion supports.
- Large migrations (hundreds of millions of objects): `migrate run`, `sync` and `import` compare the source and target listings as sorted streams in constant memory (no index of the target); `--parallel N` splits buckets by top-level prefix; progress is saved per prefix (`--state`, default under the config directory; `--no-state`, `--fresh`) and the same command resumes an interrupted run; `--versions all` resumes a key whose history was partly copied; `migrate plan --max-objects N` stops counting early. `--workers` goes up to 256. Interrupted copies are no longer counted as failures.
- `migrate run`, `sync` and `import --retry-until-done` resume on their own after an error, from the saved state, with a growing pause (10s to 5 min); they give up after an hour without progress and at once on credential and permission errors.
- `pinion` servers keep the in-memory key index of a bucket in sorted blocks: inserting a key no longer moves every later key, so writes stay fast in buckets with millions of keys, and usage counters are kept up to date instead of being summed.
- The client keeps up to 512 idle connections per host (Go's default of 2 ran out of ports under many parallel requests).
- `migrate import` lists the MinIO drives in key order without collecting the keys (`minioformat.WalkKeys`), reads xl.meta only until a quorum agrees, and also imports keys that MinIO stores below another key but does not list.
- `migrate plan` (and `migrate import --plan`) report their progress on stderr every 5 seconds and when a bucket is done (JSON lines with `--output json`); `migrate.PlanOptions.Progress` gives it to Go callers.

## v1.0.0-rc.1 (P2)

The release candidate for Pinion 1.0: multiple drives and nodes, data protection up to level 4, and extensions. Everything in the server is written with Go's standard library.

### Storage and clusters

- Erasure coding over multiple drives (Reed–Solomon, format v3) with bitrot detection per block; the default parity depends on the number of drives (`PINION_STORAGE_CLASS_STANDARD=EC:N`).
- Background and on-demand heal, `pinion verify` (scrub), fault injection with `pinion chaos`.
- Distributed pools: internal gRPC-compatible RPC over HTTP/2 with mutual TLS, distributed locks, a Raft metadata log (`pinion cluster init/join/status/leave`), `pinion dev --nodes`.
- IAM changes in a cluster are replicated reliably; concurrent changes on two nodes are detected and re-run instead of overwriting each other.

### Data protection

- Object Lock (governance and compliance retention, legal hold, bucket defaults, `pinion mb --lock`).
- Server-side encryption: SSE-S3, SSE-KMS (built-in KMS, `PINION_KMS_SECRET_KEY`) and SSE-C; bucket default encryption; external key managers through `kms/v1` plugins.
- One-way replication to Pinion, MinIO, AWS S3 or R2 (`pinion replicate`), with resync and `pinion verify --replica`; protection levels 3 and 4.

### Identity

- OpenID Connect (`PINION_IDENTITY_OPENID_*`), STS `AssumeRole` and `AssumeRoleWithWebIdentity`, temporary credentials, console single sign-on.

### Integrations and AI agents

- Kafka and NATS notification targets, OpenTelemetry traces, metrics and audit logs (OTLP/HTTP).
- Metadata search (`pinion search`, console, admin API, MCP `search_objects`).
- MCP write tools that run only after a person approves them (`pinion mcp approve`, console, admin API); MCP over Streamable HTTP at `/pinion/mcp`.
- POST Object (HTML form uploads with Signature Version 4 or 2 policies).

### Plugins and SDKs

- WASM plugins in a built-in WebAssembly 2.0 interpreter (passes the official core test suite) and supervised gRPC plugins: write hooks, download transforms, event targets, external KMS.
- SDKs for Go, TypeScript (Node.js and AssemblyScript) and Rust; `pinion plugin new/dev/test`; nine samples checked in CI.

### Compatibility

- ceph/s3-tests results are tracked in docs/compat.md.
- Fixes found with it: version listings always carry a VersionId, user metadata headers are lowercase, repeated CompleteMultipartUpload calls succeed, requests to missing buckets answer NoSuchBucket, and several error codes match S3.

## v0.2.0-alpha (P1)

Single-node production use: versioning, IAM, bucket policies, lifecycle and trash, CORS, TLS, metrics, webhook notifications and hooks, the admin API, the web console, `pinion apply`, MCP (read-only) and the Testcontainers module.
