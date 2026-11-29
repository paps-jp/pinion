---
title: Replication
description: Copy new object versions asynchronously and one way to a bucket on another S3 server (Pinion, MinIO, AWS S3 and others), so that losing a site does not lose your data.
---

Replication automatically copies the versions newly written to a bucket into a bucket on another server. If a server or a whole site is lost, a copy remains elsewhere. Pinion's replication is asynchronous and one-way: writes complete immediately and the copies are sent in the background. The destination can be any server that speaks the S3 API, such as another Pinion, MinIO, AWS S3 or Cloudflare R2.

## How it works

1. When a version matching a replication rule is written, its replication status (`x-amz-replication-status`) becomes `PENDING` and it is put on a queue on disk.
2. A worker per destination takes it from the queue and PUTs it into the destination bucket.
3. On success the status becomes `COMPLETED`. On failure it becomes `FAILED`, and the version is retried with growing delays until it succeeds.

| Replicated | Not replicated |
|---|---|
| Newly written versions (PUT, CopyObject, completed multipart uploads) | Objects that existed before the rule was set (send them with `pinion replicate resync`) |
| Content, Content-Type, user metadata, Cache-Control, Content-Disposition, Content-Encoding, Content-Language, Expires, tags | Version IDs (the destination assigns new ones) |
| Delete markers (with `--delete-markers`) | Deletes with a `versionId`, deletes by lifecycle rules and the trash |
| SSE-S3 and SSE-KMS objects (decrypted and sent) | SSE-C objects (the server has no key) |
| | Object Lock retention and legal holds, bucket settings |

## Before you start

- Create the destination bucket first.
- Prepare an access key for the destination. At minimum it needs `s3:GetBucketVersioning` (the connection check when the target is added) and `s3:PutObject` on the destination bucket. Tagged objects also need `s3:PutObjectTagging`, delete marker replication needs `s3:DeleteObject`, and `pinion verify --replica` needs `s3:GetObject`.
- The destination URL must be reachable **from the source server**, not just from the machine running the CLI.
- Connect to the destination over HTTPS. SSE-S3 and SSE-KMS objects are sent decrypted as well.

## Set up replication

The example replicates `local/prod` to `dr/prod-copy` on a Pinion server at another site.

1. Register the destination as an alias.

   ```sh
   pinion alias set dr https://dr.example.com:9000 ACCESS_KEY SECRET_KEY
   ```

   For a self-signed certificate, give its CA with `--ca FILE`. The CA is passed on to the source server too.

2. Add the replication. Versioning is enabled on the source bucket automatically.

   ```sh
   pinion replicate add local/prod --to dr/prod-copy --delete-markers
   ```

   ```text
   New versions of `local/prod` are replicated to dr/prod-copy (target dr-prod-copy).
   Copy what is already there with: pinion replicate resync local/prod
   ```

   Without `--id`, the target ID is `ALIAS-BUCKET` (here `dr-prod-copy`). `--id NAME` sets it (lowercase letters, digits and `-`, up to 63 characters). When the target is added, the source server connects to the destination bucket to check it.

3. Send the objects that are already there.

   ```sh
   pinion replicate resync local/prod
   ```

   ```text
   1 version(s) of `local/prod` queued for replication.
   ```

4. Check the progress.

   ```sh
   pinion replicate status local
   ```

   ```text
   TARGET                 DESTINATION                          QUEUED   COMPLETED  FAILED   LAG
   dr-prod-copy           https://dr.example.com:9000/prod-copy 0        2          0        0s
   ```

5. Compare with the destination.

   ```sh
   pinion verify --replica local/prod
   ```

   ```text
   replica-verify finished: 2 objects checked (ok=2)
   Every checked object matches its replica.
   ```

> [!WARNING]
> If the CLI reaches the source server over plain HTTP, `replicate add` prints the following warning, because the destination credentials cross the network unencrypted. In production, reach the source server over HTTPS too.
>
> ```text
> warning: the source server is reached over plain HTTP; the destination credentials travel unencrypted
> ```

| Option | Meaning |
|---|---|
| `--to ALIAS2/BUCKET2` | The destination: an alias registered with `pinion alias set` (or `PINION_HOST_*`, `MC_HOST_*`) and a bucket (required) |
| `--id NAME` | The target ID; `ALIAS-BUCKET` by default |
| `--prefix P` | Replicates only keys that start with this prefix |
| `--delete-markers` | Replicates delete markers too |

