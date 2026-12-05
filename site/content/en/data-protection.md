---
title: Protect data
description: Get deleted data back with versioning, the trash, point-in-time restore and lifecycle rules, and check your protection level, data integrity and configuration backups.
---

Most incidents with object storage are not disk failures but "I deleted it" or "I overwrote it". Pinion keeps deleted and overwritten data for a set number of days (the trash), rewinds a bucket to a point in time with `pinion restore`, and cleans up old data automatically with lifecycle rules. This page shows how to set each of them up, and how to check how well your data is protected with `pinion status` and `pinion verify`. Write-once copies (Object Lock), encryption and offsite copies have their own pages: [Object Lock](/object-lock/), [Encryption](/encryption/) and [Replication](/replication/).

## Features at a glance

| Feature | Protects against | Main command |
|---|---|---|
| Versioning | Losing the previous content on overwrite or delete | `pinion version enable` |
| Trash | Not being able to undo a delete (keeps data for N days) | `pinion mb --trash 7d`, `pinion trash enable` |
| Point-in-time restore | An operation that damaged many objects (a failed pipeline, for example) | `pinion restore --at` / `--ago` |
| Lifecycle rules | Old data and abandoned uploads piling up | `pinion lifecycle set` |
| Object Lock | Deletion by ransomware or leaked keys | `pinion mb --lock` ([Object Lock](/object-lock/)) |
| Replication | Losing a whole server or site | `pinion replicate add` ([Replication](/replication/)) |
| Integrity check | Silent corruption on disk (bitrot) going unnoticed | `pinion verify` |
| Configuration backup | Losing users, policies and bucket settings | `pinion admin backup-config` |

The examples use the alias `local` registered in the [Quickstart](/quickstart/).

## Versioning

In a bucket with versioning enabled, every PUT creates a new version and the previous content stays. A delete does not remove data; it adds a "delete marker", a placeholder version that becomes the latest. The older versions remain and can be read later. The trash, point-in-time restore, Object Lock and replication are all built on versioning.

### Enable versioning

1. Enable versioning on the bucket.

   ```sh
   pinion version enable local/docs
   ```

   ```text
   Versioning of `local/docs` is now Enabled.
   ```

2. Check the state.

   ```sh
   pinion version info local/docs
   ```

   ```text
   `local/docs` versioning: Enabled
   ```

To stop creating new versions, use `pinion version suspend`. While suspended, new writes overwrite the version with the ID `null`. Existing versions are kept.

> [!NOTE]
> Once versioning has been enabled, a bucket cannot go back to the unversioned state (the same rule as S3). The only states are Enabled and Suspended. A bucket with Object Lock cannot be suspended either. MFA Delete is not supported.

### List versions

`pinion ls --versions` shows the versions of each key, newest first. `PUT` is a version with content, `DEL` is a delete marker.

```sh
pinion ls --versions local/docs
```

```text
[2026-11-30 10:02:00 JST]        0B DEL d3097a4ec50a32badbc1b16e99e93256 report.txt (latest)
[2026-11-30 10:01:00 JST]       12B PUT 32182a7bafe2506096e7f1e8554b2578 report.txt
[2026-11-30 10:00:00 JST]       10B PUT c1f78e568da1fa1ee85abed2dde98617 report.txt
```

With `--output json` each version is one JSON document per line (`versionId`, `isLatest`, `deleteMarker` and more), which is handy for picking version IDs in scripts.

### Work with a specific version

`pinion cat`, `pinion cp` and `pinion rm` always act on the latest version. To read, delete or bring back a specific version, pass a `versionId` with an S3 client such as the aws CLI.

```sh
# Download an older version
aws --endpoint-url http://127.0.0.1:9000 s3api get-object \
  --bucket docs --key report.txt --version-id c1f78e568da1fa1ee85abed2dde98617 report-old.txt

# Copy an older version back as the latest (undo)
aws --endpoint-url http://127.0.0.1:9000 s3api copy-object \
  --bucket docs --key report.txt --copy-source "docs/report.txt?versionId=c1f78e568da1fa1ee85abed2dde98617"

# Remove a delete marker (the version below it becomes the latest again)
aws --endpoint-url http://127.0.0.1:9000 s3api delete-object \
  --bucket docs --key report.txt --version-id d3097a4ec50a32badbc1b16e99e93256
```

