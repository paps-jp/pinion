# Changelog

## Unreleased

- Faster small writes on a single drive (Linux, with fsync). A write used to fsync twice: the key index's WAL (shared by concurrent writers) and its own `meta.json`. The WAL record now carries the new `meta.json` (small objects are inside it), so the shared fsync alone makes the write durable, and `meta.json` is synced later with the file system (`syncfs`) by a checkpoint every 30 seconds. On a btrfs SSD with live load, 64 concurrent 4 KiB PUTs went from 417 to 680 per second over 40 seconds that include a checkpoint (2 to 3 times in shorter runs; 1 writer: 21–31 → 57–61 per second). A start after a crash replays the log before anything reads the metadata. While a server uses the log, the drive's `format.json` says version 4 and older builds refuse it; a clean stop goes back to version 3. `PINION_META_LOG=off` turns it off.
- MinIO takeover: converting a key stores its small single-part versions inside `meta.json`, as a PUT does, instead of in a data file each, so a converted small object costs one file instead of two. Large and multipart versions still go to data files, and a key keeps at most 1 MiB of inline data.
- The server now closes its storage when it stops: indexes finish their background work (and checkpoint the meta log), so the next start has nothing to recover.
- An uploaded part and a deleted bucket are durable once acknowledged: their directory is synced after the rename (single drive, with fsync).
- Erasure sets hash every shard block with CRC-32C instead of SHA-256 (4 bytes instead of 32 per block). A single large GET verifies its blocks about ten times faster: on 4 drives, one 16 MiB GET at a time went from about 2.4 to 4.5 GB/s and 1 MiB from 1.4 to 1.7 GB/s; PUT (bound by the ETag's MD5) and parallel GETs do not change. Existing objects keep SHA-256 when they are read, healed or retagged, and moving an object to another pool rewrites it with CRC-32C. The metadata of a CRC-32C object is `meta.json` v4, which older builds refuse; `PINION_BITROT_HASH=sha256` keeps writing SHA-256 (and v2 metadata) for drives older builds may still read.
- HEAD, GET and version listings on an erasure set no longer wait for the slowest drive. They still read `meta.json` from every drive, but answer once enough drives agree that the others cannot change the outcome (the same answer as before); the late copies are compared in the background and a stale one is queued for healing. With one drive answering 1 ms late, a HEAD on 4 drives went from about 1.57 ms to 0.37 ms.

- A server that may not open its own files now stops at startup with the cause and the fix. Data written by a server that ran as root, served by the official image (which runs as UID 65532), made the single-drive backend take the unreadable key index for a damaged one and rescan every key of the bucket to rebuild it, hours for hundreds of millions of keys, before failing the same way. A permission error on the index is now reported at once, and the message names the file, its owner and the server's user, and suggests `docker run --user 0:0` or `chown -R 65532:65532` on the data directory.
- `GET /pools` of the admin API (`pinion pool status`) no longer reads the progress of a running decommission while the decommission updates it (a data race that could report torn values).

## v1.0.0-rc.12

- Small objects are stored inside their metadata (`meta.json`) instead of in a data file: up to 32 KiB on a single drive and on sets of up to 4 drives, 128 KiB ÷ the drives of a set on wider sets (at least 4 KiB). A write then creates one file per drive instead of two and fsyncs half as often, and a read opens no data file. On an erasure set every drive keeps a full copy inside `meta.json`, so healing and the comparison of the copies cover the data as they already covered the metadata; a CRC-32C detects damage on a single drive. A key keeps at most 1 MiB of inline data over all its versions; further versions go to data files. `PINION_INLINE_MAX` sets the limit (`16KiB`, up to `1MiB`), and `0` turns it off. Metadata with inline data is `meta.json` v3, which older builds refuse to read; metadata without it stays v2. In a distributed deployment, set `PINION_INLINE_MAX=0` until every node runs this version.
- Replication: a version that fails no longer holds back its whole queue. The sender sets it aside, goes on with the versions of other keys and retries it with the same delay as before (1 second, doubling up to 5 minutes); later versions of the same key wait behind it, so the versions of a key still arrive in order. One object the destination refuses used to stop every key that shared its queue (1 in 4 of the keys, 1 in 16 with the 16 senders described below) for as long as it kept failing. When 5 new versions in a row fail, a sender takes the destination for unreachable: it tries one version at a time until one succeeds, and the rest of its queue stays `PENDING` instead of being tried and marked `FAILED`. A sender sets aside at most 1,000 versions. `pinion replicate status`, the admin API (`retrying`) and the metric `pinion_replication_retrying` show how many are set aside.
- `pinion replicate resync` runs in the background and can be limited. Options: `--status pending,failed` (also `none` and `completed`), `--prefix P`, `--since TIME` (an RFC 3339 time, a date, or how long ago such as `72h`) and `--stop`; the admin API takes `status`, `prefix`, `since` and `wait` on `POST /replication/resync` and stops a resync with `DELETE`. A resync used to run inside the request, list the whole bucket and queue everything at once, so on a large bucket the request timed out and the queue grew without bound. Now a bucket has one resync at a time; the command waits a few seconds and answers with the result of a short resync as before (`queued`), or says that a long one is running (`state`), and `pinion replicate status` shows its progress. It remembers the last key it finished, so a restarted server continues there. It keeps the queue below 50,000 versions (or half of `PINION_REPLICATION_QUEUE_LIMIT`), so versions written meanwhile are still queued. It no longer rewrites the status of a version that is `PENDING` already, and a version queued twice is sent once. A resync of a bucket without a registered target is refused instead of queueing tasks that are dropped.
- On a server started with `--minio-takeover`, `pinion replicate resync` looks only at the objects Pinion holds (written or changed since the takeover, or converted). It used to list every MinIO key and, by marking it `PENDING`, copy each one into the Pinion data directory. The objects still served from the MinIO drives are not sent by a resync.
- Documentation: the replication guide said that a destination has four queues; it has 16 senders (see below).
- Replication sends faster and no longer slows down as its queue grows. On one deployment a source that took about 50 new versions a second sent 4 to 6 of them a second, so the queue only grew. Three things changed. (1) A target has 16 senders instead of 4 (`PINION_REPLICATION_WORKERS`, 1 to 256); the versions of a key still use one sender, so they arrive in order, and a queue written with another number of senders is moved to the new layout at start. (2) Each target keeps one S3 client: every version used to open a new connection to the destination. (3) A sender reads its queue directory once and works through it, instead of reading and sorting the whole directory again for every version, which made a long queue slower the longer it got. Draining a backlog to a destination on the same SSD (`BenchmarkReplicationDrain`, 4 senders): 4,000 versions 206–237 → 356–371 versions/s, 16,000 versions 51–69 → 375–385 versions/s. On that one disk 16 senders were no faster than 4 (314–407 versions/s): the commits of the two servers shared it. `pinion replicate status` and the admin API now show where the time goes per version (`avgOpenMs`, `avgSendMs`, `avgMarkMs`) and the number of senders (`workers`).
- Replication queue limit: a target keeps at most 1,000,000 versions queued (`PINION_REPLICATION_QUEUE_LIMIT`). Beyond it new versions are not queued; they stay `PENDING`, are counted as `deferred` in `pinion replicate status`, and `pinion replicate resync` replicates them. A destination that is down or slow for a long time can no longer fill the source's system directory with queue files.
- A replication rule whose target is not registered on this server (a rule kept from MinIO after a takeover, or a removed target) no longer writes and deletes a queue file for every new version. The versions are `PENDING` as before.
- CompleteMultipartUpload: an `x-amz-checksum-*` header is the checksum of the whole object, as in Amazon S3, and no longer taken for a checksum of the XML request body. Clients that send it (minio-go with trailing headers, so `mc pipe` and other `mc` uploads of a stream in several parts) got `BadDigest` ("The x-amz-checksum-crc32c you specified did not match the calculated checksum.") at the very end of every such upload, after all parts had been stored. The declared checksum is now compared with the one computed from the stored parts, with or without the `-N` suffix of a composite checksum, before anything is committed: a wrong checksum or a wrong `x-amz-checksum-type` is refused with `BadDigest`, another algorithm than the upload's with `InvalidRequest`, and the upload stays so it can be completed again. An upload created without a checksum algorithm has no object checksum to compare with; the header is then ignored.
- Signed trailers (`STREAMING-AWS4-HMAC-SHA256-PAYLOAD-TRAILER`) in the form minio-go sends them are accepted: the trailing header ends with `\n\r\n`, which was read as the end of the trailers before the `x-amz-trailer-signature` line, so the request was refused with `SignatureDoesNotMatch` ("The trailer signature does not match the calculated signature."). That stopped multipart uploads of files of known size from minio-go with trailing headers over plain HTTP. The signature is verified as before; a signed stream without a signature line is refused.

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
