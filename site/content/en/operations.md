---
title: Running in production
description: Settings and procedures for running Pinion in production, from TLS, health checks, metrics, OpenTelemetry and logging to diagnostics, declarative configuration, backups and upgrades.
---

Pinion is one binary and needs no extra middleware in production. You still have to provide encryption in transit, monitoring, configuration management and backups yourself. This page collects the settings and procedures for that; the full list of server flags and the most important environment variables are near the end.

## Before you go live

- Choose the root key yourself and give applications their own users or service accounts ([Identity and access](/iam/)).
- Configure TLS (next section).
- Prepare for disk failures by combining several drives ([Distributed deployments](/distributed/)), copies at another site ([Replication](/replication/)) and the trash ([Protect data](/data-protection/)).
- Register the health checks and metrics with your monitoring.
- Back up the configuration (`pinion admin backup-config`).
- Run `pinion doctor` and make sure it reports no warnings.

## Configure TLS

Pinion serves HTTPS with TLS 1.2 or later. The S3 API and the web console use the same certificate.

1. Put the certificate and the private key in one directory, with the same names MinIO uses. If you have intermediate certificates, append them to `public.crt` after the server certificate.

   ```text
   /etc/pinion/certs/
     public.crt     server certificate (PEM)
     private.key    private key (PEM)
     CAs/           CAs that issued the other nodes' certificates (multi-node only)
   ```

2. Make the private key readable only by the user that runs the server.

   ```sh
   chmod 600 /etc/pinion/certs/private.key
   ```

3. Start with `--certs-dir`.

   ```sh
   pinion server --certs-dir /etc/pinion/certs /mnt/disk{1...4}
   ```

   The startup banner shows the certificate file, its expiry and its fingerprint:

   ```text
     S3 API     : https://127.0.0.1:9000
     Console    : https://127.0.0.1:9001
     TLS        : /etc/pinion/certs/public.crt (expires 2027-11-29, sha256 f616ac4a422ad375...)
   ```

4. Check from a client.

   ```sh
   pinion doctor local
   ```

The certificate is looked up in this order:

| Order | Setting | Meaning |
|---|---|---|
| 1 | `PINION_TLS_CERT` and `PINION_TLS_KEY` | the certificate and key files themselves |
| 2 | `--certs-dir DIR` (`PINION_CERTS_DIR`, `MINIO_CERTS_DIR`) | `DIR/public.crt` and `DIR/private.key`; the server stops if they are missing |
| 3 | `~/.pinion/certs/` | used without any setting when `public.crt` and `private.key` are there |
| 4 | `--tls` | creates a self-signed development certificate in `~/.pinion/certs-dev/` (see the tip below) |

- The CAs in `CAs/` are used to verify other nodes in a multi-node deployment (they are read only with `--certs-dir`).
- When the certificate expires in less than 30 days, the server logs a warning at startup. `pinion doctor` warns below 30 days and fails below 14 days.
- Restart the server after renewing the certificate; it is not reloaded while running.
- Clusters created with `pinion cluster init` use the cluster certificates automatically ([Distributed deployments](/distributed/)).

> [!TIP]
> `pinion server --dev --tls` creates a one-year self-signed certificate for `localhost`, `127.0.0.1`, `::1` and the host name, and makes the alias `local` trust it. Do not use it in production; `--tls` without `--dev` logs a warning. To reach a server with a self-signed certificate from the CLI, use the alias option `--ca FILE` (`--insecure` turns verification off and is for development only).

## Health checks

The health check URLs need no authentication. They answer `GET` and `HEAD` and report the state with the HTTP status code.

