---
title: Migrate from MinIO
description: How to choose between the three ways of moving MinIO data to Pinion (S3 copy, import from stopped drives, in-place takeover), with procedures, verification and a cut-over checklist.
---

Pinion is built so that a system running on MinIO can move with as little downtime as possible. There are three ways to move the data: copy it over the S3 API from a running MinIO, read the drives (data directories) of a stopped MinIO directly and import them, or serve the MinIO data in place from Pinion without copying it. Whichever you choose, MinIO's environment variables, ports and health check URLs keep working, so applications need few or no configuration changes. This page explains how to choose a method, what carries over, the procedure for each method, how to verify the result, and a checklist for the cut-over.

## Choose a method

| | S3 copy | Import from drives | In-place takeover |
|---|---|---|---|
| Commands | `pinion migrate plan` / `run` / `sync` | `pinion migrate import` | `pinion server /data --minio-takeover /minio`, then `pinion admin convert start` |
| Does MinIO stop? | No. Writes stop only during the final delta copy | Yes, before reading | Yes, before switching |
| Source | MinIO or any other S3-compatible server | Drives of a stopped MinIO (`xl-single`, `xl`) | Drives of a stopped MinIO (`xl-single`, `xl`) |
| Free space on the target | As much as the source uses | As much as the source uses | Only what is newly written (the conversion copies a key, then deletes it) |
| Write downtime | During the final `sync` | Until the import finishes | While Pinion is started in MinIO's place |
| Version IDs and dates | New | New | Kept |
| Objects MinIO encrypted or compressed | Copied (SSE-C fails without its key) | Not readable | Not readable |
| Pinion layout | Single server or distributed | Single server or distributed | One data directory only |
| Rollback | Always possible (MinIO is unchanged) | Always possible (the drives are only read) | Until the conversion (`admin convert`) starts |

If you are unsure, decide in this order:

- If MinIO cannot be stopped, or the source is not MinIO, use the **S3 copy**. It is the safest and works with every layout.
- If MinIO will not start, or you want to read at disk speed without the MinIO process, **import from the drives**. Missing drives are tolerated up to the parity count (the redundant data).
- If the target has no room for a full copy, or there are so many objects that copying would take days, use the **in-place takeover**.

