---
title: Replication
description: Copy new object versions asynchronously and one way to a bucket on another S3 server (Pinion, MinIO, AWS S3 and others), so that losing a site does not lose your data.
---

Replication automatically copies the versions newly written to a bucket into a bucket on another server. If a server or a whole site is lost, a copy remains elsewhere. Pinion's replication is asynchronous and one-way: writes complete immediately and the copies are sent in the background. The destination can be any server that speaks the S3 API, such as another Pinion, MinIO, AWS S3 or Cloudflare R2.

## Set up backups in the Console

Between two Pinion servers, the Console sets up replication for you. You don't create users, keys or buckets by hand. There are two ways:

- **Draw a wire on Topology.** For servers on the same LAN, or any server whose address you know. The other server's administrator approves after comparing a number.
- **A receiving code.** For a server you can't reach that way. See [With a receiving code](#with-a-receiving-code).

### Draw a wire on Topology

1. On the server whose buckets are backed up, open **Topology**. This server is in the middle. The Pinion servers on the same network are around it, in dashed boxes.
   - A server on another network is not found. Press **Add a server** and enter its address, such as `10.10.60.16:9000`.
2. Drag from **This server** to the other server. With a keyboard or a touch screen, select the other server and press **Send backups here**.
3. Choose:
   - The buckets to send. All are chosen at first.
   - **Also send buckets created later**.
   - **Also apply deletions to the backup** (off at first).
4. Press **Link**. A six-digit number such as `482 913` appears.
5. The other server's Console shows the request at the top of **Topology**, and a count next to **Topology** in the side bar. Its administrator presses **Review**. If the number is the same, they press **Approve**. If it differs, they press **Decline**.
6. The wire turns solid and the backup starts. You may close the dialog while you wait: this server keeps waiting for up to 10 minutes.

Select the other server's box to see each bucket: up to date, copying, or the reason it cannot send. From there you can add buckets, stop the backup, or open the other server's Console.

The CLI does the same:

```sh
pinion backup nearby local                               # the Pinion servers on this network
pinion backup connect local 10.10.60.16:9000 --future    # shows the number and waits
pinion backup requests nas                               # on the receiving server
pinion backup approve nas 0dcb4d0c2a3b
```

Notes:

- **The number.** Both servers make a one-time key pair and agree on a secret. The number is derived from that secret, the two public keys and the receiving server's certificate fingerprint. If someone on the network stood in between, each side would agree with them instead, and the numbers would differ. That is why the number must be compared before approving.
- **Finding servers.** The Topology page asks on UDP port 9079 (broadcast and multicast 239.255.80.73). Every Pinion server answers with its name, version, the ports of its S3 API and Console, and the number of its servers. It answers nothing secret. To stop answering, set `PINION_LAN_DISCOVERY=off`. A server that does not answer can still be added by its address.
- **Limits.** A server keeps at most 8 waiting requests, and one per address. A request expires after 10 minutes. After you decline a request, the same address can't ask again for a minute.
- **Direction.** You draw a wire from this server only. To have another server send its backups here, open that server's Console (**Open its Console** on the map) and draw the wire there.

### With a receiving code

1. On the server that keeps the backups, open **Protection** and press **Receive backups**. It shows a receiving code such as `K7QM-2XRD-9FPA-HT3W` and this server's address. The code works once, within 15 minutes.
2. On the server whose buckets are backed up, open **Protection** and press **Set up a backup**. Enter the code. You can also paste the line that **Copy all** copied: it holds the address too.
   - On the same LAN the code alone finds the other server. Otherwise you are asked for its address.
3. Check the destination's name and version. Then choose:
   - The buckets to send. All are chosen at first.
   - **Also send buckets created later** (on at first).
   - **Also apply deletions to the backup** (off at first).
4. Press **Start**.

Then everything runs by itself:

- The receiving server creates:
  - A user for this link only, with a policy that can write only to its buckets.
  - A versioned receiving bucket for each bucket sent. It has the same name, or `NAME-SOURCE` if the name is taken.
- The sending server:
  - Registers one destination per bucket, pinned to the receiving server's certificate.
  - Enables versioning on the bucket.
  - Adds a replication rule and sends the objects already there.

