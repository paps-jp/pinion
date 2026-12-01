# Migration guide from MinIO to Pinion

There are two ways to migrate.

- **Copy over the S3 API** (`pinion migrate run` / `sync`): you can move the data while MinIO keeps running. The source is not limited to MinIO; any S3-compatible server works.
- **Read the drives of a stopped MinIO directly** (`pinion migrate import`): reads at disk speed without the MinIO process. Even if some drives are missing, the data is rebuilt from parity and read (see "7. Import directly from the drives" below).

Both check that the content matches for every object copied, and if they stop partway, running them again continues where they left off.

## 1. What carries over

| Item | Result | Notes |
|---|---|---|
| Buckets | ○ | Created on the target with the same names |
| Objects (current versions) | ○ | For each object, checks that the content on the source and the target match (see below) |
| Content-Type, `x-amz-meta-*` | ○ | |
| Cache-Control, Content-Disposition, Content-Encoding, Content-Language, Expires | ○ | Objects stored gzip-encoded are copied as they are, without decompressing them |
| Object tags | ○ | |
| Root credentials | ○ | Start Pinion with the same `MINIO_ROOT_USER` / `MINIO_ROOT_PASSWORD` |
| Endpoint URL, port, health check URLs | ○ | Usable with the same notation |
| Last-Modified | × | Becomes the time of the copy (S3 does not allow changing it) |
| ETag of objects uploaded with multipart | △ | The content is the same, but because the part size changes, the ETag value may change |
| Older versions, delete markers | ○ | With `--versions all`, they are replayed oldest first. Version IDs are assigned anew, but the order and content are carried over. Without it, only the current versions are moved |
| IAM users, groups, policies, service accounts | △ | Not moved automatically (MinIO's admin API is not used). Recreate them on Pinion with `pinion admin user add` and `pinion admin policy create`, or with `pinion apply -f pinion.yaml`. You can give the same access keys and secret keys as on MinIO, so applications keep their configuration. The built-in policies (`readwrite`, `readonly`, `writeonly`, `consoleAdmin`, `diagnostics`) have the same names |
| Bucket policy, bucket tags, lifecycle, CORS | ○ | After the objects are copied, the S3 configuration documents are moved as they are. If the target bucket already has a setting, that one is kept. Lifecycle ages are counted again from the time of the copy |
| Notification configuration | △ | Not moved, because the notification targets exist only on the source. Configure them again with `pinion events add`. Webhook targets can use `MINIO_NOTIFY_WEBHOOK_*` as it is |
| Versioning status | ○ | If the source is Enabled or Suspended, the target is set the same way |
| Object Lock | ○ | A bucket that has it enabled on the source is created on the target with Object Lock enabled, and its default retention is moved too. Per-object retention dates (unexpired ones) and legal holds are also carried over |
| SSE (bucket default encryption) | ○ | The default encryption setting is moved (the target needs a KMS key; `MINIO_KMS_SECRET_KEY` works as it is). The setting is moved after the objects, so if you want the moved objects encrypted, set the default first with `pinion encrypt set`. Data MinIO encrypted is read as plaintext over the S3 API and moved |
| Bucket replication | ○ | One-way, asynchronous replication is supported. Configure it again with `pinion replicate add` (MinIO site replication and two-way replication are planned for P3) |
| OpenID Connect (SSO) and STS | ○ | `MINIO_IDENTITY_OPENID_CONFIG_URL`, `CLIENT_ID`, `CLIENT_SECRET`, `CLAIM_NAME`, `ROLE_POLICY` and `REDIRECT_URI` work as they are. `AssumeRole` and `AssumeRoleWithWebIdentity` are supported (LDAP and `AssumeRoleWithClientGrants` are not). Temporary keys already issued are not moved |
| Web Console | ○ | Pinion's Console opens on the same `:9001` (`--console-address`). The screens differ from MinIO's |
| Encrypted objects | △ | SSE-S3 / SSE-KMS objects are copied decrypted. SSE-C objects fail, because they cannot be read without the key |

## 2. Procedure

```sh
# 0) Register aliases for the endpoints (mc's MC_HOST_* environment variables also work as they are)
pinion alias set minio http://old-minio:9000 ACCESS_KEY SECRET_KEY
pinion server /data &               # The target. On startup the alias "local" is registered automatically

# 1) Pre-flight check: see what can be moved and what will be lost
pinion migrate plan minio local

# 2) First copy (MinIO may keep running; if it stops, running it again continues where it left off)
pinion migrate run minio local --workers 8            # add --versions all to move the version history too

# 3) Switch: stop writes to MinIO and copy only the delta
pinion migrate sync minio local --remove

# 4) Point the applications at Pinion
```

- Every command accepts `--dry-run` to preview without changing anything.
- With `--output json`, each object is reported as JSON. This makes the output easy to handle from CI or AI agents.
- `migrate plan` takes time on buckets with many objects. While counting, it prints the progress (bucket, count, size, elapsed time) to stderr every 5 seconds, and it also prints the count of each bucket once that bucket is counted. The plan itself goes to stdout at the end (with `--output json`, the progress is also written to stderr as JSON lines).
- Giving `ALIAS/BUCKET` migrates a single bucket only. To give several, use `--buckets a,b`.

## 3. How the copied content is verified

`migrate run` and `migrate sync` check the following every time they copy an object.
1. The number of bytes read from the source matches Content-Length.
2. For unencrypted objects created by a normal (not multipart) upload, the MD5 of the bytes read matches the source ETag.
3. The CRC64NVME of the bytes read from the source matches the CRC64NVME Pinion computes after storing the object (end-to-end check).

A mismatch is treated as a failure and retried automatically up to 3 times.

## 4. What is skipped when running again

Objects already on the target are skipped, not copied, when both of the following hold.
- The size is the same.
- The ETag is the same, or the target copy has a newer modification time.

So if a run stops partway, running the same command again continues the copy where it left off.

## 5. Using `mc mirror`

Pinion is tested with minio-go (the library `mc` uses internally). So `mc mirror minio/bucket local/bucket` should also be able to copy. Unlike `pinion migrate`, however, it has no pre-flight check and no verification of the content after the copy.

## 6. Verification status

- Migration between Pinion servers: covered by automated tests (`internal/migrate/migrate_test.go`).
- **Migration from a real MinIO: verified (2026-11-28, an in-house MinIO, single-server layout. The Server header of the responses is `MinIO`)**
  - The pre-flight check (`plan`) correctly detected the following.
    - Bucket policy
    - Lifecycle
    - Versioning enabled (3 older versions, 1 delete marker)
    - An object uploaded with multipart (1 object)
    - Tagged objects
  - `run` copied 5 objects (17MB), and for all 5 it confirmed that the content read from the source matched the content stored in Pinion. They were the following.
    - A 17MB object uploaded with multipart
    - A key containing Japanese characters and spaces
    - An empty object
    - The current version in a bucket with versioning enabled
  - Content-Type, `x-amz-meta-*`, Cache-Control and tags were also carried over as they were.
  - The second `run` skipped everything, and `sync --remove` applied 1 update and 1 deletion.
  - Migration with `mc mirror` has not been verified (`mc` was not available).
- The verification test is in `internal/migrate/minio_e2e_test.go`. It creates just two buckets with random names on the source MinIO and deletes them at the end. Run it in one of the following ways.

```sh
pinion alias set minio http://<minio>:9000 ACCESS_KEY SECRET_KEY   # avoids writing the keys directly in the command
PINION_E2E_MINIO_ALIAS=minio go test -tags e2e -run MinIO -v ./internal/migrate/
```

Or, to pass the endpoint and keys directly in environment variables:

```sh
PINION_E2E_MINIO_URL=http://127.0.0.1:9000 PINION_E2E_MINIO_USER=... PINION_E2E_MINIO_PASSWORD=... \
  go test -tags e2e -run MinIO -v ./internal/migrate/
```

## 7. Import directly from the drives (`migrate import`)

Pinion reads the drives (data directories) of a stopped MinIO directly and writes to the target over the S3 API. The MinIO process is not needed.

```sh
# After stopping MinIO (if it keeps running, files that change while being read fail the ETag check)
pinion migrate import /mnt/minio/data local --plan                  # pre-flight check
pinion migrate import /mnt/minio/data local --versions all          # import
pinion migrate import '/mnt/disk{1...4}/minio' local --versions all # several drives (the same ellipsis notation as MinIO)
```

- **The source drives are never written.** They are opened read-only, and Pinion's own working state goes to a temporary directory. So after the import, MinIO can be started again as it was (you can roll back).
- **Readable formats**: MinIO's `xl-single` (one drive) and `xl` (erasure-coded) with the xl.meta 1.3 format. The findings are in [minio-format.md](minio-format.md). The format was worked out by observing the files MinIO writes (the source code was not read).
- **Missing drives**: up to the parity count, the data is rebuilt and read even if drives are missing.
- **Content checks**:
  - The parity is recomputed and compared with the shards. If a single shard is damaged, it is identified and repaired before reading.
  - The whole object is checked against its ETag. Multipart ETags (the MD5 of the per-part MD5s) are checked too.
  - On top of that, the same checks as `migrate run` are done (3. above).
- **What moves**: the same as `migrate run` (versions, tags, metadata, bucket settings, Object Lock).
- **What cannot be read**:
  - Objects encrypted with SSE and compressed objects cannot be read (they are reported as failures). Move them by starting MinIO and using `migrate run`.
  - IAM is out of scope (recreate it as in the table above).
- **Disk space**: the target needs as much free space as the source uses.
- **How it works**: internally, a read-only S3 server is started temporarily on a free port of `127.0.0.1`, and `migrate run` runs with it as the source. So `--workers`, `--dry-run`, `--buckets` and `--output json` can be used the same way as with `migrate run`.

Verification status: automated tests run on MinIO data from 1, 4 and 8 drives captured with `scripts/minio-observe.sh` (`internal/minioformat`, and `TestMigrateImport` in `internal/cli`). They confirm that all versions and bucket settings can be imported from a 4-drive layout with 2 drives removed.

## 8. Very large numbers of objects (tens of millions to hundreds of millions)

`migrate run`, `sync` and `import` run with almost constant memory, however many objects there are.

- **Sequential comparison**: the source and target listings are both in key order. They are compared from the start in order, so the full listing is never held in memory. In a test that moved 100,000 objects, the peak heap was a few tens of MiB ("Measurements" below).
- **Parallel runs per prefix**: with `--parallel N`, each bucket is split by its top-level prefixes (`site001/`, `site002/` …) and up to N of them run at once. Inside each prefix, objects are copied `--workers` at a time (N × workers copies in flight).
- **Resuming partway**: the progress is saved to a file as "the last completed key" of each prefix (by default under `migrate/` in the config directory; `--state FILE` sets the location, `--no-state` disables saving). When a run stops, running the same command again continues from the saved position. To start over, add `--fresh`. Running again after a run has finished compares everything again (up-to-date objects are skipped).
- **Automatic resume**: with `--retry-until-done`, when a run stops on an error (a failed copy, a lost connection, a failed listing), it waits 10 seconds and resumes automatically from the saved position. The wait doubles each time, up to 5 minutes. It stops when no object has been copied for an hour in a row, and on errors that waiting cannot fix (`AccessDenied`, `InvalidAccessKeyId`, `SignatureDoesNotMatch`). To survive a crash of the whole process (a power cut or an OS restart), also use Docker's `--restart on-failure` or systemd's `Restart=on-failure` (a finished run exits with code 0, so it is not restarted).
- **Shortening the pre-flight check**: `migrate plan` counts every object. When there are many, a limit such as `--max-objects 1000000` stops counting there (the counts then become lower bounds: "at least this many"). While counting, progress goes to stderr every 5 seconds.

```sh
pinion migrate plan minio local --max-objects 1000000
pinion migrate run  minio local --parallel 16 --workers 16 --retry-until-done   # continues automatically if it stops
pinion migrate sync minio local --parallel 16 --workers 16 --remove
```

**Measurements** (on one Windows machine, with the source and target Pinion running in the same process. In real environments, results depend on the network and disks):

| Objects | Copy | Up-to-date comparison (resume, sync) | Peak heap |
|---|---|---|---|
| 20,000 (about 0.5KB to 1KB) | about 560 objects per second | about 76,000 objects per second | 46MiB |
| 100,000 (same) | about 74 objects per second | about 200,000 objects per second | 109MiB (including the 2 Pinion servers) |

The copy slowed down at 100,000 objects because the target Pinion keeps its key listing as a sorted array in memory (the more objects there are, the slower each insertion becomes). The memory of the migration itself stayed almost constant regardless of the object count.

With 200 million objects, the copy itself takes days. Make the first copy with `run` while MinIO keeps running. The final `sync` moves only the delta, and most objects are skipped by the comparison. So the time during which writes are stopped can be kept short.

## 9. In-place takeover (`--minio-takeover`)

Pinion runs on top of the data of a stopped MinIO without copying it. Use it when the target does not have enough space for a copy, or when there are so many objects that copying would take too long.

```sh
# After stopping MinIO. Mount the MinIO data read-only
docker run -d --name pinion -p 9000:9000 -p 9001:9001 --env-file pinion.env \
  -v /srv/minio/data:/minio:ro -v /srv/pinion:/data \
  ghcr.io/paps-jp/pinion:<version> server /data --minio-takeover /minio --console-address :9001
```

- **Reads**: objects MinIO wrote are read in place, in MinIO's format. Data, ETags, version IDs, modification times, metadata, tags and Object Lock look as they were.
- **Writes**: new writes, overwrites and deletes all go to Pinion's data directory (`/data`).
  - Before a MinIO object is changed, all versions of its key are first copied into Pinion's format (copy-up). After that, Pinion's usual rules (versioning, Object Lock) apply.
  - An overwrite or delete of an unprotected object in a bucket without versioning only leaves a marker that "hides" it, without copying it.
- **Listings**: both sides are merged in key order. All keys are never collected in memory.
- **Buckets**: on the first start, MinIO's buckets are taken over with their creation dates and settings (policy, lifecycle, versioning, tags, Object Lock and others).
- **MinIO's files are not modified** (the data can be mounted `:ro`). Stopping Pinion and starting MinIO returns to the original state. However, changes received by Pinion are not in MinIO, so if they need to go back, copy them with `pinion migrate run`.
- **IAM**: at every start, MinIO's IAM users (keys, status, policy names) and service accounts (keys, parent, name, embedded policy, expiry, status) are imported. Groups and the documents of custom policies are not carried over, so recreate them (`pinion minio check` shows how many there are). Start with the same root keys (they are the parent of the root's service accounts).
- **Check beforehand**: `pinion minio check /srv/minio/data --sample 20000` confirms that Pinion can read the data. It can run while MinIO is still running (it only reads).