> [!WARNING]
> A delete with a `versionId` removes that version permanently. It does not go to the trash. Versions protected by Object Lock cannot be deleted ([Object Lock](/object-lock/)).

## Trash

The trash keeps deleted and overwritten data for a number of days and then cleans it up automatically. It is versioning plus two lifecycle rules, so it works the same whichever S3 client deleted the data.

### Create a bucket with the trash

```sh
pinion mb --trash 7d local/photos
```

```text
Bucket created successfully `local/photos`. Trash enabled (7 days).
```

The number of days can be written as `7d`, `7` or `168h` (a multiple of 24 hours).

### Turn the trash on or off for an existing bucket

```sh
pinion trash enable local/docs --days 30d   # keep for 30 days (7d without --days)
pinion trash info local/docs                # show the state
pinion trash disable local/docs             # turn it off
```

```text
Trash enabled on `local/docs`: deleted and overwritten data is kept for 30 days (restore with `pinion restore`).
`local/docs`: trash on, 30 days
Trash disabled on `local/docs` (versioning stays enabled; old versions are no longer purged automatically).
```

`trash enable` also enables versioning. `trash disable` removes only the trash rules and leaves versioning enabled, so old versions are no longer removed and the space used keeps growing. Clean them up with [lifecycle rules](#lifecycle-rules) when you no longer need them.

### Enable the trash on every new bucket

Start the server with `--trash-default` (or the environment variable `PINION_TRASH_DEFAULT`) and every bucket created from then on has the trash, whether it was created with `pinion mb`, the aws CLI, an SDK or the Web Console.

```sh
pinion server --trash-default 7d /data
# or
PINION_TRASH_DEFAULT=7d pinion server /data
```

Existing buckets do not change. A bucket created with an explicit number of days, such as `pinion mb --trash 30d`, uses that number.

### Get data back from the trash

Data in the trash is kept as older versions. There are two ways to bring it back:

- Many keys at once: use `pinion restore`, described in [Point-in-time restore](#point-in-time-restore).
- One key at a time: find the version ID with `pinion ls --versions`, then copy it back or remove the delete marker as shown in [Work with a specific version](#work-with-a-specific-version).

### How the trash works

Enabling the trash adds two rules to the bucket's lifecycle configuration:

| Rule ID | What it does |
|---|---|
| `pinion-trash` | Removes versions N days after they stopped being the latest (NoncurrentVersionExpiration) |
| `pinion-trash-markers` | Removes delete markers that have no versions left below them (ExpiredObjectDeleteMarker) |

The days are counted from the moment a version stopped being the latest (when it was overwritten or deleted). As in S3, the due date is rounded up to the next midnight UTC. The data is actually removed by the next lifecycle scan (every hour by default).

> [!CAUTION]
> `pinion lifecycle set` and the S3 PutBucketLifecycleConfiguration call replace the whole lifecycle configuration of a bucket, including the trash rules. Run `pinion trash enable` again after setting your own rules. `trash enable` adds the trash rules and keeps the other rules.

## Point-in-time restore

`pinion restore` rewinds a bucket (or a prefix inside it) to its state at a given time. Use it after writing a lot of wrong data, or to rerun a pipeline.

For each key it does the following:

- If the version that existed at that time is not the latest, it copies that version back as a new latest version.
- If the key did not exist at that time, it adds a delete marker.
- If the key already matches, it does nothing.

It only adds versions and never removes any, so a restore can itself be undone with another `pinion restore`.

1. Check what would change with `--dry-run`.

   ```sh
   pinion restore local/docs --at 2026-11-28T09:00 --dry-run
   ```

   ```text
   would delete  local/docs/new.txt (created after 2026-11-28T09:00:00+09:00)
   would restore local/docs/report.txt to version c1f78e568da1fa1ee85abed2dde98617 (2026-11-28T00:00:40.864Z)

   2 keys would be restored to 2026-11-28T09:00:00+09:00, 0 already matched.
   ```

2. If it looks right, run it without `--dry-run`.

   ```sh
   pinion restore local/docs --at 2026-11-28T09:00
   ```

   ```text
   deleted  local/docs/new.txt
   restored local/docs/report.txt

   2 keys restored to 2026-11-28T09:00:00+09:00, 0 already matched.
   ```

3. You can also give a relative time such as "one hour ago". With a prefix, only the keys below it are restored.

   ```sh
   pinion restore local/docs/reports/ --ago 1h
   ```

| Option | Format | Example |
|---|---|---|
| `--at TIME` | RFC 3339 (with a time zone), or local time without a zone: `YYYY-MM-DDTHH:MM[:SS]`, `YYYY-MM-DD HH:MM[:SS]`, `YYYY-MM-DD` | `2026-11-28T09:00`, `2026-11-28T00:00:00Z` |
| `--ago DURATION` | A Go duration (`h`, `m`, `s`). Days (`d`) are not accepted | `1h`, `90m`, `48h` |
| `--dry-run` | Shows the operations without changing anything | |

Give exactly one of `--at` and `--ago`.

> [!NOTE]
> You can only go back as far as the versions that still exist. On a bucket without versioning, `pinion restore` fails. Going back further than the trash period does not bring back versions that were already removed.

## Lifecycle rules

Lifecycle rules are the S3 mechanism that expires matching objects automatically: delete logs after 30 days, keep only three old versions, clean up multipart uploads that never finished.

### Set rules

1. Write the rules as XML in the S3 format.

   ```text
   <LifecycleConfiguration>
     <Rule>
       <ID>expire-logs</ID>
       <Status>Enabled</Status>
       <Filter><Prefix>logs/</Prefix></Filter>
       <Expiration><Days>30</Days></Expiration>
     </Rule>
     <Rule>
       <ID>old-versions</ID>
       <Status>Enabled</Status>
       <Filter><Prefix></Prefix></Filter>
       <NoncurrentVersionExpiration>
         <NoncurrentDays>14</NoncurrentDays>
         <NewerNoncurrentVersions>3</NewerNoncurrentVersions>
       </NoncurrentVersionExpiration>
     </Rule>
     <Rule>
       <ID>abort-uploads</ID>
       <Status>Enabled</Status>
       <Filter><Prefix></Prefix></Filter>
       <AbortIncompleteMultipartUpload><DaysAfterInitiation>7</DaysAfterInitiation></AbortIncompleteMultipartUpload>
     </Rule>
   </LifecycleConfiguration>
   ```

2. Apply them to the bucket. The CLI validates the XML before sending it.

   ```sh
   pinion lifecycle set local/app lifecycle.xml
   ```

   ```text
   Lifecycle configuration of `local/app` updated.
   ```

3. Check the configuration. Remove it with `pinion lifecycle rm`.

   ```sh
   pinion lifecycle get local/app
   pinion lifecycle rm local/app
   ```

With the aws CLI, the same configuration is set with `aws s3api put-bucket-lifecycle-configuration --bucket app --lifecycle-configuration file://lifecycle.json` (JSON format).

### Supported elements

| Element | Meaning |
|---|---|
| `Expiration` / `Days` | Expires the latest version N days after it was created |
| `Expiration` / `Date` | Expires from the given day on (midnight UTC, e.g. `2027-01-01T00:00:00Z`) |
| `Expiration` / `ExpiredObjectDeleteMarker` | Removes delete markers that have no versions left below them |
| `NoncurrentVersionExpiration` / `NoncurrentDays` | Removes versions N days after they stopped being the latest |
| `NoncurrentVersionExpiration` / `NewerNoncurrentVersions` | Keeps the N newest older versions regardless of age |
| `AbortIncompleteMultipartUpload` / `DaysAfterInitiation` | Aborts multipart uploads not completed N days after they started |
| `Filter` / `Prefix` | Only keys that start with the prefix |
| `Filter` / `Tag` | Only objects with a matching tag |
| `Filter` / `ObjectSizeGreaterThan`, `ObjectSizeLessThan` | Filters by size (bytes) |
| `Filter` / `And` | Combines a Prefix, several Tags and sizes |
| `Status` | `Enabled` or `Disabled` |

An `Expiration` holds exactly one of `Days`, `Date` and `ExpiredObjectDeleteMarker`. A bucket has 1 to 1000 rules, and rule IDs must be unique.

Expiration behaves as in S3:

- In a versioned bucket, an expired latest version gets a delete marker. The content stays as an older version and is removed by `NoncurrentVersionExpiration` (or the trash).
- In an unversioned bucket, the object is removed.
- Days are rounded up to the next midnight UTC.
- Tag and size conditions are evaluated against the latest version of the key.
- Versions protected by Object Lock are never removed, even when a rule matches.

> [!NOTE]
> A `Transition` moves keys to `COLD`, the cold tier of pools (HDDs), with all their versions ([SSDs and HDDs](/distributed/#ssds-and-hdds-the-cold-tier)). Other storage classes and `NoncurrentVersionTransition` are rejected.

### When rules run

The server scans every bucket and applies the rules every `PINION_SCANNER_INTERVAL` (default `1h`). The value is a Go duration (`30m`, `6h` and so on). Data can therefore be removed up to one interval after it is due.

To scan right away, use `pinion lifecycle run`.

```sh
pinion lifecycle run local
```

```text
Lifecycle scan: 3 buckets, 1 expired objects, 3 old versions purged, 0 delete markers removed, 0 uploads aborted.
```

With `--output json`, the result also shows how many versions were kept because Object Lock protects them (`locked`).

> [!WARNING]
> `pinion lifecycle run local --at 2027-01-01` scans as if the given time were now. It is handy for testing rules, but it is not a simulation: it **really deletes** data. Use it on test servers only.

Scan results are also available as metrics (`pinion_lifecycle_expired_objects_total`, `pinion_lifecycle_expired_noncurrent_total`, `pinion_lifecycle_delete_markers_removed_total`, `pinion_lifecycle_aborted_uploads_total`, `pinion_lifecycle_errors_total`) and as `s3:LifecycleExpiration:*` bucket notifications ([Events](/events/)).

## Protection levels

`pinion status` shows the protection level of the server (0 to 4), the settings of each bucket and the next steps. The same level is shown when the server starts and in the Web Console.

```sh
pinion status local
```

```text
Server local: protection level 0 - single drive, no redundancy: a disk failure loses data

BUCKET                       VERSIONING   TRASH      LOCK                   PUBLIC
docs                         Enabled      7d         off                    false
scratch                      off          off        off                    false

Next steps:
  - pinion lock set local/docs governance:30d   (versions cannot be deleted for 30 days: ransomware protection)
  - pinion trash enable local/scratch --days 7d   (keeps deleted/overwritten data recoverable)
  - run the server on 4 or more drives for erasure coding (pinion server /data{1...4}), or keep an offsite copy: pinion migrate run local OTHER --versions all
  - back up IAM and bucket settings: pinion admin backup-config local --out backup.json --passphrase-env BACKUP_PASS
```

| Level | Condition | What it survives |
|---|---|---|
| 0 | A single drive | Nothing. A disk failure loses data |
| 1 | One server storing data on several drives with erasure coding (data split into pieces plus parity pieces to rebuild them) | Failure of up to the parity number of drives |
| 2 | Erasure coding across several nodes | Failure of up to the parity number of drives or nodes |
| 3 | Level 1 or higher, and every bucket has the trash and replication | Also mistakes and the loss of a site |
| 4 | Level 3, and every bucket also has Object Lock | Also deletion by ransomware or leaked keys (the 3-2-1 rule) |

Levels 3 and 4 need drive redundancy (level 1 or higher). On a single-drive server, the trash and replication on every bucket leave the level at 0, and the description says "add drives for level 3". See [Distributed setup](/distributed/) for multi-drive servers.

## Check for corruption

`pinion verify` reads back all stored data and looks for bitrot (corruption that happens silently on disk) and missing files. It only reads and never changes anything.

```sh
pinion verify local                  # the whole server
pinion verify local/docs             # one bucket
pinion verify local/docs/2026/       # only below a prefix
pinion verify local --no-deep        # only check that files exist and have the right size (fast)
```

```text
verify finished: 3 objects checked (ok=3)
All checked data is intact.
```

| Setup | What is checked | When something is damaged |
|---|---|---|
| Single drive | That the file of every version exists and has the right size. By default (deep) the MD5 is recomputed and compared with the ETag. For encrypted objects only the size is checked (their content is authenticated with AES-GCM when it is read) | Cannot be repaired. Restore it from a copy elsewhere |
| Multiple drives | The CRC-32C (SHA-256 in older objects) of every block, and missing shards | `pinion admin heal` rebuilds it from the other drives |

When damaged objects are found, they are listed and the command exits with code 1. Run it regularly and hook it into your monitoring. On multi-drive servers, the server itself also checks and repairs data every `PINION_HEAL_INTERVAL` (default `24h`; see [Distributed setup](/distributed/)). Comparing with a replica (`pinion verify --replica`) is covered in [Replication](/replication/).

## Back up the configuration

Besides object data, back up the users, policies and bucket settings. `pinion admin backup-config` writes them into one file encrypted with a passphrase.

1. Put a passphrase (at least 12 characters) in an environment variable. It is not given on the command line so that it does not end up in the shell history or the process list.

   ```sh
   export BACKUP_PASS='a long passphrase here'
   ```

2. Write the backup.

   ```sh
   pinion admin backup-config local --out backup.json --passphrase-env BACKUP_PASS
   ```

   ```text
   Wrote an encrypted configuration backup (IAM and bucket settings) to backup.json.
   ```

3. To restore, use `restore-config`. Missing buckets are created, and the settings of existing buckets are overwritten.

   ```sh
   pinion admin restore-config local backup.json --passphrase-env BACKUP_PASS
   ```

The file is encrypted with AES-256-GCM under a key derived with PBKDF2-SHA256 (600,000 iterations). Without the passphrase it cannot be opened.

| Included | Not included |
|---|---|
| Users, groups, policies, service accounts | Object data |
| Per-bucket settings: versioning, bucket policy, lifecycle (including the trash), CORS, notifications, tags, Object Lock, default encryption, replication rules | Root credentials, the KMS master key (`PINION_KMS_SECRET_KEY`), the names of keys created with `pinion admin kms key create`, replication targets (their credentials) |

Keep what is not included somewhere else. In particular, losing the KMS master key makes encrypted objects unreadable for good ([Encryption](/encryption/)). To copy object data, use [Replication](/replication/) or `pinion migrate run local OTHER --versions all` ([Migration](/migration/)).

## Settings

| Flag | Environment variable | Default | Meaning |
|---|---|---|---|
| `pinion server --trash-default 7d` | `PINION_TRASH_DEFAULT` | none | Enables the trash on every new bucket |
| | `PINION_SCANNER_INTERVAL` | `1h` | Period of the lifecycle scan (Go duration) |
| | `PINION_HEAL_INTERVAL` | `24h` | Period of the full check and repair on multi-drive servers; `0` disables it |
| `pinion mb --trash 7d` | | none | Enables the trash when the bucket is created |
| `pinion trash enable --days 7d` | | `7d` | Days the trash keeps data |

## Troubleshooting

| Symptom | Cause and fix |
|---|---|
| `pinion restore` fails with `is not versioned, so there is nothing to restore from` | Versioning is off on the bucket. Enable it with `pinion trash enable`. Data from before that cannot be restored |
| `--ago: time: unknown unit "d"` | `--ago` does not accept days (`d`). Write hours, such as `48h` |
| Old versions are still there after their due date | Scans run every `PINION_SCANNER_INTERVAL`; run `pinion lifecycle run` to scan now. Versions under Object Lock retention or legal hold are never removed |
| The trash shows `trash off` | Replacing the lifecycle configuration (for example with `pinion lifecycle set`) also removed the trash rules. Run `pinion trash enable` again |
| `storage class "GLACIER" is not available` | Transitions go to `COLD` only, the pools of the cold tier (`pinion admin pool tier ALIAS N cold`) |
| `pinion verify` reports `damaged` | A single drive cannot repair it; restore from a copy. On multiple drives, run `pinion admin heal local --deep` |

## Related

- [Object Lock](/object-lock/): make versions impossible to delete during a retention period.
- [Encryption](/encryption/): encrypt stored data.
- [Replication](/replication/): keep a copy on another S3 server.
- [Distributed setup](/distributed/): survive drive failures (protection levels 1 and 2).
- [CLI reference](/reference/cli/), [Environment variables](/reference/environment/)