Both Consoles show the progress. The sending side shows copying, up to date, or the reason it cannot send. The receiving side shows the sender, its buckets and when something last arrived.

To stop:

- On the sending side, **Stop** removes the rules and tells the receiving server. The backups already sent stay.
- On the receiving side, **Stop receiving** disables the link's keys. The data received stays.

The CLI does the same:

```sh
pinion backup receive nas     # on the receiving server: shows the code
pinion backup pair local K7QM-2XRD-9FPA-HT3W --address http://10.10.50.8:9000 --future
pinion backup status local
```

Notes:

- **Both servers need this version or later.** Older servers don't answer the code.
- **Ports.** The sending server must reach the receiving server's S3 port (9000 by default). To find it on the LAN without an address, the sending server asks on UDP port 9079 (broadcast and multicast 239.255.80.73). The receiving server answers for its code while the code is valid, even with `PINION_LAN_DISCOVERY=off`. If a firewall blocks UDP 9079, enter the address.
- **The code and the keys.** The keys and the certificate fingerprint are exchanged encrypted with a key derived from the code. So they can't be read even over plain HTTP. Over HTTPS with a self-signed certificate you don't need to set up a CA: the sending server pins the certificate it was shown.
- **Deletions are not sent by default.** An object deleted on the sending server stays in the backup. This guards against mistakes and ransomware. Turn on **Also apply deletions to the backup** only if the backup must mirror the source.
- **Space.** Versioning keeps the earlier version when an object is overwritten or deleted, on both servers. Leave room for it. Old versions are not removed automatically.
- To send to MinIO, AWS S3 or other servers, use the manual setup below.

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

The example replicates `local/prod` to `dr/prod-copy` on a Pinion server at another site. The Console does the same: register the destination on the Protection page and add it in the bucket's Settings tab (see [Console](/console/#bucket-settings)).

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
pinion replicate resync local/prod --status pending,failed    # only what replication marked and did not send
pinion replicate resync local/prod --prefix photos/ --since 72h
pinion replicate resync local/prod --stop   # stop the running resync
```

| Option | Meaning |
|---|---|
| `--all` | Also sends versions that are `COMPLETED` |
| `--status LIST` | Sends only versions with one of these statuses: `none` (no status: written before the rule), `pending`, `failed`, `completed`. Cannot be combined with `--all` |
| `--prefix P` | Only keys that start with `P` |
| `--since TIME` | Only versions last modified at or after `TIME`: an RFC 3339 time, a date (`2026-01-31`) or how long ago (`72h`) |
| `--stop` | Stops the running resync of the bucket. What it queued stays queued |

Only the latest version of each matching key is sent; older versions are not. Use `--all` after data was lost on the destination or the destination was rebuilt. Versions that arrived from another server (status `REPLICA`) are never sent.

A resync runs on the server, one per bucket.

- **Short or long**: the command waits a few seconds. A short resync answers with the number of versions it queued. A long one keeps running in the background, and `pinion replicate status` shows how far it is.
- **Restart**: it walks the keys in order and remembers the last key it finished, so a restarted server continues there.
- **Queue**: it keeps the queue short (at most 50,000 versions, or half of `PINION_REPLICATION_QUEUE_LIMIT` if that is less) and waits for the senders. The versions written meanwhile are still queued.
- **Twice**: a version that is queued twice is sent once.

On a server started with `--minio-takeover`, a resync looks only at the objects Pinion holds: those written or changed since the takeover, and those already converted (`pinion admin convert`). The objects still served from the MinIO drives are not sent.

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

`pinion replicate status` shows, per destination, the number of queued versions (`QUEUED`), versions sent (`COMPLETED`), failed attempts (`FAILED`) and the age of the oldest queued version (`LAG`). The last error, if any, is shown on a `last error:` line. When versions are set aside after a failure, a line gives their number (`retrying` in JSON). The last resync of each bucket has a line of its own: its state (`running`, `finished`, `stopped` or `failed`), the keys looked at and the versions queued. `--output json` gives the same data (the destination's secret key is never shown).

The same values are exported as Prometheus metrics (`/pinion/metrics`), with the target ID in the `target` label.

| Metric | Type | Meaning |
|---|---|---|
| `pinion_replication_queued` | gauge | Versions waiting to be replicated |
| `pinion_replication_lag_seconds` | gauge | Age of the oldest queued version (seconds) |
| `pinion_replication_completed_total` | counter | Versions replicated |
| `pinion_replication_failed_total` | counter | Failed attempts |
| `pinion_replication_retrying` | gauge | Queued versions set aside after a failure |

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

With `--delete-markers`, the delete marker created by a delete without a version on the source is sent to the destination as a delete. Without it, objects deleted on the source stay on the destination. This applies both to single DeleteObject requests (such as `aws s3api delete-object`) and to DeleteObjects, which deletes many keys in one request (used by `pinion rm` and `aws s3 rm --recursive`).

Deletes with a `versionId` (permanent deletes of a version) and deletes made by lifecycle rules or the trash are not replicated. The destination keeps a record of data removed on the source. To clean up old data on the destination too, set up the trash or lifecycle rules on the destination bucket.

## Destination credentials

`pinion replicate add` passes the destination URL, access key and secret key (and the CA) registered in the alias to the source server. The server stores them encrypted with a key derived from the root credentials (on a single server in `.pinion.sys/config/replication.json` on each drive; in a cluster in the metadata replicated with Raft). The secret key never appears in the output of `pinion replicate status` or other commands.

When the destination key changes, update the alias with `pinion alias set`, then run `pinion replicate add` again with the same `--id`. A target with the same ID is replaced.

When the root password is changed, start the server once with the old one in `PINION_ROOT_PASSWORD_OLD` (see [IAM](/iam/)); the stored destination credentials are encrypted again with the new password, like the IAM data.

To replicate to an AWS S3 bucket outside `us-east-1`, register the destination alias with its region, such as `pinion alias set aws https://s3.ap-northeast-1.amazonaws.com AK SK --region ap-northeast-1`, before running `replicate add`. Without it, requests are signed for `us-east-1`.