## Replicate existing objects

Rules apply only to versions written after they are set. Send older objects with `pinion replicate resync`.

```sh
pinion replicate resync local/prod          # send latest versions not replicated yet
pinion replicate resync local/prod --all    # send everything again, including what was already replicated
```

Only the latest version of each matching key is sent; older versions are not. Use `--all` after data was lost on the destination or the destination was rebuilt. Versions that arrived from another server (status `REPLICA`) are never sent.

## Check the status

The status of each object is in the `x-amz-replication-status` header of HEAD and GET responses.

| Value | Meaning |
|---|---|
| `PENDING` | Queued, not sent yet |
| `COMPLETED` | Written to the destination |
| `FAILED` | Sending failed. It is retried until it succeeds, and then becomes `COMPLETED`. SSE-C objects stay `FAILED` |
| `REPLICA` | A version replicated from another server (when the destination is Pinion) |

```sh
aws --endpoint-url https://pinion.example.com:9000 s3api head-object --bucket prod --key report.csv
# "ReplicationStatus": "COMPLETED"
```

`pinion replicate status` shows, per destination, the number of queued versions (`QUEUED`), versions sent (`COMPLETED`), failed attempts (`FAILED`) and the age of the oldest queued version (`LAG`). The last error, if any, is shown on a `last error:` line. `--output json` gives the same data (the destination's secret key is never shown).

The same values are exported as Prometheus metrics (`/pinion/metrics`), with the target ID in the `target` label.

| Metric | Type | Meaning |
|---|---|---|
| `pinion_replication_queued` | gauge | Versions waiting to be replicated |
| `pinion_replication_lag_seconds` | gauge | Age of the oldest queued version (seconds) |
| `pinion_replication_completed_total` | counter | Versions replicated |
| `pinion_replication_failed_total` | counter | Failed attempts |

A `pinion_replication_lag_seconds` that keeps growing means the destination is down or the credentials stopped working. It makes a good alert.

## Filter what is replicated

`--prefix` limits replication to a prefix.

```sh
pinion replicate add local/media --to dr/media-copy --prefix photos/
```

To filter by tags, write the configuration with the S3 PutBucketReplication call. The destination ARN is `arn:pinion:replication::TARGET_ID:BUCKET` (MinIO's `arn:minio:replication::` is accepted too). Register the target with `pinion replicate add` first.

```json
{
  "Role": "arn:aws:iam::000000000000:role/pinion-unused",
  "Rules": [
    {
      "ID": "reports-tagged",
      "Status": "Enabled",
      "Priority": 1,
      "Filter": {"And": {"Prefix": "reports/", "Tags": [{"Key": "replicate", "Value": "yes"}]}},
      "DeleteMarkerReplication": {"Status": "Disabled"},
      "Destination": {"Bucket": "arn:pinion:replication::dr-prod-copy:prod-copy"}
    }
  ]
}
```

```sh
aws --endpoint-url https://pinion.example.com:9000 s3api put-bucket-replication \
  --bucket prod --replication-configuration file://replication.json
pinion replicate ls local/prod
```

`Role` is there because the aws CLI requires it; Pinion does not use it. PutBucketReplication replaces the whole replication configuration of the bucket.

## How deletes are handled

With `--delete-markers`, the delete marker created by a delete without a version on the source is sent to the destination as a delete. Without it, objects deleted on the source stay on the destination.

Deletes with a `versionId` (permanent deletes of a version) and deletes made by lifecycle rules or the trash are not replicated. The destination keeps a record of data removed on the source. To clean up old data on the destination too, set up the trash or lifecycle rules on the destination bucket.

> [!WARNING]
> In this release, delete markers created by DeleteObjects, which deletes many keys in one request (used by `pinion rm` and `aws s3 rm --recursive`), are not replicated, even with `--delete-markers`. Delete markers created by single DeleteObject requests (such as `aws s3api delete-object`) are.

## Destination credentials

`pinion replicate add` passes the destination URL, access key and secret key (and the CA) registered in the alias to the source server. The server stores them encrypted with a key derived from the root credentials (on a single server in `.pinion.sys/config/replication.json` on each drive; in a cluster in the metadata replicated with Raft). The secret key never appears in the output of `pinion replicate status` or other commands.

When the destination key changes, update the alias with `pinion alias set`, then run `pinion replicate add` again with the same `--id`. A target with the same ID is replaced.

> [!CAUTION]
> In this release, changing the root password (even when starting with `PINION_ROOT_PASSWORD_OLD`) makes the stored destination credentials unreadable. The targets disappear and replication stops, and neither `replicate add` nor `replicate target rm` can repair it. Check the impact before changing the root password on a server that replicates.

To replicate to an AWS S3 bucket outside `us-east-1`, add the region to the alias in the CLI configuration file (`~/.pinion/config.json`), such as `"region": "ap-northeast-1"`, before running `replicate add`. Without it, requests are signed for `us-east-1`.

## Queue and retries

- The queue is stored as files in `.pinion.sys/replication/` in the data directory (the first drive on multi-drive servers) of the server that received the write. After a restart, sending resumes where it stopped.
- Each destination has four ordered queues, and versions of the same key are sent in the order they were written.
- A failed version is retried with a delay starting at 1 second and doubling up to 5 minutes, until it succeeds. There is no limit on the number of attempts.
- A task is dropped when its target is removed, or when the source version is gone before it is sent.

While a destination is down, the versions written in the meantime pile up in the queue. Watch the free disk space and `pinion_replication_queued`.

## Protection levels

The trash and replication on every bucket give protection level 3, and Object Lock on every bucket on top gives level 4. Both require drive redundancy (multiple drives, level 1 or higher). On a single-drive server the level stays at 0 even with replication. See [Protect data](/data-protection/#protection-levels).

To protect the copies on the destination from ransomware as well, enable Object Lock with a default retention on the destination bucket, because the source retention is not replicated ([Object Lock](/object-lock/)).

## Stop or remove replication

```sh
pinion replicate ls local/prod              # show the bucket's rules
pinion replicate rm local/prod              # remove the bucket's replication configuration (the target stays registered)
pinion replicate target rm local dr-prod-copy   # remove the target (queued versions are dropped)
```

```text
local/prod  rule to-dr-prod-copy (Enabled) -> target dr-prod-copy bucket prod-copy, delete markers true
Replication of `local/prod` removed (the target stays registered).
Removed replication target dr-prod-copy.
```

`pinion replicate rm` removes every rule of the bucket. `pinion replicate ls local` (without a bucket) is the same as `pinion replicate status local`.

## Limits

- One way only. Changes on the destination do not come back to the source. There is no two-way (active-active) sync and no failback.
- Each object has one destination. When a bucket has several rules, only the rule with the highest priority that matches a key is used, so the same data cannot be sent to two places.
- Only new versions and (when enabled) delete markers are sent. See the "Not replicated" column above.
- Version IDs differ on the destination. To read a specific version there, use the destination's version ID.
- SSE-C objects cannot be replicated.

## Troubleshooting

| Symptom | Cause and fix |
|---|---|
| `--to must be ALIAS/BUCKET of a configured alias` | The `--to` alias is not registered. Register it with `pinion alias set` |
| `cannot reach ... with these credentials` | The source server cannot reach the destination, or the key lacks permissions. Check that the destination bucket exists and that the URL is reachable from the source server |
| `QUEUED` and `LAG` keep growing | The destination is down or the key does not work. Look at the `last error:` line of `pinion replicate status` |
| `pinion verify --replica` reports `missing` | Not sent yet, or the object predates the rule. Run `pinion replicate resync` and check `pinion replicate status` |
| Deletes do not reach the destination | Check that `--delete-markers` was given. Deletes made with DeleteObjects are not replicated in this release |
| `No replication targets.` is shown and replication stopped | The root password may have been changed (see the caution above) |

## Related

- [Protect data](/data-protection/): the trash, point-in-time restore and protection levels.
- [Object Lock](/object-lock/): make the copies on the destination impossible to delete.
- [Encryption](/encryption/): replication of encrypted objects.
- [Operations](/operations/): TLS and metrics.
- [Migration](/migration/): for a one-off bulk copy, use `pinion migrate`.
- [CLI reference](/reference/cli/)