| Path | Returns |
|---|---|
| `/minio/health/live`, `/pinion/health/live` | `200` while the process runs, also during startup (while waiting for other nodes) |
| `/minio/health/ready`, `/pinion/health/ready` | `200` when requests are accepted; `503` during startup (with `Retry-After: 1`) |
| `/minio/health/cluster`, `/minio/health/cluster/read` | the same as `ready` (for monitors that use MinIO's paths) |

For Kubernetes:

```yaml
livenessProbe:
  httpGet:
    path: /minio/health/live
    port: 9000
    scheme: HTTPS        # HTTP without TLS
readinessProbe:
  httpGet:
    path: /minio/health/ready
    port: 9000
    scheme: HTTPS
```

The Docker image of this repository has a `HEALTHCHECK` that runs `pinion --insecure wait --timeout 2s local` (the alias the server points at itself). Scripts can wait for a server the same way with `pinion wait URL`.

## Metrics (Prometheus)

Metrics in the Prometheus text format are served on these paths, all with the same content:

- `/pinion/metrics`
- `/minio/v2/metrics/cluster`, `/minio/v2/metrics/node`, `/minio/v2/metrics/bucket` (MinIO's paths)

Choose the authentication with environment variables:

| Mode | Setting | How to scrape |
|---|---|---|
| signed (default) | none | a SigV4-signed request by root or by a user whose policy allows `admin:Prometheus` |
| bearer token | `PINION_PROMETHEUS_TOKEN=TOKEN` | an `Authorization: Bearer <TOKEN>` header; signed requests are no longer accepted |
| public | `PINION_PROMETHEUS_AUTH_TYPE=public` (`MINIO_PROMETHEUS_AUTH_TYPE` also works) | anyone; takes precedence over the token |

Prometheus cannot sign scrapes with SigV4, so a bearer token is the simplest choice.

1. Choose a token and set it on the server.

   ```sh
   export PINION_PROMETHEUS_TOKEN="$(openssl rand -hex 32)"
   pinion server --certs-dir /etc/pinion/certs /mnt/disk{1...4}
   ```

2. Put the same token into the Prometheus configuration.

   ```yaml
   scrape_configs:
     - job_name: pinion
       metrics_path: /pinion/metrics
       scheme: https
       authorization:
         credentials: "<same value as PINION_PROMETHEUS_TOKEN>"
       static_configs:
         - targets: ["node1:9000", "node2:9000", "node3:9000", "node4:9000"]
   ```

3. Check that the metrics can be read.

   ```sh
   curl -H "Authorization: Bearer $PINION_PROMETHEUS_TOKEN" https://node1:9000/pinion/metrics | head
   ```

The main metrics:

| Name | Type | Meaning |
|---|---|---|
| `pinion_s3_requests_total{api,code}` | counter | requests per S3 operation and HTTP status |
| `pinion_s3_request_duration_seconds{api}` | histogram | latency per operation |
| `pinion_s3_received_bytes_total`, `pinion_s3_sent_bytes_total` | counter | bytes received and sent |
| `pinion_drive_online{drive}` | gauge | 1 while the drive is online |
| `pinion_drive_total_bytes{drive}`, `pinion_drive_free_bytes{drive}` | gauge | drive capacity and free space |
| `pinion_buckets`, `pinion_bucket_objects{bucket}`, `pinion_bucket_usage_bytes{bucket}` | gauge | number of buckets, objects per bucket, bytes per bucket |
| `pinion_protection_level` | gauge | protection level (0 to 4) |
| `pinion_replication_queued{target}`, `pinion_replication_lag_seconds{target}`, `pinion_replication_failed_total{target}` | gauge / counter | replication backlog, lag and failures |
| `pinion_lifecycle_expired_objects_total` and others | counter | objects removed by lifecycle rules |
| `pinion_iam_users`, `pinion_uptime_seconds`, `pinion_build_info{version,commit}` | gauge | IAM users, uptime, build |

For dashboards made for MinIO, Pinion also exports `minio_s3_requests_total`, `minio_s3_requests_errors_total`, `minio_s3_traffic_received_bytes`, `minio_s3_traffic_sent_bytes`, `minio_node_drive_total_bytes`, `minio_node_drive_free_bytes`, `minio_bucket_usage_object_total` and `minio_bucket_usage_total_bytes`.

> [!NOTE]
> On several nodes, every node reports its own numbers. Scrape all of them.

## OpenTelemetry

Set `OTEL_EXPORTER_OTLP_ENDPOINT` to export traces, metrics and the audit log over OTLP/HTTP (protobuf) to an OpenTelemetry Collector or a compatible backend.

```sh
export OTEL_EXPORTER_OTLP_ENDPOINT=http://collector:4318
export OTEL_SERVICE_NAME=pinion-prod
pinion server /mnt/disk{1...4}
```

| Variable | Default | Meaning |
|---|---|---|
| `OTEL_EXPORTER_OTLP_ENDPOINT` | none | base URL; `/v1/traces`, `/v1/metrics` and `/v1/logs` are appended |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`, `..._METRICS_ENDPOINT`, `..._LOGS_ENDPOINT` | none | full URL per signal (overrides the base URL) |
| `OTEL_EXPORTER_OTLP_HEADERS` | none | headers sent with every export (`k=v,k2=v2`, e.g. authentication) |
| `OTEL_SERVICE_NAME` | `pinion` | `service.name` |
| `OTEL_RESOURCE_ATTRIBUTES` | none | resource attributes (`k=v,k2=v2`) |
| `OTEL_TRACES_EXPORTER`, `OTEL_METRICS_EXPORTER`, `OTEL_LOGS_EXPORTER` | `otlp` | `none` turns that signal off |
| `OTEL_TRACES_SAMPLER` | `parentbased_always_on` | `always_on`, `always_off`, `traceidratio`, `parentbased_*` |
| `OTEL_TRACES_SAMPLER_ARG` | 1 | ratio for `traceidratio` (0 to 1) |
| `OTEL_METRIC_EXPORT_INTERVAL` | 60000 | metric export interval in milliseconds |

- Traces: one span per S3 operation. The client's `traceparent` (W3C Trace Context) is continued and passed on to internal RPC between nodes.
- Metrics: the same content as `/pinion/metrics`.
- Audit log: one record per request with the operation, bucket, key, access key, source address, User-Agent and the AI agent session (`x-pinion-agent-session`). The audit log is only available over OTLP.

## Logging

- Server logs go to standard error; the startup banner goes to standard output.
- The default format is text (`time=... level=INFO msg="..."`). `PINION_LOG_FORMAT=json` or `--output json` switches to JSON.
- `--log-level` (`PINION_LOG_LEVEL`) selects `debug`, `info` (default), `warn` or `error`.
- `PINION_EVENT_LOG=1` logs every bucket event (objects created, removed and so on).
- `pinion server --output json` prints the startup banner as one JSON line (`{"status":"ready","endpoint":...}`), handy for scripts that wait for the server.

Under systemd, the logs end up in the journal:

```ini
[Unit]
Description=Pinion object storage
After=network-online.target
Wants=network-online.target

[Service]
User=pinion
EnvironmentFile=/etc/pinion/pinion.env
ExecStart=/usr/local/bin/pinion server --no-alias --certs-dir /etc/pinion/certs /mnt/disk{1...4}
Restart=on-failure
TimeoutStopSec=30

[Install]
WantedBy=multi-user.target
```

`{1...4}` is expanded by Pinion, not by a shell, so it works in `ExecStart` as written. Put `PINION_ROOT_USER`, `PINION_ROOT_PASSWORD`, `PINION_LOG_FORMAT=json` and so on into `/etc/pinion/pinion.env` with mode 600. On `SIGTERM` the server stops accepting connections and waits up to 10 seconds for requests in flight.

## Diagnostics (pinion doctor)

`pinion doctor` checks connectivity, authentication, clock skew, TLS expiry, the protection level and free disk space, and prints what to do about each problem.

```sh
pinion doctor local                          # check the connection to a server and its setup
pinion doctor --data-dir /mnt/disk1          # check a data directory on this machine
pinion doctor --port 9000                    # check that a port is free (before installing)
```

```text
✔ reachable    https://127.0.0.1:9000 answers
✔ clock        client and server clocks agree
✔ tls          TLS 1.3, certificate valid for 364 days
✔ ready        the server is ready
✔ auth         signed in as admin (3 buckets visible)
! protection   protection level 0: single drive, no redundancy: a disk failure loses data
    hint: Keep a copy elsewhere (`pinion migrate run`), enable the trash and back up the configuration (`pinion status` lists the steps).
! iam          no IAM users: every client uses the root key
    hint: Create scoped users for apps and CI (`pinion admin user add`).
```

| Check | What it looks at |
|---|---|
| `reachable`, `ready` | whether `/minio/health/live` and `/minio/health/ready` answer |
| `clock` | clock skew: a warning above 1 minute, a failure above 15 minutes (signed requests are rejected) |
| `tls` | days until the certificate expires; a warning for unencrypted connections over the network |
| `auth` | whether a request signed with the alias' key succeeds |
| `protection`, `iam`, `trash` | protection level, whether IAM users exist, buckets without the trash (needs admin rights) |
| `data-dir`, `disk-space` | whether the data directory is writable with fsync; a warning below 10% free, a failure below 2% |
| `port` | whether the `--port` port is free |
| `permissions` | that `credentials.json` and `config.json` are not readable by other users (not on Windows) |

Any failure (`✘`) makes the exit code 1. Without an ALIAS, `~/.pinion/data` is checked.

## Declarative configuration (pinion diff / apply)

Describe buckets, policies, users and groups in `pinion.yaml` and keep it in Git. `pinion diff` shows the differences and `pinion apply` applies them. Running it again changes nothing, and nothing the file does not mention is changed or deleted.

1. Write `pinion.yaml`. The format is defined by [docs/schema/pinion.schema.json](https://github.com/paps-jp/pinion/blob/main/docs/schema/pinion.schema.json) (JSON Schema).

   ```yaml
   # pinion.yaml
   version: 1

   policies:
     - name: ci-artifacts-rw
       document:
         Version: "2012-10-17"
         Statement:
           - Effect: Allow
             Action: ["s3:ListBucket"]
             Resource: ["arn:aws:s3:::ci-artifacts"]
           - Effect: Allow
             Action: ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"]
             Resource: ["arn:aws:s3:::ci-artifacts/*"]

   users:
     - accessKey: ci-runner
       secretKeyEnv: CI_RUNNER_SECRET   # used only when the user is created
       policies: [ci-artifacts-rw]
     - accessKey: grafana
       policies: [diagnostics]

   groups:
     - name: analysts
       members: [grafana]
       policies: [readonly]

   buckets:
     - name: ci-artifacts
       trash: 7d
       lifecycle:
         - id: expire-old-builds
           prefix: builds/
           expireDays: 30
         - id: abort-stale-uploads
           abortUploadsDays: 2
     - name: backups
       lock: governance:30d
       trash: 14d
     - name: www
       policy: public-read
       cors:
         - origins: ["https://example.com"]
           methods: [GET, HEAD]
           maxAge: 3600
   ```

   A bucket can also list `notifications`: rules that send its events to targets configured on the server (`target`, `events` such as `put` or `delete`, and optionally `id`, `prefix`, `suffix`; see [Event notifications and hooks](/events/)). The list replaces every rule of the bucket.

2. Look at the differences (nothing is changed).

   ```sh
   export CI_RUNNER_SECRET='a-long-secret-for-ci'
   pinion diff -f pinion.yaml local
   ```

   ```text
   + policy        ci-artifacts-rw          create policy
   + user          ci-runner                create user with policies ci-artifacts-rw
   + user          grafana                  create user with policies diagnostics
   + group         analysts                 create group
   + bucket        ci-artifacts             create bucket
   ~ versioning    ci-artifacts             unversioned -> Enabled
   ~ lifecycle     ci-artifacts             set 4 lifecycle rules
   + bucket        backups                  create bucket with Object Lock
   ~ lock          backups                  none -> governance:30d
   ~ versioning    backups                  unversioned -> Enabled
   ~ lifecycle     backups                  set 2 lifecycle rules
   + bucket        www                      create bucket
   ~ cors          www                      set 1 CORS rules
   ~ bucket-policy www                      set bucket policy

   14 change(s) planned; run `pinion apply` to apply them.
   ```

3. Apply them. For users without `secretKeyEnv` a secret is generated and shown once.

   ```sh
   pinion apply -f pinion.yaml local
   ```

   ```text
   + user          grafana                  create user with policies diagnostics
       generated secret key: WI9KsVOgrxjOYDfY6vZFO3lgIoQE2YoIL6dvrQsx   (shown once; store it now)
   ...
   14 change(s) applied.
   ```

4. Run `pinion diff` again: it reports `0 change(s) planned.`

- `+` means create, `~` change, `-` delete.
- `pinion apply --plan` is the same as `pinion diff`. In CI, review `pinion diff` before running `apply`.
- `trash` enables versioning and adds the trash lifecycle rules (the "4 rules" above are the two trash rules plus the two listed ones).
- `lock` creates the bucket with Object Lock enabled. Object Lock cannot be turned off later.
- A bucket's `policy` is `private` (remove the policy), `public-read`, or a policy document. `publicRead: [prefix/]` publishes selected prefixes only.
- `quota: 500GiB` sets the bucket's [quota](#bucket-quotas), and `quota: none` removes it. Without the field, the quota is left as it is.
- A user's secret is set only when the user is created. Changing the value behind `secretKeyEnv` later does not change existing users.
- Unknown fields are errors, and then nothing is changed. JSON files work too. YAML anchors and multiple documents are not supported.

## Behind a reverse proxy

When Pinion sits behind nginx, HAProxy or a similar proxy, follow these rules. SigV4 signatures cover the host name, the path and headers, so rewriting any of them causes `SignatureDoesNotMatch`.

- Pass the `Host` header unchanged, including the port.
- Do not rewrite the path. Serving Pinion below a sub-path (such as `https://example.com/s3/`) is not possible.
- Path-style addressing (`https://s3.example.com/bucket/key`) is the default. For virtual-host style (`https://bucket.s3.example.com/key`), set `--domain s3.example.com` (`PINION_DOMAIN`) and provide wildcard DNS and a wildcard certificate.
- Remove body size limits and request buffering for large uploads.
- The web console listens on its own port (default 9001); publish it under a separate server name if needed.
- Do not route the internal traffic between nodes through the proxy; nodes must reach each other directly.
- `aws:SourceIp` conditions see the proxy's address (`X-Forwarded-For` is not read).
- With OpenID Connect, set `PINION_IDENTITY_OPENID_REDIRECT_URI` to the public URL.

An nginx example:

```text
server {
    listen 443 ssl;
    server_name s3.example.com;
    ssl_certificate     /etc/nginx/tls/s3.example.com.crt;
    ssl_certificate_key /etc/nginx/tls/s3.example.com.key;

    client_max_body_size 0;          # no upload size limit
    proxy_request_buffering off;     # stream request bodies
    proxy_buffering off;

    location / {
        proxy_set_header Host $http_host;
        proxy_http_version 1.1;
        proxy_pass http://127.0.0.1:9000;
    }
}
```

## Backups

A Pinion deployment consists of the following parts; protect each one in its own way.

| What | How |
|---|---|
| object data | replicate it to S3 at another site (`pinion replicate add`, [Replication](/replication/)), or copy it to another server with `pinion migrate run` / `sync`; the trash and Object Lock protect against deletes and overwrites |
| IAM and bucket settings | run `pinion admin backup-config ALIAS --out FILE --passphrase-env VAR` regularly ([Identity and access](/iam/)) |
| root key | `PINION_ROOT_USER` and `PINION_ROOT_PASSWORD`, or `credentials.json`; needed to read the IAM data |
| KMS master key | `PINION_KMS_SECRET_KEY`; without it, encrypted objects cannot be read |
| cluster directory | `~/.pinion/cluster` on the node that ran `pinion cluster init` (above all `ca.key`) |
| declarative configuration | keep `pinion.yaml` in Git |

> [!WARNING]
> Do not copy drive directories with `cp` or `rsync` while the server runs. A copy taken in the middle of writes may not restore correctly. Copy data over the S3 API (replication or `pinion migrate`).

## Upgrades

1. Read the [release notes](https://github.com/paps-jp/pinion/releases) and check whether the on-disk format changes.
2. Back up the configuration.

   ```sh
   pinion admin backup-config local --out before-upgrade.json --passphrase-env BACKUP_PASS
   ```

3. Stop the server (on a cluster, every node).
4. Replace the binary (or the container image) with the new version.
5. Start it and check the version and state with `pinion version` and `pinion admin info local`.
6. Confirm with `pinion doctor local` and `pinion verify local` that everything is fine.

- The on-disk format is versioned. A newer Pinion reads older formats; an older Pinion refuses drives written in a newer format ("written by a newer Pinion ... upgrade Pinion").
- When the format version goes up (for example single drives from v2 to v3), the drive is converted once and cannot go back. If you might downgrade, copy the data before upgrading.
- From v1.0.0-rc.13, new objects on erasure sets are written with CRC-32C block hashes and `meta.json` v4, which v1.0.0-rc.12 and older refuse to read. Set `PINION_BITROT_HASH=sha256` while you may still need to go back.
- From v1.0.0-rc.13, a single drive on Linux says format v4 in `format.json` while the server runs with the meta log (`PINION_META_LOG`, on by default), and older builds refuse it. A stop puts it back to v3 once its last checkpoint has finished; a stop waits at most 5 seconds for it, so on a busy volume the drive can stay at v4, as it does after a crash. Before going back to an older build, check `format.json`: if it still says 4, start v1.0.0-rc.13 or later once with `PINION_META_LOG=off`, which replays the log, waits for the sync and sets v3, and stop it.
- A single drive also goes to format v5 for good the first time it starts with `PINION_PACK=on`, even with the same build. Try the setting on a copy if you may need older builds.
- On a cluster, run the same version on every node. Replacing nodes one at a time (a rolling upgrade) is not a documented procedure in this release.
- From v1.0.0-rc.14, a distributed deployment can add and decommission pools ([Add nodes to a distributed deployment](/distributed/#add-nodes-to-a-distributed-deployment)). `pools.json` then records the drives of each pool, the `adding` state and the lock service's nodes, which v1.0.0-rc.13 and older do not know: once a pool was added or decommissioned, run v1.0.0-rc.14 or later on every node.
- From v1.0.0-rc.18, the key locks of the erasure sets of pools other than the first have new names, the same on every node (they were numbered by each node and could differ after a decommission or a re-layout). A cluster with several pools excludes concurrent writes to a key only between nodes of the same version: stop the writes, or upgrade every node at once.

## Bucket quotas

A quota is a hard upper limit on the size of a bucket. A write that would take the bucket above it is refused with `BucketQuotaExceeded` (HTTP 400); nothing is stored.

```sh
pinion quota set local/uploads --size 500GiB   # set or change
pinion quota info local/uploads                # quota, usage and object count
pinion quota clear local/uploads               # remove
```

- **What counts**: the size of the latest version of every object, as shown by `pinion quota info`. Noncurrent versions and the trash are not counted, and neither are incomplete multipart uploads until they are completed.
- **When it is checked**: PutObject, POST uploads and CopyObject check the size of the new object; UploadPart and UploadPartCopy check each part; CompleteMultipartUpload checks the whole object. An overwrite counts in full, so a bucket close to its quota may refuse to replace an object with one of the same size.
- **Sizes**: KB, MB, GB and TB are powers of 1000; KiB, MiB, GiB and TiB powers of 1024.
- **Elsewhere**: the bucket page of the [Console](/console/) shows and sets the quota, `quota: 500GiB` (or `none`) sets it in [pinion.yaml](#declarative-configuration-pinion-diff-apply), and the admin API has `GET`, `PUT` and `DELETE /pinion/admin/v1/buckets/BUCKET/quota`. The permissions are `admin:GetBucketQuota` and `admin:SetBucketQuota`.
- Quotas set on MinIO are not carried over by an import or a takeover yet; set them again with `pinion quota set`.

## Capacity and full disks

- Pinion does not reserve space and does not stop writes in advance when space runs low. When a disk is full, the write fails with an error and nothing partial is stored.
- Monitor `pinion_drive_free_bytes` and alert early. `pinion doctor --data-dir` warns below 10% free and fails below 2%.
- In buckets with the trash or versioning, deleting objects frees no space until the retention period has passed. Lifecycle rules remove old versions ([Protect data](/data-protection/)).
- For usable capacity with several drives, see "Plan the capacity" in [Distributed deployments](/distributed/).

## Server flags

All flags of `pinion server [flags] [DIR...]`. Flags may appear before or after the arguments.

| Flag | Environment variable | Default | Meaning |
|---|---|---|---|
| `DIR...` (arguments) | `PINION_VOLUMES`, `MINIO_VOLUMES` | `~/.pinion/data` | data directory, or the list of drives or node endpoints (`{1...N}` works) |
| `--address`, `-a` | `PINION_ADDRESS`, `MINIO_ADDRESS` | `:9000` | listen address of the S3 API |
| `--console-address` | `PINION_CONSOLE_ADDRESS`, `MINIO_CONSOLE_ADDRESS` | `:9001` | listen address of the web console; `off` disables it; if the default port is busy the server starts without the console and logs a warning |
| `--certs-dir`, `-S` | `PINION_CERTS_DIR`, `MINIO_CERTS_DIR` | none (`~/.pinion/certs` if present) | directory with `public.crt`, `private.key` and `CAs/` |
| `--tls` | none | off | create a self-signed development certificate and serve HTTPS |
| `--domain` | `PINION_DOMAIN`, `MINIO_DOMAIN` | none | domains for virtual-host style requests (comma-separated) |
| `--region` | `PINION_REGION`, `MINIO_REGION`, `MINIO_SITE_REGION` | `us-east-1` | region name |
| `--log-level` | `PINION_LOG_LEVEL` | `info` | `debug`, `info`, `warn`, `error` |
| `--trash-default` | `PINION_TRASH_DEFAULT` | none | enable the trash on every new bucket (e.g. `7d`) |
| `--plugins-dir` | `PINION_PLUGINS_DIR` | none | directory of WASM and gRPC plugins ([Plugins](/plugins/)) |
| `--cluster-dir` | `PINION_CLUSTER_DIR` | `~/.pinion/cluster` | directory created by `pinion cluster init/join` |
| `--minio-takeover` | `PINION_MINIO_TAKEOVER` | none | serve the drives of a stopped MinIO deployment in place ([Migrating from MinIO](/migration/)) |
| `--dev` | `PINION_DEV=1` | off | development mode: temporary data, `pinionadmin` key, no fsync, fault injection allowed |
| `--buckets` | `PINION_BUCKETS` | none | buckets to create at startup (comma-separated) |
| `--seed` | `PINION_SEED` | none | directory loaded at startup (`DIR/<bucket>/<key>`) |
| `--no-alias` | none | off | do not register the alias `local`; use it when running as a service |

Every command also accepts `--output json` (one JSON document per line) and `--insecure` (skip TLS verification, for development only).

## Important environment variables

| Variable | Default | Meaning |
|---|---|---|
| `PINION_ROOT_USER`, `PINION_ROOT_PASSWORD` | generated | root key (at least 3 and 8 characters) |
| `PINION_ROOT_PASSWORD_OLD` | none | the previous root password, set once after a change |
| `PINION_CONFIG_DIR` | `~/.pinion` | directory for credentials, aliases and certificates |
| `PINION_TLS_CERT`, `PINION_TLS_KEY` | none | certificate and key files (take precedence over `--certs-dir`) |
| `PINION_BROWSER` | none | `off` disables the web console |
| `PINION_STORAGE_CLASS_STANDARD` | from the set size | parity `EC:N` ([Distributed deployments](/distributed/)) |
| `PINION_HEAL_INTERVAL` | `24h` | period of the full background heal; `0` turns it off |
| `PINION_KMS_SECRET_KEY` | none | SSE master key (`name:base64 of 32 bytes`), the same on every node ([Encryption](/encryption/)) |
| `PINION_FSYNC` | on outside dev mode | `1` / `0` forces fsync on or off |
| `PINION_INLINE_MAX` | 128 KiB ÷ drives of a set, 4–32 KiB | largest object stored inside `meta.json` instead of a data file (a size such as `16KiB`, up to `1MiB`); `0` stores every object in data files |
| `PINION_BITROT_HASH` | `crc32c` | block hash of new shard files on erasure sets; `sha256` keeps them readable by builds before CRC-32C (set it on every node until all run the new version). Existing objects keep their hash |
| `PINION_META_LOG` | on | single drive on Linux with fsync: the key index's WAL carries each new `meta.json`, so a write needs one shared fsync; `off` syncs each `meta.json` on its own. While it is on, the drive's format is v4 (v3 again after a clean stop) |
| `PINION_PACK` | off | single drive: `on` keeps the metadata of new small keys (all versions inline) in the key index's log instead of a directory and `meta.json` each, so a write creates no file. The first start with `on` makes the drive format v5 for good (older builds refuse it); existing keys are not rewritten |
| `PINION_SCANNER_INTERVAL` | `1h` | lifecycle scan period |
| `PINION_REPLICATION_WORKERS` | `16` | senders per replication target (1 to 256); versions of one key always use the same sender |
| `PINION_REPLICATION_QUEUE_LIMIT` | `1000000` | most replications kept queued per target; beyond it new versions stay `PENDING` until `pinion replicate resync` |
| `PINION_SERVER_NAME` | host name | name the server gives itself on the Topology page and to the servers it pairs with for backups (at most 63 characters). In a container the host name is the container's id: set this, or start the container with `--hostname` |
| `PINION_SERVER_URL` | listen addresses | S3 endpoint other machines reach the server by (`http://HOST[:PORT]` or `https://HOST[:PORT]`), shown on the Topology page. For containers and reverse proxies; it is only shown and changes nothing the server does |
| `PINION_LAN_DISCOVERY` | `on` | `off` stops answering Pinion servers that ask who is on the network (UDP 9079), so the Topology page of other servers no longer shows this one. The answer holds the name, version, the ports of the S3 API and Console and the number of servers; nothing secret. A receiving code is still answered while it is valid |
| `PINION_PROMETHEUS_TOKEN`, `PINION_PROMETHEUS_AUTH_TYPE` | none | metrics authentication |
| `PINION_LOG_FORMAT` | text | `json` for JSON logs |
| `PINION_IDENTITY_OPENID_*` | none | OpenID Connect ([Identity and access](/iam/)) |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | none | OpenTelemetry collector |
| `PINION_CHAOS` | none | `1` allows fault injection; never set it in production |
| `PINION_JOIN` | none | A token from `pinion cluster add`: without a cluster directory, `pinion server` first joins as a node of a new pool (containers; [Add nodes to a distributed deployment](/distributed/#add-nodes-to-a-distributed-deployment)) |
| `PINION_JOIN_DRIVES`, `PINION_ADVERTISE` | the existing nodes' paths, the request's address | The drives and this node's URL (`https://HOST:PORT`) when joining with `pinion join` or `PINION_JOIN` |

The complete list is in the [environment variable reference](/reference/environment/). Most MinIO names (`MINIO_*`) work as well.

## Troubleshooting

| Symptom | Cause and fix |
|---|---|
| `SignatureDoesNotMatch` | wrong secret key, or a proxy rewrites `Host` or the path; use path-style addressing or set `PINION_DOMAIN` |
| `RequestTimeTooSkewed` | client and server clocks differ by more than 15 minutes; enable NTP on both |
| metrics return `403` | the request is unsigned or lacks `admin:Prometheus`; use `PINION_PROMETHEUS_TOKEN` or attach a policy |
| `the web console is disabled: its port is in use` at startup | port 9001 is taken; choose another with `--console-address` |
| `no public.crt/private.key in DIR` at startup | the `--certs-dir` directory lacks the files or they are named differently |
| `the TLS certificate expires soon` in the log | the certificate expires within 30 days; renew it and restart |
| `listen on :9000: ... address already in use` | another process holds the port; change `--address` or stop that process |
| `/minio/health/ready` stays `503` | the server is still starting and waiting for nodes or drives; look for `waiting for the other nodes` in the log ([Distributed deployments](/distributed/)) |

All error codes are listed in [Error codes](/reference/errors/).

## Related

- [Install](/install/)
- [Identity and access](/iam/)
- [Distributed deployments](/distributed/)
- [Protect data](/data-protection/), [Replication](/replication/), [Encryption](/encryption/)
- [CLI reference](/reference/cli/), [Environment variables](/reference/environment/), [Error codes](/reference/errors/)