## Queue and retries

- The queue is stored as files in `.pinion.sys/replication/` in the data directory (the first drive on multi-drive servers) of the server that received the write. After a restart, sending resumes where it stopped.
- Each destination has 16 senders (`PINION_REPLICATION_WORKERS`), each with an ordered queue. Versions of the same key always use the same sender and are sent in the order they were written.
- A failed version is set aside and retried with a delay starting at 1 second and doubling up to 5 minutes, until it succeeds. There is no limit on the number of attempts. Meanwhile the sender goes on with the versions of other keys. Later versions of the same key wait behind the failed one.
- When 5 new versions in a row fail, a sender takes the destination for unreachable. It then tries one version at a time, with the same growing delay, and sends normally again after the first success. The rest of its queue stays `PENDING` and is not tried.
- A sender sets aside at most 1,000 versions. With that many it only retries them until one succeeds.
- A task is dropped when its target is removed, or when the source version is gone before it is sent.

While a destination is down, the versions written in the meantime pile up in the queue, up to `PINION_REPLICATION_QUEUE_LIMIT` (1,000,000 per destination). Beyond it new versions stay `PENDING` without a queue entry. Send them with `pinion replicate resync ALIAS/BUCKET --status pending` once the destination is back. Watch the free disk space and `pinion_replication_queued`.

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
| `a resync of bucket ... is already running` | A bucket has one resync at a time. Follow it with `pinion replicate status`, or stop it with `pinion replicate resync ALIAS/BUCKET --stop` |
| A few versions stay `FAILED` while everything else is sent | The destination refuses those objects. See the `last error:` line of `pinion replicate status`. They are retried every 5 minutes and do not hold back other keys |
| Deletes do not reach the destination | Check that `--delete-markers` was given. Deletes with a `versionId` are never replicated |
| `No replication targets.` is shown and replication stopped | The root password may have been changed without `PINION_ROOT_PASSWORD_OLD`. Start once with the old password in it |

## Related

- [Protect data](/data-protection/): the trash, point-in-time restore and protection levels.
- [Object Lock](/object-lock/): make the copies on the destination impossible to delete.
- [Encryption](/encryption/): replication of encrypted objects.
- [Operations](/operations/): TLS and metrics.
- [Migration](/migration/): for a one-off bulk copy, use `pinion migrate`.
- [CLI reference](/reference/cli/)
