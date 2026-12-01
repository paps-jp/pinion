# S3 compatibility (ceph/s3-tests)

Pinion's S3 compatibility is measured with the Ceph project's [s3-tests](https://github.com/ceph/s3-tests) (`s3tests/functional/test_s3.py`). To reproduce the results locally, run `scripts/s3-tests.sh` (it uses Docker, and the results go to `s3-tests-results/`).

## Results (v1.0.0-rc.1, 2026-11-29)

| Item | Count |
|---|---|
| Tests run | 593 (plus 2 skipped and 243 excluded by marker) |
| **Passed** | **423 (71.3%)** |
| Failed | 170 |
| Pass rate without the features that are not planned (ACLs, Signature V2, access logging) | **80.9%** (423 / 523) |

The work in P2 raised the count from 270 to 423. The fixes covered the `VersionId` in ListObjectVersions, the `VersionId` in DeleteObjects errors, metadata header names (lowercase), retries of CompleteMultipartUpload, 404 for buckets that do not exist, POST Object, bucket tagging, bucket policy condition keys, the rules for changing Object Lock modes and the precision of retention dates, and several error codes.

- Tests that AWS itself fails (`fails_on_aws`) and tests of features Pinion does not support (immediate lifecycle expiration runs and Transition, cloud transitions, RGW-specific SSE-S3) are excluded.
- To exercise SSE-C over plain HTTP, the test server runs with `PINION_SSEC_INSECURE=1` (in production, HTTPS is required).

## Failures by area

| Area | Count | Details |
|---|---|---|
| ACL | 63 | `PutBucketAcl`, `PutObjectAcl`, canned ACLs, owner display names ("Not planned" below) |
| SSE and KMS | 37 | Mostly combinations with bucket policies and ACLs, SSE-KMS without a key ID, differences in checking SSE headers on reads |
| Bucket policy conditions | 23 | ACL-related condition keys (`s3:x-amz-acl`, `s3:x-amz-grant-*`), `NotPrincipal`, some operators |
| Other | 14 | Encoding of non-ASCII metadata, details of `encoding-type`, the choice between `BucketAlreadyOwnedByYou` and `BucketAlreadyExists` (which differs by AWS region), and similar |
| Checksums | 9 | Some composite checksum forms |
| POST Object | 6 | Anonymous uploads (they rely on a bucket ACL that allows writes) |
| Versioning, multipart, lifecycle | 11 | Tests that rely on ACLs or access logging, and different error codes |
| Signature V2 and access logging | 7 | Not planned |

### Not planned

| Item | Reason and alternative |
|---|---|
| ACLs (grants other than `private`, owner display names) | AWS also disables ACLs on new buckets (the Object Ownership default). Control access with bucket policies and IAM policies |
| Signature Version 2 | Not accepted by AWS since 2019. Only POST Object policies may also be signed with V2, for existing form-building libraries |
| Bucket access logging (`PutBucketLogging`) | The audit log is exported with OpenTelemetry (OTLP) |
| RGW-specific behaviour (tenants, RGW's own headers and errors) | Extensions of Ceph RGW that are not part of S3 |

### Under consideration

- Some bucket policy condition keys (ACL-related) and finer validation of policy documents
- Some differences in error codes (cases where AWS and RGW return different codes and the tests follow RGW)

## Other compatibility checks

- Integration tests with the AWS SDK for Go v2, minio-go and boto3 (`internal/s3`; in CI on 1-, 4- and 8-drive layouts)
- STS (temporary credentials with minio-go and the AWS SDK), SSE (SSE-S3, SSE-KMS, SSE-C), Object Lock, replication (between Pinion servers and to a real MinIO)
- Interoperability of notifications and telemetry with real Kafka 3.9, NATS 2.10 and the OpenTelemetry Collector
