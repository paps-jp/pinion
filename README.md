# Pinion

**[Documentation](https://paps-jp.github.io/pinion/)** · [日本語ドキュメント](https://paps-jp.github.io/pinion/ja/) · [Releases](https://github.com/paps-jp/pinion/releases) · [Docker image](https://github.com/paps-jp/pinion/pkgs/container/pinion)

**Pinion** is object storage compatible with Amazon S3 and MinIO. It is designed to run on a single machine in a minute and to grow from there into a distributed setup. Pinion is developed by [PAPS](https://www.paps.jp), a Japanese non-profit organization.

- A single binary: the server (`pinion server`) and the client (`pinion mb/ls/cp/rm ...`) are one program. The core is written with only the Go standard library and has no external dependencies.
- MinIO's environment variables, startup command line and health check URLs work as they are.
- Features for CI are built in from the start (dev mode, creating buckets at startup, `pinion wait`, a GitHub Action, JSON output).
- The license is `MIT OR Apache-2.0`. Anyone may use it freely and fork it.

> Status: **v1.0.0-rc.15 (P2: a release candidate for 1.0, with multi-drive and distributed deployments, Object Lock, encryption, replication, OIDC/STS, plugins and SDKs)**. S3 compatibility details are in [docs/compat.md](docs/compat.md), and the design and future plans are in [docs/design-study.md](docs/design-study.md).

## Quickstart

Download the binary for your OS (linux, darwin, windows × amd64, arm64) from the [releases](https://github.com/paps-jp/pinion/releases), or build from source. Step-by-step instructions are in the [documentation](https://paps-jp.github.io/pinion/quickstart/).

```sh
go build -o pinion ./cmd/pinion     # build the binary (Windows / macOS / Linux)
./pinion server                     # stores data in ~/.pinion/data, generates credentials and registers the alias "local"
./pinion mb local/my-bucket
./pinion cp ./photo.jpg local/my-bucket/
./pinion ls local/my-bucket
```

Docker (the same command line as the MinIO image):

```sh
docker run -p 9000:9000 -p 9001:9001 -e MINIO_ROOT_USER=admin -e MINIO_ROOT_PASSWORD=change-me-please \
  -v pinion-data:/data ghcr.io/paps-jp/pinion:v1.0.0-rc.15 server /data
```

The same image is on Docker Hub as `papsjp/pinion` (`docker pull papsjp/pinion:v1.0.0-rc.15`).

## Web Console

`pinion server` opens the Web Console (English and Japanese) on `http://localhost:9001`. Sign in with the keys printed when the server started, or with the keys of an IAM user.

- Setup wizard: pick a use (CI artifacts, backups, static hosting, data lake) and get a bucket with recommended settings
- List, create and delete buckets; browse, upload (drag and drop), download and delete objects, and see version history
- Configure each bucket (versioning, the trash, Object Lock, lifecycle rules, replication, quota, bucket policy), and see the protection level (0–4) and what to do next
- Manage users, groups, policies and access keys (administrators; other users manage their own access keys)
- For administrators: replication destinations and the configuration backup, and a Cluster page with the nodes, drives, heal and verify, pools (decommission) and Add nodes

Every Console action is an S3 or admin API request signed with the signed-in user's own keys, so permissions, hooks, notifications and metrics apply just as they do for any other client. Change the port with `--console-address` (`PINION_CONSOLE_ADDRESS`), or disable the Console with `off`.

## Use in CI and pipelines

```sh
pinion server --dev --buckets artifacts,cache --seed ./fixtures &   # temporary data, deleted on exit
pinion wait http://127.0.0.1:9000                                   # wait until the server is ready
```

- The dev mode credentials are `pinionadmin` / `pinionadmin`. Environment variables override them.
- With `--seed DIR`, the server loads the `DIR/<bucket name>/...` tree as buckets and objects.
- In GitHub Actions, use the `action.yml` in this repository. It also sets environment variables such as `AWS_ENDPOINT_URL` for you.

```yaml
- uses: paps-jp/pinion@main
  with:
    buckets: artifacts
- run: aws s3 cp build.zip s3://artifacts/
```

For Go tests, use the [Testcontainers](https://golang.testcontainers.org/) module `github.com/paps-jp/pinion/testcontainers/go` (it is a separate Go module, so it adds no dependencies to Pinion itself).

```go
ctr, err := pinion.Run(ctx, pinion.DefaultImage, pinion.WithBuckets("artifacts"))
testcontainers.CleanupContainer(t, ctr)
addr, _ := ctr.ConnectionString(ctx) // pass it as is to minio-go's minio.New(addr, ...)
```

## Releases

Pushing a `v*` tag makes [.github/workflows/release.yml](.github/workflows/release.yml) put binaries for each OS (linux, darwin, windows × amd64, arm64, with `SHA256SUMS`) on a GitHub release and publish a multi-architecture image to `ghcr.io/paps-jp/pinion:<tag>` and Docker Hub (`papsjp/pinion:<tag>`). Tags with a suffix such as `-alpha` are treated as pre-releases and do not update `latest`.

## MinIO compatibility

| MinIO | Pinion | Notes |
|---|---|---|
| `MINIO_ROOT_USER` / `MINIO_ROOT_PASSWORD` | `PINION_ROOT_USER` / `PINION_ROOT_PASSWORD` | Both names are accepted |
| `MINIO_VOLUMES` / `MINIO_ADDRESS` / `MINIO_DOMAIN` / `MINIO_REGION` | The `PINION_*` variables of the same name | Both names are accepted |
| `minio server /data --console-address :9001` | Works as is | `--console-address` sets the Web Console listen address (default `:9001`) |
| `/minio/health/live`, `/minio/health/ready` | Same URLs | `/pinion/health/*` answers too |
| `MC_HOST_<alias>` | Accepted as is | `PINION_HOST_<alias>` works too |
| `server /data{1...4}`, `server http://node{1...4}/data{1...4}` | Works as is | Data is stored with Reed–Solomon erasure coding. Change the parity with `MINIO_STORAGE_CLASS_STANDARD=EC:N` (`PINION_` too). Pinion's own on-disk format differs from MinIO's, but `pinion migrate import` reads the drives of a stopped MinIO deployment directly (`pinion migrate run` copies over S3) |
| On-disk data format (`xl.meta`) | Not compatible (can be read) | Pinion has its own format. Import MinIO data with `pinion migrate import`, or take it over in place with `pinion server --minio-takeover` (to copy over S3, use `pinion migrate run`, rclone or similar) |

## Migrate from MinIO

```sh
pinion alias set minio http://old-minio:9000 ACCESS_KEY SECRET_KEY
pinion migrate plan minio local      # check beforehand what can be moved and what will be lost
pinion migrate run  minio local      # copy (if interrupted, run it again to resume; every object's content is verified)
pinion migrate sync minio local --remove   # copy only the differences just before the switchover
pinion migrate import /mnt/minio/data local --versions all   # import directly from the drives of a stopped MinIO
```

What can be carried over and the detailed procedures are in [docs/migration-from-minio.md](docs/migration-from-minio.md).

## Operations (TLS, metrics, diagnostics, declarative configuration)

```sh
pinion server /data --certs-dir /etc/pinion/certs   # public.crt / private.key (same layout as MinIO). PINION_TLS_CERT / PINION_TLS_KEY work too
pinion server --dev --tls                           # generates a self-signed certificate for development and trusts it from the alias "local"
pinion doctor local                                 # diagnoses connectivity, authentication, clock skew, TLS expiry, protection level and free disk space
pinion diff  -f pinion.yaml local                   # show the differences from the declared state
pinion apply -f pinion.yaml local                   # apply the differences (running it repeatedly gives the same result)
```

- Metrics: Prometheus format at `/pinion/metrics` and at MinIO's paths `/minio/v2/metrics/{cluster,node}`. By default they require SigV4 (root or `admin:Prometheus`); setting `PINION_PROMETHEUS_TOKEN` switches to a Bearer token, and `PINION_PROMETHEUS_AUTH_TYPE=public` turns authentication off. For common dashboards, the metrics are also exported under MinIO's names (such as `minio_s3_requests_total`).
- The `pinion.yaml` format is in [docs/schema/pinion.schema.json](docs/schema/pinion.schema.json) (JSON Schema). Only what the file lists is managed; anything it does not list is not deleted.
- For self-signed certificates, the CLI supports `--insecure` and a `caFile` per alias.

## Event notifications, hooks and plugins

```sh
# Targets are configured on the server (MinIO's MINIO_NOTIFY_WEBHOOK_* works too)
PINION_NOTIFY_WEBHOOK_ENABLE_CI=on PINION_NOTIFY_WEBHOOK_ENDPOINT_CI=https://ci.example.com/hook pinion server /data
pinion events add local/media ci --event put --suffix .jpg    # send to arn:pinion:sqs::ci:webhook
pinion events targets local                                   # check queues, DLQs and delivery counts
pinion events replay local --since 1h                         # rerun failed downstream processing
pinion events retry local                                     # resend the events in the DLQ
```

- Events can also go to Kafka and NATS (`MINIO_NOTIFY_KAFKA_*` and `MINIO_NOTIFY_NATS_*` work with the same meaning). Both use built-in clients: Kafka supports acks=all, TLS and SASL (PLAIN, SCRAM-SHA-256/512); NATS supports TLS, user and password, tokens and JetStream acknowledgements.

  ```sh
  PINION_NOTIFY_KAFKA_ENABLE_K1=on PINION_NOTIFY_KAFKA_BROKERS_K1=kafka1:9092,kafka2:9092 PINION_NOTIFY_KAFKA_TOPIC_K1=s3-events \
  PINION_NOTIFY_NATS_ENABLE_N1=on PINION_NOTIFY_NATS_ADDRESS_N1=nats:4222 PINION_NOTIFY_NATS_SUBJECT_N1=s3.events PINION_NOTIFY_NATS_JETSTREAM_N1=on \
  pinion server /data
  pinion events add local/media arn:pinion:sqs::k1:kafka --event put
  ```
- Events can also go to Elasticsearch or OpenSearch, Redis, PostgreSQL, MQTT and AMQP (RabbitMQ), with MinIO's variables (`MINIO_NOTIFY_ELASTICSEARCH_*`, `_REDIS_*`, `_POSTGRES_*`, `_MQTT_*`, `_AMQP_*`) and built-in clients. Elasticsearch, Redis and PostgreSQL keep either one entry per object (`FORMAT=namespace`, a mirror of the bucket) or every event (`FORMAT=access`, a log). See [Event notifications](https://paps-jp.github.io/pinion/events/).
- Events are sent in the S3 `Records[]` format (with `EventName` and `Key` at the top, as MinIO does). They are queued on disk, with retries (doubling the interval each time), a DLQ, and a 24-hour log for replays. The supported event types are ObjectCreated, ObjectRemoved, ObjectTagging and LifecycleExpiration.
- Pre-write hooks: when `PINION_HOOK_PUT_ENDPOINT` is set, the server asks that endpoint with JSON before a PUT, a copy or the start of a multipart upload, and rejects the write if the answer is `{"allow": false, "reason": "..."}`. Adjust the behaviour with `PINION_HOOK_PUT_BUCKETS`, `PINION_HOOK_PUT_PREFIX`, `PINION_HOOK_TIMEOUT` and `PINION_HOOK_FAIL=open|closed` (default closed).
- CLI plugins: typing `pinion foo` runs `pinion-foo` from the PATH (the same approach as git and kubectl).
- **WASM and gRPC plugins**: add write checks (`hook/v1`), transforms on download (`transform/v1`, `GET ...?x-pinion-transform=name`), event receivers (`event-target/v1`) and external key management (`kms/v1`). WASM plugins run in a built-in interpreter (it passes the official WebAssembly 2.0 test suite) with no access to files or the network, and with limits on instructions, memory and time. gRPC plugins run as child processes; they are restarted when they crash, and calls to them pause for a while when failures continue.
  ```sh
  PINION_PLUGINS_DIR=/etc/pinion/plugins pinion server /data
  pinion plugin status local
  ```
  The contract is in [docs/plugins/abi-v1.md](docs/plugins/abi-v1.md), and the manifest format in [docs/schema/pinion-plugin.schema.json](docs/schema/pinion-plugin.schema.json) (check a manifest with `pinion plugin validate`).
- **Plugin development**: SDKs for Go, TypeScript (Node.js and AssemblyScript) and Rust ([sdk/](sdk/), each using only its standard library), with templates, a development server and conformance tests. The samples (9 of them, including thumbnails, masking personal information, Slack notifications and an external KMS) pass the conformance tests in CI.
  ```sh
  pinion plugin new guard --type hook --lang go   # --lang rust / ts, --type transform / sink / kms
  cd guard && pinion plugin test                  # build, conformance tests and the examples in pinion-plugin.test.yaml
  pinion plugin dev                               # development server that rebuilds and reloads on every change
  ```

## Observability (OpenTelemetry)

When `OTEL_EXPORTER_OTLP_ENDPOINT=http://collector:4318` is set, Pinion sends traces, metrics and audit logs over OTLP/HTTP (protobuf), following the standard `OTEL_*` environment variables. The span of each S3 operation continues the client's `traceparent` and is propagated to the internal RPC between nodes. The audit log records the operation, bucket, key, access key, source, User-Agent and `x-pinion-agent-session` (the AI agent session). The Prometheus-format `/pinion/metrics` remains available.

## Data protection (trash, point-in-time restore, protection levels)

```sh
pinion mb --trash 7d local/docs              # create a bucket that keeps deleted or overwritten data for 7 days (versioning and automatic deletion)
pinion trash enable local/photos --days 30   # add the trash to an existing bucket
pinion restore local/docs --at 2026-11-28T09:00 --dry-run   # check what would change if the bucket were restored to that time
pinion restore local/docs --ago 1h                          # rewind to the state of 1 hour ago (to redo a pipeline)
pinion status local                          # show the protection level and the next steps to take
```

- **Object Lock (write-once copies)**: keeps ransomware or leaked credentials from deleting even your backups.

  ```sh
  pinion mb --lock governance:30d local/backups     # cannot be removed by delete or overwrite for 30 days (administrators can make exceptions with the bypass permission)
  pinion mb --lock compliance:1y local/ledger       # nobody, root included, can remove it for 1 year
  pinion retention info local/ledger/2026.csv       # retention date of each version
  pinion legalhold on local/backups/db.dump         # cannot be removed until the hold is released, regardless of the retention date
  ```

  Supports S3 Put/GetObjectLockConfiguration, Put/GetObjectRetention, Put/GetObjectLegalHold, the `x-amz-object-lock-*` headers and `x-amz-bypass-governance-retention`. Lifecycle rules and the trash do not remove versions under retention either. The "Backups" template of the Console wizard enables Object Lock (governance, 30 days) in addition to the trash.
- **Replication to another site**: copies new versions asynchronously, one way, to another S3 (another Pinion, MinIO, AWS S3, R2 and so on).

  ```sh
  pinion alias set dr https://dr.example.com:9000 ACCESS_KEY SECRET_KEY
  pinion replicate add local/prod --to dr/prod-copy --delete-markers   # replicate writes from now on (versioning is enabled automatically)
  pinion replicate resync local/prod                                   # replicate existing objects too
  pinion replicate status local                                        # pending count, failure count and lag
  pinion verify --replica local/prod                                   # compare with the replica
  ```

  Supports S3 Put, Get and DeleteBucketReplication (filtering by prefix and tags, replicating delete markers) and `x-amz-replication-status` (PENDING, COMPLETED, FAILED, REPLICA). Target credentials are stored encrypted with the root secret. The queue is kept on disk, so sending resumes after a restart. Each target has 16 senders (`PINION_REPLICATION_WORKERS`); the versions of one key always use the same sender, so they arrive in order. While a target is down, retries continue, and the lag and failure count are also visible in the metrics (`pinion_replication_*`). With several drives (protection level 1 or higher), enabling the trash and replication on every bucket gives protection level 3, and also using Object Lock gives protection level 4.
- **Server-side encryption (SSE)**: creates a separate key for each object and stores the data encrypted with AES-256-GCM in 64 KiB chunks (range reads are supported).

  ```sh
  export PINION_KMS_SECRET_KEY="my-key:$(openssl rand -base64 32)"   # MINIO_KMS_SECRET_KEY works too, in the same format
  pinion server
  pinion encrypt set local/secrets s3                 # make SSE-S3 the bucket default
  pinion admin kms key create local team-a            # add a key for SSE-KMS
  pinion encrypt set local/finance kms:team-a
  ```

  Supports SSE-S3 (`AES256`), SSE-KMS (`aws:kms` with a key ID), SSE-C (keys provided by the client; HTTPS is required), and Put, Get and DeleteBucketEncryption. Key information is stored encrypted in the metadata, and plaintext keys are never written to disk. KMS keys are derived from the master key with HKDF. An external KMS (such as Vault) is connected by naming a `kms/v1` gRPC plugin with `PINION_KMS_PLUGIN=name` (the external KMS issues each object's key, and only the sealed form is stored).
- Starting the server with `pinion server --trash-default 7d` (or `PINION_TRASH_DEFAULT`) enables the trash on every newly created bucket.
- Lifecycle: supports Expiration (Days / Date / ExpiredObjectDeleteMarker), NoncurrentVersionExpiration (NoncurrentDays / NewerNoncurrentVersions), AbortIncompleteMultipartUpload, and filtering by prefix, tags and size. Change the scan interval with `PINION_SCANNER_INTERVAL` (default 1 hour), or run it at once with `pinion lifecycle run local`. A version that a replication rule wants copied is kept until it is (its status is `PENDING` or `FAILED`; the scan reports it as `unreplicated`), so expiring a bucket that replicates elsewhere never loses what the other side lacks.
- CORS is decided by per-bucket rules (PutBucketCors). For development, `PINION_CORS_ALLOW_ALL=1` allows everything.

## Multiple drives (erasure coding, automatic healing, failure drills)

```sh
pinion server /data{1...4}                 # spread data over 4 drives (default EC:2 = readable with up to 2 drives broken)
pinion verify local                        # read all data and check for bitrot (silent corruption) and missing pieces (read only)
pinion admin heal local --deep             # rebuild missing or corrupt pieces from the remaining drives
pinion server --dev /tmp/d{1...4}          # for practice; dev mode can inject failures
pinion chaos kill-drive local d3           # stop drive 3 (reads and writes continue)
pinion chaos corrupt local d2              # corrupt the data on drive 2 -> detected by verify, repaired by heal
pinion chaos revive local d3
```

- The drives are divided into sets of 2 to 16 drives (erasure sets) based on the drive count. Change the parity with `PINION_STORAGE_CLASS_STANDARD=EC:N` (`MINIO_STORAGE_CLASS_STANDARD` works too).
- Grow by pools: add drives after the existing ones (`pinion server /data{1...4} /data{5...8}`) and the new group becomes a second pool on the next start; new keys go to the pool with more free space. `pinion admin pool decommission ALIAS 0` moves every key of a pool, with its versions unchanged, to the other pools while the server keeps serving, so old disks can be removed ([Distributed deployments](https://paps-jp.github.io/pinion/distributed/#grow-with-pools)).
- Data is Reed–Solomon encoded in 1 MiB blocks, and each block is stored with a CRC-32C (a SHA-256 in objects written before v1.0.0-rc.13). When a read finds a corrupt block, Pinion rebuilds it from the remaining drives, returns it, and adds it to the automatic healing queue.
- When a drive goes down in the middle of a write, or a drive is replaced with an empty disk, automatic healing (Heal) restores the data. A full check runs every `PINION_HEAL_INTERVAL` (default 24 hours).
- To run on several nodes, give every node the same list of endpoints in the same order (the same form as MinIO).

  ```sh
  # 4 nodes (node1 to node4), each with 4 drives
  pinion server http://node{1...4}:9000/data{1...4}
  ```

  Nodes talk to each other over HTTP/2 on the same port as S3 (with TLS configured it becomes HTTPS, and peers are verified with the certificates in `--certs-dir` and `CAs/`). Requests are signed with a key derived from the root credentials, so use the same `PINION_ROOT_USER` / `PINION_ROOT_PASSWORD` on every node. The first node initializes all the empty drives, and the other nodes wait for it. Writes are serialized with locks taken from a majority of the nodes. When a node goes down, reads and writes continue on the remaining drives. A node that comes back picks up the data written while it was away through automatic healing.
- To build a cluster without distributing certificates by hand, use `pinion cluster init` and `pinion cluster join`. The first node creates a CA for the cluster, and a joining node only needs a join token (containing the CA fingerprint and a join secret) to have its node certificate issued automatically. A token can be used any number of times until you create a new one with `pinion cluster token`, so once every node has joined, create a new token to invalidate the old one. Traffic between nodes uses mutual TLS (mTLS), and internal RPC from peers without a certificate is rejected.

  ```sh
  # node1
  pinion cluster init --advertise https://node1:9000 https://node{1...4}:9000/data{1...4}
  pinion server
  # node2 to node4 (use the token printed by node1)
  pinion cluster join pinion-join-... --advertise https://node2:9000
  pinion server
  pinion cluster status local                 # state of the nodes and the metadata (Raft)
  ```

  Cluster-wide settings such as IAM are replicated to every node with a built-in Raft implementation (up to 5 voting nodes; the rest are learners). Object data and bucket settings are stored on the erasure-coded drives.
- Add machines from the Console: run `pinion join` (no token) on a new server; it shows up under Cluster → New servers, and entering the code it displays adds it as a pool or a witness ([From the Console](https://paps-jp.github.io/pinion/distributed/#from-the-console-new-servers-on-the-network-simplest)).
- Add machines to a running cluster with one command each: `pinion cluster add local --nodes 2` (or Add nodes on the Console's Cluster page) prints `pinion join TOKEN`; run it on each new machine, and once all of them run, their drives become a new pool without a restart. A pool of a distributed deployment can also be decommissioned; its nodes then leave the cluster ([Add nodes to a distributed deployment](https://paps-jp.github.io/pinion/distributed/#add-nodes-to-a-distributed-deployment)).
- A server that runs alone with two drives or more becomes node 1 of a cluster with its data, users and settings: `pinion cluster init --advertise https://node1:9000 /data{1...4}`, a restart, then `pinion cluster add` ([Turn a single server into a cluster](https://paps-jp.github.io/pinion/distributed/#turn-a-single-server-into-a-cluster)).
- `pinion cluster relayout` lays the pools out again as one pool over every machine, like a RAID over machines (N machines keep N−1 machines' worth of data, any one can be lost), with an estimate of what each machine writes and a speed limit; a witness (a small machine with no drive) keeps two machines' metadata going when one stops ([Protect data across machines](https://paps-jp.github.io/pinion/distributed/#protect-data-across-machines)).
- A cold tier for HDDs: `pinion admin pool tier ALIAS N cold`, and lifecycle Transitions to `COLD` move old objects there ([SSDs and HDDs](https://paps-jp.github.io/pinion/distributed/#ssds-and-hdds-the-cold-tier)).
- `pinion dev --nodes 4 --drives 4` starts a cluster of 4 nodes × 4 drives inside one process (each node uses its own port and they talk over the same internal RPC as a real cluster). Cause failures with `pinion chaos kill-drive local node2/d3` and watch the repair with `pinion verify` and `pinion admin heal`.
- Check the state of the drives and the progress of healing with `pinion admin info`, the "Protection level" page of the Console, and the metrics (`pinion_drive_online`). A single-drive server can also check for corruption with MD5 using `pinion verify` (it cannot repair, so restore from a copy kept elsewhere).

## Users and permissions (IAM)

```sh
pinion admin user add local alice --policy readonly          # the secret is generated automatically and shown only once
pinion admin policy create local home-write ./policy.json   # policy JSON in the same format as AWS
pinion admin policy attach local home-write --user alice
pinion admin group add local devs --members alice --policy readwrite
pinion admin svcacct add local --parent alice --expiry 24h  # an expiring key (an inline policy can narrow it further)
pinion admin backup-config local --out backup.json --passphrase-env BACKUP_PASS
```

- Built-in policies: `readwrite`, `readonly`, `writeonly`, `consoleAdmin`, `diagnostics` (these have the same names as in MinIO), and `agent-readonly` and `agent-sandbox` for AI agents (`agent-sandbox` can write only under `agents/<user name>/` and cannot delete).
- Supports bucket policies (including anonymous public access with Principal `"*"`), explicit deny taking precedence, Conditions (IP address, `aws:SecureTransport`, `s3:prefix` and others) and `${aws:username}`.
- IAM data is stored encrypted with a key derived from the root keys. When you change the root password, start the server once with the old password in `PINION_ROOT_PASSWORD_OLD`.
- Admin API: `/pinion/admin/v1` (SigV4 authentication). The specification is in [docs/api/admin-v1.json](docs/api/admin-v1.json) (OpenAPI 3.1).

### Temporary credentials (STS) and single sign-on (OpenID Connect)

Pinion answers STS `AssumeRole` and `AssumeRoleWithWebIdentity` on the same port as S3 (`POST /`, in the same format as AWS). The keys it returns expire (15 minutes to 12 hours, default 1 hour) and are used together with `X-Amz-Security-Token`. The AWS SDKs, minio-go and `aws sts assume-role` work as they are.

```sh
# Connect an OpenID provider (Keycloak, Entra ID, Google, Okta and others)
PINION_IDENTITY_OPENID_CONFIG_URL=https://idp.example.com/.well-known/openid-configuration PINION_IDENTITY_OPENID_CLIENT_ID=pinion PINION_IDENTITY_OPENID_CLIENT_SECRET=... pinion server /data
```

- `AssumeRole`: called with the keys of an IAM user (or service account), it returns temporary keys with that user's permissions. `Policy` narrows them further. Disabling the original user also makes the temporary keys unusable.
- `AssumeRoleWithWebIdentity`: verifies an OpenID ID token (signed with RS256/384/512, PS256/384/512, ES256/384/512 or EdDSA) and returns keys with the policy named in the `policy` claim (changeable with `PINION_IDENTITY_OPENID_CLAIM_NAME`). To give everyone the same policy, set `PINION_IDENTITY_OPENID_ROLE_POLICY=readonly`. `${aws:username}` becomes `preferred_username` (or `email`, then `sub`, when it is missing).
- The Console shows a "Sign in with single sign-on" button (authorization code + PKCE, state and nonce). The redirect URI to register with the provider is `https://<console>/api/oidc/callback` (it can be fixed with `PINION_IDENTITY_OPENID_REDIRECT_URI`).
- Temporary keys keep no state on the server (they are tokens sealed with a key derived from the root keys). They work on any node of the cluster, and changing the root password invalidates all of them.
- The `MINIO_IDENTITY_OPENID_*` environment variables work with the same meaning.

## Supported S3 API

- **Buckets**: ListBuckets, CreateBucket, HeadBucket, DeleteBucket, GetBucketLocation, Get and PutBucketVersioning (enabled, suspended), GetBucketAcl
- **Objects**: PutObject, POST Object (uploads from HTML forms; the policy supports SigV4 and V2 signatures), GetObject (Range, conditional requests, `response-*` parameters, partNumber), HeadObject, DeleteObject, DeleteObjects, CopyObject (COPY / REPLACE for metadata and tags), Get, Put and DeleteObjectTagging
- **Listing**: ListObjects (V1), ListObjectsV2 (prefix, delimiter, continuation token, `encoding-type=url`), ListObjectVersions (all versions and delete markers, with pagination)
- **Versioning**: a new version on every PUT. GET, HEAD, DELETE, CopyObject and tag operations with `versionId`. Creating and deleting delete markers. In the CLI, use `pinion version enable|suspend|info` and `pinion ls --versions`
- **Multipart**: Create, UploadPart, UploadPartCopy, Complete, Abort, ListParts, ListMultipartUploads
- **Authentication**: SigV4 header signing, presigned URLs, aws-chunked transfers (`STREAMING-AWS4-HMAC-SHA256-PAYLOAD` and its `-TRAILER` variant, `STREAMING-UNSIGNED-PAYLOAD-TRAILER`), temporary credentials (`X-Amz-Security-Token`, STS AssumeRole and AssumeRoleWithWebIdentity)
- **Authorization**: IAM policies and bucket policies are evaluated with per-operation permission names (such as `s3:GetObject`). Get, Put and DeleteBucketPolicy, GetBucketPolicyStatus
- **Replication**: Get, Put and DeleteBucketReplication (one way and asynchronous, to external S3)
- **Object Lock**: CreateBucket (`x-amz-bucket-object-lock-enabled`), Get and PutObjectLockConfiguration, Get and PutObjectRetention, Get and PutObjectLegalHold, GOVERNANCE and COMPLIANCE, the bypass permission (`s3:BypassGovernanceRetention`)
- **Server-side encryption**: SSE-S3, SSE-KMS, SSE-C (Put, Get, Head, Copy, Multipart, ranges), Get, Put and DeleteBucketEncryption
- **Lifecycle and CORS**: Get, Put and DeleteBucketLifecycleConfiguration, Get, Put and DeleteBucketCors, preflight requests and response headers according to the rules
- **Notifications**: Get and PutBucketNotificationConfiguration (Queue, Topic and CloudFunction forms, prefix and suffix filters)
- **Data integrity**: Content-MD5, `x-amz-content-sha256`, checksums (CRC32, CRC32C, CRC64NVME, SHA1, SHA256), accepted in headers or in trailers. When the client sends no checksum, CRC64NVME is computed automatically, as S3 does
- **Conditional writes**: `If-None-Match: *`, `If-Match`

**Not supported** (planned for later phases): ACLs (grants other than `private`; use bucket policies instead), Signature Version 2 (except for POST Object policies), storage class transitions (Transition), `mc admin` compatibility (after a legal review). Unsupported operations return a `NotImplemented` error that gives the reason and the plan. The ceph/s3-tests results are in [docs/compat.md](docs/compat.md).

## Built for AI agents and automation

- `pinion mcp ALIAS`: an MCP server for AI agents (standard input/output; also available over HTTP at `/pinion/mcp` on the S3 port). The default is read-only. Even with `--allow-write`, writes **do not run until a person approves them** (`pinion mcp approve`, or the "Approvals" page of the Console). See [docs/ai-agents.md](docs/ai-agents.md) for details.
- `pinion search ALIAS[/BUCKET] 'tag.project=x AND size>1GB AND modified<7d AND key^logs/'`: find objects by tag, user metadata, size, modification time and Content-Type (also from the Console's search box and the MCP tool `search_objects`).
- Documentation that is easy for AI to read: [docs/llms.txt](docs/llms.txt) and the [CLI](docs/reference/cli.md), [environment variable](docs/reference/environment.md) and [error code](docs/reference/errors.md) references.
- Every command supports `--output json`. The exit codes are 0 (success), 1 (error) and 2 (usage error).
- Errors carry a `hint` that explains what to do, returned both as the `<Hint>` element of the XML and in the `X-Pinion-Hint` header.
- Destructive operations have safeguards: `rm --recursive` does not run without `--force`, and `--dry-run` shows what would happen beforehand.
- Instructions for development are collected in [AGENTS.md](AGENTS.md).

## Development

```sh
go vet ./... && go test ./...
```

The tests include signature verification with AWS's official test vectors, integration tests with the AWS SDK for Go v2 and minio-go, and end-to-end tests of CLI workflows.

## License

Choose either [MIT](LICENSE-MIT) or [Apache-2.0](LICENSE-APACHE) (`MIT OR Apache-2.0`).
"MinIO" is a trademark of MinIO, Inc. Pinion is an independent project, not affiliated with MinIO, Inc.
