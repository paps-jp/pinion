---
title: FAQ
description: Answers to common questions about Pinion, including the license, differences from MinIO, unsupported features, production use, Windows and reporting bugs.
---

These are the questions people ask most often before they start with Pinion. If yours is not here, ask in a [GitHub issue](https://github.com/paps-jp/pinion/issues).

## What is the license? Can I use it commercially?

`MIT OR Apache-2.0`: you may choose either the MIT License or the Apache License 2.0. Commercial use, modification, redistribution and forks are all allowed. See the license texts ([LICENSE-MIT](https://github.com/paps-jp/pinion/blob/main/LICENSE-MIT), [LICENSE-APACHE](https://github.com/paps-jp/pinion/blob/main/LICENSE-APACHE)) for the conditions.

## Who develops Pinion?

Pinion is developed by [PAPS (特定非営利活動法人ぱっぷす)](https://www.paps.jp), a Japanese non-profit organization. It is an independent project, not affiliated with MinIO, Inc. "MinIO" is a trademark of MinIO, Inc.

## Does Pinion use MinIO's code?

No. Pinion is written without reading the source code of the MinIO server or `mc` (a clean-room approach). Its behaviour is based only on AWS's public S3 documentation and on observing clients from the outside. The tests use the Apache-2.0 SDKs (`aws-sdk-go-v2`, `minio-go`).

## Can Pinion replace MinIO as is?

It is built to be a drop-in replacement in many situations:

- It accepts environment variables such as `MINIO_ROOT_USER` and `MINIO_VOLUMES` as they are.
- Startup forms such as `server /data --console-address :9001` and `server /data{1...4}` work unchanged.
- The health check URLs (`/minio/health/live`, `/minio/health/ready`) and the metrics paths are the same.
- The CLI reads `MC_HOST_<alias>`.

On the other hand, the on-disk format is different, and the `mc admin` commands are not supported. See [S3 compatibility](/compat/) and the [environment variable reference](/reference/environment/).

## Can Pinion read a MinIO data directory?

Not directly: Pinion's on-disk format is not compatible with MinIO's (`xl.meta`). To migrate, you can:

- `pinion migrate run`: copy over the S3 API while MinIO keeps running;
- `pinion migrate import`: read the drives of a stopped MinIO deployment directly;
- `pinion server --minio-takeover`: serve the drives of a stopped MinIO deployment in place, writing only the changes to Pinion's data directory. The MinIO files are never modified.

The procedures are in [Migrate from MinIO](/migration/).

## What is not supported?

The main items are:

- ACLs (grants other than `private`); use bucket policies and IAM policies instead.
- Signature Version 2 (except for the policy of HTML form uploads) and SigV4a.
- Storage class transitions (the lifecycle Transition action).
- Bucket access logging (`PutBucketLogging`); the audit log is exported with OpenTelemetry.
- An `mc admin` compatible admin API; use `pinion admin` for administration.

Unsupported operations return a `NotImplemented` error that explains why. The ceph/s3-tests results are in [S3 compatibility](/compat/).

## Is it ready for production?

{{version}} is a release candidate for 1.0. The features are in place, but it is not a final release yet. Before using it in production, test it thoroughly with your own workload and set up backups (replication to another site and `pinion admin backup-config`). Before upgrading, check the release notes for format changes (see [Install](/install/#upgrade)).

## Does it run on Windows?

Yes. Binaries for Windows amd64 and arm64 are released. Running as a Windows service is not supported, so to keep it running, start it with Task Scheduler or similar. See [Install](/install/#windows-notes).

## Where are the data and keys stored?

Without drives on the command line, data goes to `~/.pinion/data` and generated root credentials to `~/.pinion/credentials.json`. CLI aliases are in `~/.pinion/config.json`. IAM users and policies are stored encrypted inside the data directory (`.pinion.sys/`). The full list is in [Install](/install/#where-files-live).

## How do I change the root password?

Start the server once with the new password in `PINION_ROOT_PASSWORD` and the old one in `PINION_ROOT_PASSWORD_OLD`. IAM data, the credentials of replication targets and the approval requests of AI agents are encrypted with a key derived from the root credentials, so the server reads them with the old password and encrypts them again with the new one. After that, `PINION_ROOT_PASSWORD_OLD` is no longer needed. In a distributed setup, use the same values on every node. Changing the root password invalidates every temporary (STS) credential issued so far.

## Ports 9000 or 9001 are already in use

Change the S3 API address with `--address` (`PINION_ADDRESS`) and the Web Console address with `--console-address` (`PINION_CONSOLE_ADDRESS`).

```sh
pinion server --address :9100 --console-address :9101
```

When the Console's default port 9001 is taken, the server starts without the Console and logs a warning.

## I get SignatureDoesNotMatch errors

Most often the client uses virtual-host style (the bucket name in the host name). Switch the client to path-style, or set `PINION_DOMAIN` on the server. The error also appears when a proxy rewrites the Host header or the secret key is wrong. See [Use from clients](/client/) for configuration examples.

## Can a single server survive a disk failure?

Yes, if it has several drives (four or more are recommended): start it like `pinion server /data{1...4}` and Pinion spreads the data with erasure coding, so it stays readable when a drive fails. With only one drive (protection level 0) there is no redundancy, so add replication to another site. See [Distributed setup](/distributed/) and [Protect data](/data-protection/).

## Where do I report bugs?

Open a [GitHub issue](https://github.com/paps-jp/pinion/issues). This information helps to find the cause quickly:

- the output of `pinion version` (version, commit, OS, data format version);
- the setup (number of drives and nodes, Docker or not, TLS or not);
- steps to reproduce, with the expected and the actual result;
- the full error (the S3 error code and the `hint`) and the output of `pinion doctor ALIAS`.

Never put keys, passwords or confidential data in an issue.

## Related

- [Quickstart](/quickstart/)
- [Install](/install/)
- [S3 compatibility](/compat/)
- [Migrate from MinIO](/migration/)
- [Use from clients](/client/)
- [Environment variable reference](/reference/environment/)
