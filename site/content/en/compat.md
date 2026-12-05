---
title: Compatibility
description: The S3 API operations Pinion supports, its MinIO compatibility (environment variables, command line, URLs), the ceph/s3-tests results, behaviour differences to know about, and the clients it is tested with.
---

Pinion speaks the Amazon S3 API and accepts MinIO's environment variables, command line, health check URLs and metrics paths as they are. Applications, SDKs and monitoring set up for S3 or MinIO therefore work with few or no changes. This page lists the supported and unsupported operations, maps MinIO's settings to Pinion's, gives the results of the compatibility test suite (ceph/s3-tests) and how to reproduce them, and describes the behaviour differences to know about before you migrate.

## Supported S3 API

| Area | Operations |
|---|---|
| Buckets | ListBuckets, CreateBucket, HeadBucket, DeleteBucket, GetBucketLocation, Get/PutBucketVersioning (enabled, suspended), Get/Put/DeleteBucketTagging, GetBucketAcl |
| Objects | PutObject, POST Object (HTML form uploads; the policy may be signed with SigV4 or V2), GetObject (ranges, conditional requests, `response-*` parameters, partNumber), HeadObject, DeleteObject, DeleteObjects, CopyObject (COPY / REPLACE of metadata and tags), Get/Put/DeleteObjectTagging, GetObjectAcl |
| Listings | ListObjects (V1), ListObjectsV2 (prefix, delimiter, continuation token, `encoding-type=url`), ListObjectVersions (all versions and delete markers, paginated) |
| Versioning | A new version on every PUT. GET, HEAD, DELETE, CopyObject and tagging with `versionId`. Creating and deleting delete markers |
| Multipart | CreateMultipartUpload, UploadPart, UploadPartCopy, CompleteMultipartUpload, AbortMultipartUpload, ListParts, ListMultipartUploads |
| Authentication | SigV4 headers, presigned URLs, aws-chunked uploads (`STREAMING-AWS4-HMAC-SHA256-PAYLOAD`, its `-TRAILER` variant, `STREAMING-UNSIGNED-PAYLOAD-TRAILER`), temporary credentials (`X-Amz-Security-Token`) |
| STS | AssumeRole, AssumeRoleWithWebIdentity (OpenID Connect) |
| Authorization | IAM policies and bucket policies, evaluated per action name (`s3:GetObject` and so on), Get/Put/DeleteBucketPolicy, GetBucketPolicyStatus |
| Object Lock | CreateBucket (`x-amz-bucket-object-lock-enabled`), Get/PutObjectLockConfiguration, Get/PutObjectRetention, Get/PutObjectLegalHold, GOVERNANCE and COMPLIANCE, the bypass permission (`s3:BypassGovernanceRetention`) |
| Server-side encryption | SSE-S3, SSE-KMS, SSE-C (Put, Get, Head, Copy, multipart, ranges), Get/Put/DeleteBucketEncryption |
| Replication | Get/Put/DeleteBucketReplication (one-way, asynchronous, to another S3 server), `x-amz-replication-status` |
| Lifecycle | Get/Put/DeleteBucketLifecycleConfiguration (Expiration, NoncurrentVersionExpiration, AbortIncompleteMultipartUpload; filters by prefix, tags and size) |
| CORS | Get/Put/DeleteBucketCors, preflight requests and response headers according to the rules |
| Notifications | Get/PutBucketNotificationConfiguration (Queue, Topic and CloudFunction forms, prefix and suffix filters) |
| Data integrity | Content-MD5, `x-amz-content-sha256`, checksums (CRC32, CRC32C, CRC64NVME, SHA1, SHA256) as headers or trailers. Without a client checksum, CRC64NVME is computed, as on S3 |
| Conditional writes | `If-None-Match: *`, `If-Match` |
| Addressing | Path-style. Virtual-host style (`bucket.domain`) when `PINION_DOMAIN` is set |

## Unsupported operations

Unsupported operations return a `NotImplemented` error that names the reason and the alternative.