> [!TIP]
> Generic S3 copy tools such as rclone also work. They do not have the pre-flight check, the per-object verification, or the transfer of version history, Object Lock and bucket settings. See [Migrate with generic tools](#migrate-with-generic-tools).

## What carries over

| Item | S3 copy and import from drives | In-place takeover |
|---|---|---|
| Buckets | Created with the same names | Taken over with their creation dates |
| Object data | Copied, each object verified | Read in place in MinIO's format |
| Content-Type, `x-amz-meta-*`, Cache-Control, Content-Disposition, Content-Encoding, Content-Language, Expires | Carried over (gzip-encoded objects are copied as they are) | Visible as before |
| Object tags | Carried over | Visible as before |
| Older versions and delete markers | Replayed oldest first with `--versions all`; otherwise only current versions | Visible as before |
| Version IDs | New (order and content are kept) | Unchanged |
| Last-Modified | The time of the copy (S3 does not allow setting it) | Unchanged |
| ETag of multipart uploads | Content is identical, the value may differ | Unchanged |
| Object Lock | The bucket is created with Object Lock and its default retention is copied; unexpired retention and legal holds of objects are carried over | Still in force |
| Bucket policy, bucket tags, lifecycle, CORS, default encryption, versioning status | Copied after the objects; settings the target already has are kept | The settings MinIO stored are taken over |
| Lifecycle ages | Restart from the copy time | Counted from the original dates |
| Event notifications | Not carried over; recreate them with `pinion events add` | The configuration is taken over; configure the targets on Pinion |
| Bucket replication | Not carried over; recreate it with `pinion replicate add` | The configuration is taken over; set up the targets again with `pinion replicate add` |
| IAM (users, groups, policies, service accounts) | Not carried over; recreate them | Users and service accounts (see the note below) |
| Root credentials | Start Pinion with the same `MINIO_ROOT_USER` / `MINIO_ROOT_PASSWORD` | Same |
| MinIO-only settings (bucket quotas, ILM tiers, site replication, KMS keys) | Not carried over | Not carried over |

Encryption and compression depend on the method:

- **S3 copy**: SSE-S3 and SSE-KMS objects are read decrypted by MinIO and copied. To have them encrypted on Pinion, set the bucket default with `pinion encrypt set` before copying (the bucket's default encryption is copied after the objects). SSE-C objects (customer-provided keys) fail, because the key is not available.
- **Import from drives and in-place takeover**: objects that MinIO encrypted or compressed cannot be read. `pinion minio check` counts them. Copy them over the S3 API with MinIO running.

> [!NOTE]
> With the in-place takeover, Pinion tries to import MinIO's IAM users at every start: access key, secret key, enabled or disabled, and the names of the attached policies. A policy name Pinion does not have is dropped and logged as a warning. Service accounts are imported too, with their access key, secret key, parent user, name, embedded policy, expiry and status; one whose embedded policy cannot be read or whose parent is not on Pinion is skipped and logged rather than given broader rights. Groups and the documents of custom policies are not imported. When MinIO keeps its IAM data encrypted with a KMS, those users cannot be read; they are skipped and their names are logged. Check the result with `pinion admin user ls local` and `pinion admin svcacct ls local` and recreate what is missing.

When you recreate IAM entries, you can use the same access keys and secret keys as on MinIO, so applications keep their configuration. The built-in policies `readwrite`, `readonly`, `writeonly`, `consoleAdmin` and `diagnostics` have the same names as on MinIO.

```sh
pinion admin user add local app-backend SAME_SECRET_AS_MINIO --policy readwrite
pinion admin policy create local reports-read ./reports-read.json
pinion admin policy attach local reports-read --user app-backend
```

To create many at once, use `pinion apply -f pinion.yaml local`. See [Identity and access](/iam/).

## Check the MinIO drives first

Before an import or a takeover, run `pinion minio check` to confirm that Pinion can read the drives. It only reads, so MinIO may keep running (objects written meanwhile may then show up as failures).

1. Run it on the MinIO drive paths. Several drives use MinIO's `{1...N}` notation.

   ```sh
   pinion minio check /srv/minio/data
   pinion minio check '/mnt/disk{1...4}/minio' --sample 20000
   ```

2. Read the report.

   ```text
   MinIO deployment 8c4a1251-898b-4428-a4ec-23110542c086: format xl, 1 set(s), 4 drive(s); checked a sample of up to 20000 keys per bucket in 2m3s

   BUCKET                     KEYS   VERSIONS       SIZE    READ OK   INLINE      MPU      SSE    COMPR   FAILED  XL.META
   backups                    1204       3611    35.2GiB       1204      310       96        0        0        0  1.3:1204
   photos                    52311      52311    12.3GiB      20000    40122       12        0        0        0  1.3:52311
     3 keys are below another key (MinIO serves them but does not list them)

   IAM entries kept by MinIO (recreate them on Pinion): users 4, policies 2
   ```

   - `SSE` and `COMPR` count the objects MinIO encrypted or compressed, which Pinion cannot read directly. If they are not 0, copy those objects over the S3 API.
   - `FAILED` counts objects that could not be read or did not match their ETag. Any failure makes the exit code 1.
   - `XL.META` shows the metadata format versions and their counts. Pinion reads `1.3`.
   - "below another key" are keys such as `a/b` stored under an existing key `a`. MinIO does not list them; Pinion migrates them anyway.
   - The IAM line counts the users, policies and other entries MinIO keeps, without reading their names or contents.

| Flag | Default | Meaning |
|---|---|---|
| `--sample N` | `10000` | Reads and checks N keys per bucket, spread over its top-level prefixes |
| `--all` | | Reads and checks every key |
| `--no-read` | | Reads only the metadata, not the data |
| `--buckets a,b` | all | Limits the check to these buckets |
| `--prefix P` | | Limits the check to keys with this prefix |

> [!NOTE]
> Pinion reads MinIO's `xl-single` (one drive) and `xl` (erasure-coded) layouts with xl.meta 1.3. The format was worked out by observing the files MinIO writes from the outside, and other MinIO versions may differ. The older `xl.json` format is not supported. The findings are in [docs/minio-format.md](https://github.com/paps-jp/pinion/blob/main/docs/minio-format.md).

## Method 1: copy over the S3 API

Objects and bucket settings are copied over the S3 API while MinIO keeps running. Each run skips what is already on the target, so you make the first copy with MinIO running and, at the end, copy only the delta and switch.

1. Start the target Pinion. Started on the same machine, it registers the alias `local` automatically.

   ```sh
   MINIO_ROOT_USER=admin MINIO_ROOT_PASSWORD=change-me-please pinion server /data
   ```

2. Register the source MinIO as an alias. mc's `MC_HOST_<alias>` variables also work.

   ```sh
   pinion alias set minio http://minio.example.com:9000 ACCESS_KEY SECRET_KEY
   # or
   export MC_HOST_minio=http://ACCESS_KEY:SECRET_KEY@minio.example.com:9000
   ```

3. Run the pre-flight check. It reports what will and will not be migrated and what needs manual work. It changes nothing.

   ```sh
   pinion migrate plan minio local
   ```

   ```text
   Migration plan: minio (http://minio.example.com:9000, server "MinIO") -> local (http://127.0.0.1:9000, server "Pinion")

   BUCKET                      OBJECTS       SIZE  ON TARGET  NOTES
   backups                        1204    35.2GiB          -  [partial] versioning enabled; [partial] object lock / retention
   photos                        52311    12.3GiB          -  [info] bucket policy; [ok] tags on 12/50 sampled objects
   TOTAL                         53515    47.5GiB

   ...
   Will NOT be migrated:
     - Last-Modified timestamps (they become the copy time; S3 does not allow setting them)
     ...
   Next: pinion migrate run minio local   (resumable; add --dry-run to preview)
   ```

   A `BLOCKERS` section lists buckets or keys that cannot be migrated (for example a key longer than 1024 bytes). Fix them first. While counting, progress goes to stderr every 5 seconds.

4. Prepare the target. Recreate the IAM users and policies and, if needed, the KMS key (`PINION_KMS_SECRET_KEY` or `MINIO_KMS_SECRET_KEY`), the default encryption (`pinion encrypt set`) and the notifications (`pinion events add`).

5. Make the first copy. MinIO may keep running. Add `--versions all` to carry the version history over.

   ```sh
   pinion migrate run minio local --versions all --workers 8
   ```

   ```text
   progress is saved to /home/you/.pinion/migrate/3f1c0a9d2b7e4c51.json: if the run stops, the same command resumes it (--fresh starts over)
   bucket  backups
   config  backups: object lock configuration: copied
   bucket  photos
   config  photos: bucket policy: copied

   buckets 2, copied 56922 (47.5GiB, 56922 verified end to end), skipped 0 (already up to date), removed 0, failed 0, in 41m12.08s
   bucket settings: 2 copied, 0 not copied (see the warnings)
   ```

   If it stops, run the same command again to resume.

6. Right before the switch, stop writes to MinIO and copy only the delta.

   ```sh
   # Current versions only: also delete from the target what was deleted on the source
   pinion migrate sync minio local --remove
   # With version history: replay the new versions and delete markers
   pinion migrate sync minio local --versions all
   ```

7. Verify the result ([Verify the migration](#verify-the-migration)) and point the applications at Pinion.

> [!WARNING]
> `migrate sync --remove` deletes objects from the target that no longer exist on the source. If anything was written only to the target Pinion, preview the deletions with `--dry-run` first. `--remove` cannot be combined with `--versions all`.

### How copies are verified

`migrate run`, `sync` and `import` check every object they copy. A mismatch counts as a failure and is retried automatically up to 3 times.

1. The number of bytes read from the source matches Content-Length.
2. For objects that are neither multipart nor encrypted, the MD5 of the bytes read matches the source ETag.
3. The CRC64NVME of the bytes read from the source matches the CRC64NVME Pinion computes after storing the object (end-to-end check).

An object already on the target is skipped when its size is the same and its ETag is the same or the target copy is newer.

### Flags

| Flag | Commands | Default | Meaning |
|---|---|---|---|
| `--buckets a,b` | all | all | Limits the migration to these buckets. `ALIAS/BUCKET` selects a single bucket |
| `--workers N` | `run`, `sync`, `import` | `4` | Copies in flight per stream (1 to 256) |
| `--parallel N` | `run`, `sync`, `import` | `1` | Splits every bucket by its top-level prefixes and runs up to N of them at once (N × workers copies in flight) |
| `--versions latest\|all` | `run`, `sync`, `import` | `latest` | `all` also replays older versions and delete markers, oldest first |
| `--remove` | `sync` | | Deletes target objects that no longer exist on the source |
| `--dry-run` | `run`, `sync`, `import` | | Shows what would be done and changes nothing |
| `--retry-until-done` | `run`, `sync`, `import` | | Resumes automatically from the saved state after an error |
| `--state FILE` | `run`, `sync`, `import` | under `migrate/` in the config directory | File that records the progress |
| `--no-state` | `run`, `sync`, `import` | | Does not record the progress |
| `--fresh` | `run`, `sync`, `import` | | Ignores the saved progress and starts over |
| `--verbose`, `-v` | `run`, `sync`, `import` | | Prints a line per object |
| `--sample N` | `plan`, `import --plan` | `50` | Objects inspected for tags and encryption |
| `--max-objects N` | `plan`, `import --plan` | `0` (no limit) | Stops counting a bucket after N objects (the counts become lower bounds) |
| `--plan` | `import` | | Runs only the pre-flight check, without importing |
| `--output json` | all | | One JSON line per object |

### Very large migrations

`migrate run`, `sync` and `import` walk the source and target listings side by side in key order, so memory stays almost flat even with hundreds of millions of objects.

- **Run in parallel**: combine parallel prefixes with parallel copies inside each prefix, for example `--parallel 16 --workers 16`.
- **Resume after a stop**: the progress is saved as the last completed key of every prefix. Running the same command again continues from there. A run that finished compares everything again the next time (up-to-date objects are skipped).
- **Resume automatically**: with `--retry-until-done`, a run that stopped because of a failed copy, a lost connection or a failed listing resumes after 10 seconds. The pause doubles up to 5 minutes. It gives up after an hour without any object copied, and at once on errors that waiting cannot fix (`AccessDenied`, `InvalidAccessKeyId`, `SignatureDoesNotMatch` and similar).
- **Shorten the pre-flight check**: `migrate plan` counts every object. A limit such as `--max-objects 1000000` stops counting there.

```sh
pinion migrate plan minio local --max-objects 1000000
pinion migrate run  minio local --parallel 16 --workers 16 --retry-until-done
pinion migrate sync minio local --parallel 16 --workers 16 --remove
```

> [!TIP]
> To survive a crash of the whole process (a power cut or an OS restart), combine this with systemd's `Restart=on-failure` or Docker's `--restart on-failure`. A finished run exits with code 0, so it is not restarted.

## Method 2: import from the drives of a stopped MinIO

Pinion reads the drives of a stopped MinIO directly and writes the objects to the target over the S3 API. The MinIO process is not needed. Internally, Pinion starts a temporary read-only S3 server on a free port of `127.0.0.1` and runs the same engine as `migrate run` against it, so the flags and the verification are the same as in method 1.

1. Check the drives with `pinion minio check` ([Check the MinIO drives first](#check-the-minio-drives-first)).

2. Stop MinIO. Files that change while they are being read fail the ETag check.

3. Start the target Pinion. It may be a single server or a distributed cluster, with as much free space as the source uses.

4. Run the pre-flight check.

   ```sh
   pinion migrate import /srv/minio/data local --plan
   ```

   ```text
   MinIO deployment 8c4a1251-898b-4428-a4ec-23110542c086: 1 erasure set(s), 4 drive(s) opened read-only. Stop MinIO before importing: files that change while they are read fail their ETag check.
   ...
   Next: pinion migrate import /srv/minio/data local --versions all   (resumable; add --dry-run to preview)
   ```

5. Import. Several drives use MinIO's ellipsis notation.

   ```sh
   pinion migrate import /srv/minio/data local --versions all
   pinion migrate import '/mnt/disk{1...4}/minio' local --versions all
   ```

   ```text
   bucket  backups
   config  backups: object lock configuration: copied
   bucket  photos
   config  photos: bucket policy: copied

   buckets 2, copied 56922 (47.5GiB, 56922 verified end to end), skipped 0 (already up to date), removed 0, failed 0, in 18m40.51s
   ```

6. Run the same command once more and check that everything is `skipped`. Then verify as described in [Verify the migration](#verify-the-migration) and switch the applications.

On top of the usual checks, the import:

- recomputes the parity and compares it with the shards (the pieces the data is split into); a single damaged shard is found and repaired before reading;
- checks every object against its ETag, including multipart ETags (the MD5 of the part MD5s).

> [!NOTE]
> The drives are never written. They are opened read-only and the working state goes to a temporary directory, so MinIO can be started again on them after the import. Missing drives are rebuilt from parity up to the parity count. `--remove` is not available with `import`.

## Method 3: take over in place, then convert in the background

Pinion runs on top of the stopped MinIO's data without copying it. Objects MinIO wrote are read in place in MinIO's format. New writes, overwrites and deletes all go to Pinion's data directory. Afterwards, `pinion admin convert` moves the MinIO objects into Pinion's format one key at a time and deletes MinIO's files.

### Behaviour during the takeover

- **Reads**: data, ETags, version IDs, dates, metadata, tags and Object Lock look exactly as they did on MinIO.
- **Writes**: before a MinIO object is changed, all versions of its key are first copied into Pinion's format (copy-up). From then on, Pinion's usual rules (versioning, Object Lock) apply. An overwrite or delete of an unprotected object in an unversioned bucket only records a marker that hides the MinIO copy, without copying it.
- **Listings**: both sides are merged in key order, without collecting all keys in memory.
- **Buckets**: on the first start, MinIO's buckets are taken over with their creation dates and settings (policy, lifecycle, versioning, tags, Object Lock and others).
- **MinIO's files**: none is changed until the conversion starts. The data can be mounted read-only.
- **Lifecycle**: during the takeover the scanner only looks at keys on the Pinion side. Old MinIO versions are expired by Pinion's scanner once they have been converted.
- **Integrity checks**: `pinion verify` checks only the data on the Pinion side. Check the MinIO side with `pinion minio check --all`.

> [!CAUTION]
> Rolling back to MinIO is possible only **until** the conversion is started with `pinion admin convert start`. Once it starts, MinIO's files are deleted as keys are converted, and MinIO can no longer be started on that data. Make sure the applications work well on the takeover before you start the conversion.

### Docker runbook

This example assumes MinIO ran in Docker with its data in `/srv/minio/data`, and switches to Pinion on the same host. Pinion's own data directory is a separate `/srv/pinion`.

**Prepare**

1. With MinIO still running, check its drives by mounting the data read-only and running `pinion minio check`.

   ```sh
   docker run --rm -v /srv/minio/data:/minio:ro ghcr.io/paps-jp/pinion:{{version}} minio check /minio --sample 20000
   ```

   If `SSE` or `COMPR` is not 0, those objects cannot be taken over. Move them later with method 1, or use method 1 instead of the takeover.

2. Prepare an environment file `pinion.env`. Use the same root credentials as MinIO. MinIO's notification variables (`MINIO_NOTIFY_WEBHOOK_*` and others) can be copied as they are.

   ```ini
   MINIO_ROOT_USER=admin
   MINIO_ROOT_PASSWORD=the-same-password-as-minio
   ```

3. Create Pinion's data directory. The Pinion image runs as the unprivileged user UID 65532, which must be able to write it.

   ```sh
   sudo mkdir -p /srv/pinion
   sudo chown 65532:65532 /srv/pinion
   ```

**Switch**

1. Stop MinIO.

   ```sh
   docker stop minio
   ```

2. Start Pinion with the MinIO data mounted **read-only (`:ro`)**. Keep MinIO's ports so that applications need no change.

   ```sh
   docker run -d --name pinion -p 9000:9000 -p 9001:9001 --env-file pinion.env \
     -v /srv/minio/data:/minio:ro -v /srv/pinion:/data \
     ghcr.io/paps-jp/pinion:{{version}} server /data --minio-takeover /minio
   ```

   If MinIO used several drives, mount each of them and pass them with the ellipsis notation (for example `--minio-takeover '/minio{1...4}'`). The environment variable `PINION_MINIO_TAKEOVER` can be used instead of the flag.

3. Check that it started. The startup banner has a line for the MinIO deployment served in place.

   ```sh
   docker logs pinion
   ```

   ```text
     MinIO      : deployment 8c4a1251-898b-4428-a4ec-23110542c086 served in place (read-only; changes go to the data directory)
   ```

4. Check the contents. Inside the container, the alias `local` is registered automatically.

   ```sh
   docker exec pinion pinion ls local
   docker exec pinion pinion ls --versions local/backups
   docker exec pinion pinion admin user ls local
   ```

   Read and write from the applications and confirm that they behave as they did on MinIO. Recreate any IAM users or policies that are missing.

5. Run on the takeover for a while. If something is wrong, `docker stop pinion` followed by `docker start minio` brings MinIO back. Changes made on Pinion in the meantime are not in MinIO.

**Convert (no rollback after this point)**

1. Stop Pinion, mount the MinIO data **writable**, and start Pinion again. The conversion deletes MinIO's files, so UID 65532 must be able to change the contents of `/srv/minio/data`.

   ```sh
   docker rm -f pinion
   sudo chown -R 65532:65532 /srv/minio/data
   docker run -d --name pinion -p 9000:9000 -p 9001:9001 --env-file pinion.env \
     -v /srv/minio/data:/minio -v /srv/pinion:/data \
     ghcr.io/paps-jp/pinion:{{version}} server /data --minio-takeover /minio
   ```

2. Start the conversion. `--rate` limits the keys converted per second and `--workers` sets how many are converted at the same time.

   ```sh
   docker exec pinion pinion admin convert start local --rate 200 --workers 4
   ```

3. Watch the progress.

   ```sh
   docker exec pinion pinion admin convert status local
   ```

   ```text
   Conversion of the MinIO data: running (limit 200 keys/s, 4 workers, now 198 keys/s)
   started 2026-11-30 10:00
     backups              converted 1,204 (35.2GiB), MinIO files removed 1,204, failed 0, done
     photos               converted 20,113 (4.7GiB), MinIO files removed 20,050, failed 0, pass 1 at "2026/07/IMG_0412.jpg"
   ```

   To spare daytime traffic, `pause` it and `start` it again at night; it continues where it stopped.

   ```sh
   docker exec pinion pinion admin convert pause local
   docker exec pinion pinion admin convert start local --rate 500 --workers 8
   ```

4. When every bucket shows `done`, remove `--minio-takeover` and the MinIO mount and start Pinion as a plain server.

   ```sh
   docker rm -f pinion
   docker run -d --name pinion -p 9000:9000 -p 9001:9001 --env-file pinion.env \
     -v /srv/pinion:/data ghcr.io/paps-jp/pinion:{{version}} server /data
   docker exec pinion pinion verify local
   ```

> [!WARNING]
> If Pinion is started without `--minio-takeover` before the conversion has finished, the objects still on the MinIO side disappear from view. Remove the flag only after every bucket is `done`.

### How the conversion works

| Item | Behaviour |
|---|---|
| Copy | All versions of a key are copied with their version IDs, dates, ETags, metadata, tags and Object Lock unchanged |
| Small objects | From v1.0.0-rc.13, a small single-part version is stored inside `meta.json`, as a PUT stores it, so it needs one file instead of two. Large and multipart versions go to data files |
| Deleting MinIO's files | MinIO's files of a converted key are deleted **30 seconds** later, so reads that opened them before the conversion can finish. Keys stored below that key are left alone |
| Resuming | Progress is saved in `.pinion.sys/convert.json` in Pinion's data directory. After a restart the conversion continues where it stopped |
| Finishing | After each pass the bucket is walked again. When nothing is left to convert, the bucket is `done` |
| Free space | When less than 5% of the data directory's file system is free, it waits and shows `waiting: low disk space`. Each key is copied and then deleted, so usage hardly grows |
| Precondition | It does not start while the MinIO data cannot be written (for example mounted `:ro`) |

| Flag | Default | Meaning |
|---|---|---|
| `--rate N` | no limit | Maximum keys converted per second |
| `--workers N` | `4` | Keys converted at the same time (1 to 64) |

> [!NOTE]
> Every `start` sets the options again from its flags. Without `--rate` the limit is removed, so repeat it on every `start` to keep a limit.

## Migrate with generic tools

Pinion speaks S3, so generic copy tools such as rclone or `mc mirror` also work, from any S3-compatible source. With rclone, for example, configure two remotes and use `rclone copy` or `rclone sync`.

```sh
export RCLONE_CONFIG_SRC_TYPE=s3 RCLONE_CONFIG_SRC_PROVIDER=Minio \
  RCLONE_CONFIG_SRC_ENDPOINT=http://minio.example.com:9000 \
  RCLONE_CONFIG_SRC_ACCESS_KEY_ID=ACCESS_KEY RCLONE_CONFIG_SRC_SECRET_ACCESS_KEY=SECRET_KEY
export RCLONE_CONFIG_DST_TYPE=s3 RCLONE_CONFIG_DST_PROVIDER=Other \
  RCLONE_CONFIG_DST_ENDPOINT=http://127.0.0.1:9000 \
  RCLONE_CONFIG_DST_ACCESS_KEY_ID=admin RCLONE_CONFIG_DST_SECRET_ACCESS_KEY=change-me-please
rclone copy src:photos dst:photos
rclone check src:photos dst:photos
```

Keep in mind:

- Only current versions are copied. Older versions, delete markers and Object Lock retention are not.
- Bucket settings (policy, lifecycle, versioning and so on) are not copied. Set them on Pinion first.
- There is no pre-flight check and none of the per-object verification `pinion migrate` does.
- `mc mirror` should work, because Pinion is tested with minio-go (the library `mc` is built on), but it has not been verified for migrations.

## Verify the migration

`pinion migrate` verifies every object it copies. Before the switch, these extra checks give more confidence.

1. **Run again and expect only skips**: run the same `run` (or `import`) again and check for `copied 0`, `failed 0` and everything `skipped`.

   ```text
   buckets 2, copied 0 (0B, 0 verified end to end), skipped 56922 (already up to date), removed 0, failed 0, in 1m2.33s
   ```

2. **Scrub the stored data**: `pinion verify` reads the data stored in Pinion and reports damaged or missing data. It only reads.

   ```sh
   pinion verify local
   ```

   ```text
   verify finished: 56922 objects checked (ok=56922)
   All checked data is intact.
   ```

3. **Keep a record**: with `--output json`, every object is reported as a JSON line (bucket, key, size, verified). Saved to a file, it is a manifest of what was migrated. The last line is the summary.

   ```sh
   pinion migrate run minio local --versions all --output json > migrate-manifest.jsonl
   ```

   ```json
   {"type":"copied","bucket":"photos","key":"2026/07/IMG_0412.jpg","size":2481152,"verified":true}
   {"summary":{"buckets":2,"copied":56922,"skipped":0,"failed":0,"removed":0,"planned":0,"bytes":51002358272,"verified":56922,"configs":2,"configErrors":0,"unverified":0,"durationMs":2472080},"type":"summary"}
   ```

4. **Compare counts and sizes**: run `pinion migrate plan minio local` again; the `ON TARGET` column shows the object count on the target. Compare it with the source.

5. **Check from the applications**: read representative objects from the applications or with `pinion cat` and `pinion stat`, and check their content and metadata.

## Cut-over checklist

**Before**

- Ran `pinion migrate plan` (or `pinion minio check`) and reviewed the `BLOCKERS`, the encrypted or compressed objects and the `Will NOT be migrated` items.
- Created the IAM users, groups, policies and service accounts on Pinion with the same access keys.
- Set the root credentials (`MINIO_ROOT_USER` / `MINIO_ROOT_PASSWORD`) to the same values as MinIO.
- Recreated the notification targets (`MINIO_NOTIFY_*` or `PINION_NOTIFY_*`), the event rules and the replication.
- Placed the TLS certificates in `--certs-dir` with MinIO's layout (`public.crt`, `private.key`, `CAs/`).
- Confirmed that the monitoring URLs for health (`/minio/health/live`, `/minio/health/ready`) and metrics (`/minio/v2/metrics/cluster`) keep working.

**Switch**

- Stopped writes to MinIO.
- Ran the final delta (`migrate sync`); for an import or a takeover, stopped MinIO.
- Checked `failed 0` and the result of `pinion verify`.
- Pointed the applications (DNS, load balancer, environment variables) at Pinion.
- Confirmed that the applications can read and write.

**After**

- Keep the MinIO data for an agreed period in case of a rollback (for a takeover, until the conversion starts).
- Clean up the MinIO data once it is no longer needed.

## Troubleshooting

| Symptom | Cause and fix |
|---|---|
| `FAILED bucket/key: ...` | The object still failed after 3 retries. Fix the cause and run the same command again; only the failed objects are copied. `--retry-until-done` resumes automatically |
| SSE-C objects fail | They cannot be read without their key. Read them with the application that holds the key and write them to Pinion |
| `the target already has a different history for this key` | With `--versions all`, the key has a different history on the target. Delete the key on the target and run again |
| `--remove cannot be combined with --versions all` | With `--versions all`, use `migrate sync --versions all` without `--remove` |
| `not retrying: AccessDenied cannot be fixed by waiting` | Wrong keys or permissions. Check the keys given to `pinion alias set` and the permissions on both sides |
| The import fails the ETag check | MinIO is probably still running. Stop it and run again |
| Encrypted or compressed objects cannot be read by the import or the takeover | Pinion cannot read them directly. Start MinIO and copy them with `pinion migrate run` |
| `a MinIO takeover needs a single Pinion data directory (one drive, not a cluster)` | The takeover works only with a Pinion that has one data directory. To move to a distributed layout, use method 1 or 2 |
| `this Pinion data directory took over MinIO deployment ..., not ...` | This data directory belongs to the takeover of another MinIO deployment. Use a new data directory |
| `ConvertNotStarted: the MinIO data is read-only ...` | Mount the MinIO data writable and make sure the container user (UID 65532) can write it |
| `NoTakeover` | `admin convert` was sent to a server started without `--minio-takeover` |
| The conversion stays at `waiting: low disk space` | Less than 5% of the data directory is free. It resumes by itself once space is freed |
| `failed` grows during the conversion | Check the reasons listed by `admin convert status`. Encrypted or compressed objects cannot be converted and stay on the MinIO side |
| `pinion minio check` exits with code 1 | Some objects could not be read or did not match their ETag. Look at the keys on the `FAILED` lines |

## Related

- [Compatibility](/compat/): S3 API and MinIO compatibility
- [Identity and access](/iam/): recreating IAM users and policies
- [Encryption](/encryption/): KMS keys and bucket default encryption
- [Event notifications and hooks](/events/): notification targets
- [Replication](/replication/): replicating to another site
- [Operations](/operations/): TLS, metrics, diagnostics
- [CLI reference](/reference/cli/): every flag of `pinion migrate`, `pinion minio` and `pinion admin convert`
- [Environment variables](/reference/environment/): `PINION_MINIO_TAKEOVER` and the MinIO variable names
- [The original migration guide](https://github.com/paps-jp/pinion/blob/main/docs/migration-from-minio.md)