Pinion keeps the key index of its own side on disk ([disk-format.md](disk-format.md)), so memory and startup time stay almost constant even when new writes reach hundreds of millions.

### Conversion to Pinion's format (`pinion admin convert`)

After the takeover, the MinIO objects are copied into Pinion's format one at a time in the background, and the files on the MinIO side are deleted.

```sh
pinion admin convert start local --rate 200 --workers 4   # maximum objects per second, and how many are processed at the same time
pinion admin convert status local                         # progress (count per bucket, speed, failures)
pinion admin convert pause local                          # stop (start continues where it stopped)
```

- **How keys are copied**: all versions of a key are copied as they are. Version IDs, modification times, ETags, metadata, tags and Object Lock do not change.
- **Deleting on the MinIO side**: MinIO's files of a converted key are deleted **30 seconds later**, so reads that started before the copy can finish. Other keys stored below that key are left alone.
- **Resuming**: the progress is saved in `.pinion.sys/convert.json`. Even after a server restart, the conversion continues where it stopped.
- **Finishing**: at the end, the whole bucket is walked once more. If nothing is left, that bucket is done. When everything is done, Pinion can run as a plain Pinion without `--minio-takeover`.
- **Free space**: when less than 5% of the data directory is free, it pauses. Each object is "copied, then deleted", so usage hardly grows.
- **Precondition**: it cannot start while the MinIO data is mounted read-only (`:ro`). Mount it writable again before starting.
- **Caution**: **once the conversion starts, MinIO can no longer be started on that data** (rolling back is possible only until the conversion starts).
- **Lifecycle rules**: during the takeover, the scanner only looks at keys on the Pinion side. Old versions on the MinIO side are deleted by Pinion's scanner according to their expiry after they have been copied.

### Not supported

- **Objects MinIO encrypted or compressed**: they can be neither read nor changed (`pinion minio check` shows how many there are).