| Item | Status | Alternative |
|---|---|---|
| Setting ACLs (PutBucketAcl, PutObjectAcl, canned ACLs other than `private`) | Not planned | Use bucket policies and IAM policies. GetBucketAcl and GetObjectAcl return an owner-only ACL |
| Signature Version 2 | Not planned (accepted only for POST Object policies) | Use SigV4 |
| Bucket access logging (PutBucketLogging) | Not planned | The audit log is exported with OpenTelemetry (OTLP) |
| Storage class transitions (lifecycle Transition) | To `COLD` only | A cold tier of pools (HDDs) in the same deployment; other classes and `NoncurrentVersionTransition` are refused. See [SSDs and HDDs](/distributed/#ssds-and-hdds-the-cold-tier) |
| Static website configuration (PutBucketWebsite) | Not supported | |
| GetObjectAttributes, BitTorrent | Not supported | Use HeadObject |
| MFA Delete | Not supported | Use Object Lock |
| MinIO's admin API (`mc admin`) | Not supported | Use `pinion admin` and Pinion's admin API (`/pinion/admin/v1`) |

## MinIO compatibility

### Environment variables

`PINION_*` are the primary names. The MinIO names are accepted with the same meaning.

| MinIO name | Pinion name | Notes |
|---|---|---|
| `MINIO_ROOT_USER` / `MINIO_ROOT_PASSWORD` | `PINION_ROOT_USER` / `PINION_ROOT_PASSWORD` | The older `MINIO_ACCESS_KEY` / `MINIO_SECRET_KEY` are accepted too |
| `MINIO_ROOT_PASSWORD_OLD` | `PINION_ROOT_PASSWORD_OLD` | The previous root password, set once after a change |
| `MINIO_VOLUMES` | `PINION_VOLUMES` | Same `{1...N}` expansion |
| `MINIO_ADDRESS` | `PINION_ADDRESS` | Default `:9000` |
| `MINIO_CONSOLE_ADDRESS` | `PINION_CONSOLE_ADDRESS` | Default `:9001`; `off` disables it |
| `MINIO_BROWSER` | `PINION_BROWSER` | `off` disables the web console |
| `MINIO_REGION`, `MINIO_SITE_REGION` | `PINION_REGION` | Default `us-east-1` |
| `MINIO_DOMAIN` | `PINION_DOMAIN` | Domains for virtual-host style |
| `MINIO_CERTS_DIR` | `PINION_CERTS_DIR` | Same layout: `public.crt`, `private.key`, `CAs/` |
| `MINIO_STORAGE_CLASS_STANDARD` | `PINION_STORAGE_CLASS_STANDARD` | Parity `EC:N` |
| `MINIO_KMS_SECRET_KEY` | `PINION_KMS_SECRET_KEY` | Same `name:base64-of-32-bytes` format |
| `MINIO_PROMETHEUS_AUTH_TYPE` | `PINION_PROMETHEUS_AUTH_TYPE` | `public` disables authentication |
| `MINIO_NOTIFY_WEBHOOK_*` | `PINION_NOTIFY_WEBHOOK_*` | `ENABLE`, `ENDPOINT`, `AUTH_TOKEN` |
| `MINIO_NOTIFY_KAFKA_*` | `PINION_NOTIFY_KAFKA_*` | `ENABLE`, `BROKERS`, `TOPIC`, `SASL`, `SASL_USERNAME`, `SASL_PASSWORD`, `SASL_MECHANISM`, `TLS`, `TLS_SKIP_VERIFY` |
| `MINIO_NOTIFY_NATS_*` | `PINION_NOTIFY_NATS_*` | `ENABLE`, `ADDRESS`, `SUBJECT`, `USERNAME`, `PASSWORD`, `TOKEN`, `TLS`, `TLS_SKIP_VERIFY`, `JETSTREAM` |
| `MINIO_NOTIFY_ELASTICSEARCH_*` | `PINION_NOTIFY_ELASTICSEARCH_*` | `ENABLE`, `URL`, `INDEX`, `FORMAT`, `USERNAME`, `PASSWORD` (also OpenSearch) |
| `MINIO_NOTIFY_REDIS_*` | `PINION_NOTIFY_REDIS_*` | `ENABLE`, `ADDRESS`, `KEY`, `FORMAT`, `USER`, `PASSWORD` |
| `MINIO_NOTIFY_POSTGRES_*` | `PINION_NOTIFY_POSTGRES_*` | `ENABLE`, `CONNECTION_STRING`, `TABLE`, `FORMAT` |
| `MINIO_NOTIFY_MQTT_*` | `PINION_NOTIFY_MQTT_*` | `ENABLE`, `BROKER`, `TOPIC`, `QOS`, `USERNAME`, `PASSWORD`, `KEEP_ALIVE_INTERVAL` |
| `MINIO_NOTIFY_AMQP_*` | `PINION_NOTIFY_AMQP_*` | `ENABLE`, `URL`, `EXCHANGE`, `EXCHANGE_TYPE`, `ROUTING_KEY`, `MANDATORY`, `DURABLE`, `AUTO_DELETED`, `INTERNAL`, `NO_WAIT`, `DELIVERY_MODE`, `PUBLISHER_CONFIRMS` |
| `MINIO_IDENTITY_OPENID_*` | `PINION_IDENTITY_OPENID_*` | `CONFIG_URL`, `CLIENT_ID`, `CLIENT_SECRET`, `CLAIM_NAME`, `ROLE_POLICY`, `SCOPES`, `REDIRECT_URI` |
| `MC_HOST_<alias>` | `PINION_HOST_<alias>` | CLI aliases as `http(s)://ACCESS_KEY:SECRET_KEY@host:port` |

Every variable is listed in the [environment variable reference](/reference/environment/).

### Command line

| MinIO | Pinion | Notes |
|---|---|---|
| `minio server /data` | `pinion server /data` | The Docker image also runs as `docker run ... server /data` |
| `minio server /data --console-address :9001` | Works as is | |
| `minio server /data{1...4}` | Works as is | Stored with Reed–Solomon erasure coding |
| `minio server http://node{1...4}/data{1...4}` | Works as is | Give every node the same list in the same order |
| `--certs-dir`, `-S` | Works as is | |

### Health checks and metrics

| Purpose | MinIO path | Pinion path |
|---|---|---|
| Liveness | `/minio/health/live` | `/pinion/health/live` |
| Readiness | `/minio/health/ready` | `/pinion/health/ready` |
| Cluster | `/minio/health/cluster`, `/minio/health/cluster/read` | |
| Prometheus metrics | `/minio/v2/metrics/cluster`, `/minio/v2/metrics/node`, `/minio/v2/metrics/bucket` | `/pinion/metrics` |

For existing dashboards, metrics are also exported under MinIO's names (`minio_s3_requests_total` and others). By default the metrics endpoints require SigV4 (root or the `admin:Prometheus` permission). `PINION_PROMETHEUS_TOKEN` switches to a bearer token, and `PINION_PROMETHEUS_AUTH_TYPE=public` disables authentication.

### Other compatible behaviour

- **Built-in policies**: `readwrite`, `readonly`, `writeonly`, `consoleAdmin` and `diagnostics` have MinIO's names.
- **ARNs**: notification and replication ARNs are `arn:pinion:...`, and MinIO's `arn:minio:sqs::...` and `arn:minio:replication::...` are accepted.
- **Notification format**: S3's `Records[]` shape, with MinIO's leading `EventName` and `Key` fields.
- **CLI**: the `pinion` CLI reads `MC_HOST_<alias>`. Commands such as `mb`, `ls`, `cp` and `rm` follow mc's style.

## Behaviour differences

Differences to know about when coming from MinIO:

- **On-disk format**: Pinion's on-disk format differs from MinIO's `xl.meta`. A MinIO drive cannot be used as a Pinion data directory as it is. Instead, the drives of a stopped MinIO can be imported with `pinion migrate import` or served in place with `pinion server --minio-takeover` ([Migrate from MinIO](/migration/)). Pinion reads MinIO's `xl-single` and `xl` layouts with xl.meta 1.3.
- **ACLs**: ACLs other than `private` cannot be set. AWS also disables ACLs on new buckets (the Object Ownership default). Use bucket policies for public or shared access.
- **Signature Version 2**: not accepted; AWS has not accepted it since 2019 either. Only POST Object policies may be signed with V2, for existing form-building libraries.
- **Transition**: a lifecycle Transition moves keys to `COLD`, the pools of the cold tier (HDDs) in the same deployment, with all their versions; GET and HEAD then answer `x-amz-storage-class: COLD`. Other storage classes, cloud tiers and `NoncurrentVersionTransition` are not supported.
- **`mc admin`**: MinIO's admin API is not supported. Manage users, policies, healing and so on with `pinion admin`. (`mc`'s S3 operations should work, as Pinion is tested with minio-go, but they are not checked in CI.)
- **Pools**: adding a pool (`minio server /data{1...4} /data{5...8}`) and decommissioning one (`pinion admin pool decommission`) work on a single server; rebalancing between pools is not available, and a distributed deployment cannot get a second pool yet ([Distributed deployments](/distributed/#grow-with-pools)).
- **Replication**: one-way, asynchronous bucket replication only. MinIO's site replication and active-active (two-way) replication are not available.
- **STS and identity**: AssumeRole and AssumeRoleWithWebIdentity are supported. LDAP and AssumeRoleWithClientGrants are not.
- **Web console**: it opens on the same `:9001`, but it is Pinion's own console and looks different from MinIO's.
- **MinIO-only features**: settings such as ILM tiers or MinIO's KES are not read. Bucket quotas are supported (`pinion quota`, see [Operations](/operations/#bucket-quotas)), but quotas set on MinIO are not carried over yet. External key managers are connected through `kms/v1` plugins.

## ceph/s3-tests results

S3 compatibility is measured with the Ceph project's [s3-tests](https://github.com/ceph/s3-tests) (`s3tests/functional/test_s3.py`).

### Results (v1.0.0-rc.1, 2026-11-29)

| Item | Count |
|---|---|
| Tests run | 593 (plus 2 skipped and 243 excluded by marker) |
| **Passed** | **423 (71.3%)** |
| Failed | 170 |
| Pass rate without the features that are not planned (ACLs, Signature V2, access logging) | **80.9%** (423 / 523) |

These tests are excluded:

- tests that AWS itself fails (`fails_on_aws`);
- tests of features Pinion does not have: immediate lifecycle expiration runs (`lifecycle_expiration`) and transitions (`lifecycle_transition`), cloud transitions (`cloud_transition`), and RGW-specific SSE-S3 (`sse_s3_rgw`).

### Failures by area

| Area | Count | Details |
|---|---|---|
| ACL | 63 | `PutBucketAcl`, `PutObjectAcl`, canned ACLs, owner display names |
| SSE and KMS | 37 | Mostly combinations with bucket policies and ACLs, SSE-KMS without a key ID, differences in checking SSE headers on reads |
| Bucket policy conditions | 23 | ACL-related condition keys (`s3:x-amz-acl`, `s3:x-amz-grant-*`), `NotPrincipal`, some operators |
| Other | 14 | Encoding of non-ASCII metadata, details of `encoding-type`, the choice between `BucketAlreadyOwnedByYou` and `BucketAlreadyExists` (which differs by AWS region), and similar |
| Versioning, multipart, lifecycle | 11 | Tests that rely on ACLs or access logging, and different error codes |
| Checksums | 9 | Some composite checksum forms |
| Signature V2 and access logging | 7 | Not planned |
| POST Object | 6 | Anonymous uploads (they rely on a bucket ACL that allows writes) |

The reasons for the features that are not planned:

| Item | Reason and alternative |
|---|---|
| ACLs (grants other than `private`, owner display names) | AWS disables ACLs on new buckets too. Control access with bucket policies and IAM policies |
| Signature Version 2 | Not accepted by AWS since 2019 |
| Bucket access logging (`PutBucketLogging`) | The audit log is exported with OpenTelemetry (OTLP) |
| RGW-specific behaviour (tenants, RGW's own headers and errors) | Extensions of Ceph RGW that are not part of S3 |

Under consideration: the ACL-related condition keys of bucket policies, finer validation of policy documents, and the error codes on which AWS and RGW differ.

### Reproduce the results

The suite runs in Docker. Run it from the repository root on Linux or macOS with Docker available.

1. Run the script. It builds a Pinion image from your checkout, creates the test users and KMS keys, fetches the latest s3-tests and runs it.

   ```sh
   scripts/s3-tests.sh
   ```

2. To use an existing image, set `PINION_IMAGE`. `OUT` changes where the results go.

   ```sh
   PINION_IMAGE=ghcr.io/paps-jp/pinion:{{version}} OUT=/tmp/s3t scripts/s3-tests.sh
   ```

3. Read the results. By default `s3-tests-results/` receives `results.xml` (JUnit format) and `pytest.log` (the pytest output). The script prints pytest's summary line at the end.

> [!NOTE]
> s3-tests exercises SSE-C over plain HTTP, so the test server runs with `PINION_SSEC_INSECURE=1`. In production, SSE-C requires HTTPS. The script fetches the latest s3-tests, so the counts may change with the date of the run.

## Tested clients and SDKs

| Client | Version | What is tested |
|---|---|---|
| AWS SDK for Go v2 | `aws-sdk-go-v2` v1.48.2, `service/s3` v1.116.2 | Basic operations, every checksum algorithm, multipart, UploadPartCopy, listing pagination, presigned URLs, authentication errors, trailing checksums over TLS, tagging, versioning, Object Lock, SSE, STS, IAM, lifecycle, notifications, replication (integration tests in `internal/s3`) |
| minio-go | v7.4.1 | Basic operations, versioning, Object Lock, SSE, STS temporary credentials, erasure-coded layouts (`internal/s3`), the Testcontainers module (`testcontainers/go`) |
| AWS CLI | The version on the CI runner | `aws s3 cp` and `aws s3 ls` against Pinion started from the Docker image and the GitHub Action |
| boto3 | The version ceph/s3-tests uses | ceph/s3-tests (results above) |

CI runs the `internal/s3` integration tests on Linux, Windows and macOS (one drive), and on Linux also on 4-drive and 8-drive layouts and on a MinIO takeover (`--minio-takeover`). Other S3 clients (rclone, the AWS SDKs for other languages, `mc` and so on) should work with path-style addressing but are not checked in CI. Connection examples are in [Use from clients](/client/).

## Related

- [Migrate from MinIO](/migration/): S3 copy, import from drives, in-place takeover
- [Use from clients](/client/): connecting from the AWS CLI, boto3, Go and JavaScript
- [Identity and access](/iam/): bucket policies and IAM policies
- [Encryption](/encryption/): SSE-S3, SSE-KMS, SSE-C
- [Environment variables](/reference/environment/): mapping to the MinIO names
- [Error codes](/reference/errors/)
- [docs/compat.md](https://github.com/paps-jp/pinion/blob/main/docs/compat.md): the source of the s3-tests results
