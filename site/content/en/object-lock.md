---
title: Object Lock
description: Make versions impossible to overwrite or delete (WORM) with retention periods and legal holds, and keep backups safe from ransomware and leaked keys.
---

Object Lock makes an object version impossible to delete or overwrite until a set date. Storage that can be written once and then never changed is called WORM (Write Once, Read Many). Object Lock keeps ransomware or a leaked access key from wiping your backups, and it serves records that regulations require you to keep for a fixed period. Pinion implements Object Lock with the same API and rules as S3, so the aws CLI and the SDKs work with it unchanged.

## Two modes

A retention period has one of two modes.

| | GOVERNANCE | COMPLIANCE |
|---|---|---|
| Delete a version during retention | Only users with the bypass permission | Nobody (not even root) |
| Extend the retention | Yes | Yes |
| Shorten, remove or change the mode | Only users with the bypass permission | No |
| Good for | Protection against mistakes and ransomware, with an escape hatch for administrators | Retention required by law or audits, with no exceptions |

In both modes, a version becomes an ordinary version again once its retention date has passed, and can then be deleted.

A legal hold is a separate "cannot be deleted until released" flag. It has no expiry date. Use it to keep data for litigation or an investigation regardless of any retention period.

> [!WARNING]
> Versions stored in COMPLIANCE mode cannot be deleted by anyone until their date has passed, and they keep using space until then. Try short periods or GOVERNANCE mode first.

## Set up Object Lock on a bucket

Object Lock works on two levels: the bucket setting (a default retention), and the retention and legal hold of each version. With a default retention on the bucket, every new version automatically gets that retention.

### Enable it on a new bucket

Create the bucket with `pinion mb --lock MODE:PERIOD`. The period is in days (`30d`) or years (`1y`). Versioning is enabled as well.

```sh
pinion mb --lock governance:30d local/backups    # cannot be deleted for 30 days (the bypass permission allows exceptions)
pinion mb --lock compliance:1y local/ledger      # nobody, root included, can delete for a year
```

```text
Bucket created successfully `local/backups`. Object Lock: GOVERNANCE 30d.
Bucket created successfully `local/ledger`. Object Lock: COMPLIANCE 1y.
```

It combines with `--trash` (`pinion mb --lock governance:30d --trash 30d local/backups`). The "Backup" template of the Web Console's setup wizard enables the trash plus Object Lock in GOVERNANCE mode for 30 days.

### Enable it on an existing bucket

A bucket with versioning enabled can get Object Lock later. In the Console, use the Object Lock panel of the bucket's Settings tab (see [Console](/console/#bucket-settings)); it enables versioning too.

1. Enable versioning (buckets with the trash already have it).

   ```sh
   pinion version enable local/docs
   ```

2. Set a default retention. This enables Object Lock on the bucket.

   ```sh
   pinion lock set local/docs governance:30d
   ```

   ```text
   New objects in `local/docs` are locked: GOVERNANCE 30d.
   ```

Only versions written from now on are protected. To protect existing versions, set a [per-object retention](#per-object-retention).

> [!CAUTION]
> Object Lock cannot be turned off on a bucket once enabled, and versioning can no longer be suspended. `pinion lock clear` removes only the default retention.

### Check or change the default retention

```sh
pinion lock info local/backups                  # current setting
pinion lock set local/backups compliance:90d    # change it (applies to versions written from now on)
pinion lock clear local/backups                 # remove the default retention
```

```text
Object Lock on `local/backups`: GOVERNANCE 30d
New objects in `local/backups` are locked: COMPLIANCE 90d.
Default retention removed from `local/backups` (existing locks stay until they expire).
```

Changing or removing the default retention does not change the retention already set on versions. A bucket without a default retention still accepts per-version retention and legal holds (`lock info` shows `enabled (no default retention)`).

## Per-object retention

`pinion retention` shows and changes the retention of one version. Without `--version-id` it acts on the latest version. Find version IDs with `pinion ls --versions`.

1. Check the current retention.

   ```sh
   pinion retention info local/backups/db.dump
   ```

   ```text
   `local/backups/db.dump`: GOVERNANCE until 2026-12-30T01:00:00Z
   ```

2. Set or extend the retention. `--until` gives the date, `--days` a number of days from now.

   ```sh
   pinion retention set local/ledger/2026.csv compliance --until 2028-01-01T00:00:00Z
   pinion retention set local/backups/db.dump governance --days 90 --version-id 91458813fa4308e58117072f6b4f3b44
   ```

   ```text
   `local/ledger/2026.csv` locked: COMPLIANCE until 2028-01-01T00:00:00Z
   ```

3. To shorten or remove a GOVERNANCE retention, add `--bypass` (this needs the bypass permission).

   ```sh
   pinion retention clear local/backups/db.dump --version-id 91458813fa4308e58117072f6b4f3b44 --bypass
   ```

   ```text
   Retention removed from `local/backups/db.dump`.
   ```

| Option | Meaning |
|---|---|
| `governance` / `compliance` | The mode, for `set` |
| `--until TIME` | The retention date: RFC 3339, or local time without a zone (`2028-01-01`, `2028-01-01T09:00`) |
| `--days N` | Retain until N days from now (`90`, `90d`) |
| `--version-id V` | The version; the latest one when omitted |
| `--bypass` | Sends `x-amz-bypass-governance-retention: true` to shorten or remove a GOVERNANCE retention |

A retention can always be extended in the same mode. Shortening, removing or changing the mode (GOVERNANCE to COMPLIANCE included) is only possible for GOVERNANCE, with the bypass permission. COMPLIANCE can only be extended.

> [!NOTE]
> A time without a zone is read as local time on the machine running the CLI. In Japan, for example, `--until 2028-01-01` becomes `2027-12-31T15:00:00Z`. Retention is checked against the server's clock, so keep the server in sync with NTP.

## Legal hold

```sh
pinion legalhold on local/backups/db.dump      # cannot be deleted until released
pinion legalhold info local/backups/db.dump    # show the state
pinion legalhold off local/backups/db.dump     # release it
```

```text
Legal hold ON on `local/backups/db.dump`.
Legal hold on `local/backups/db.dump`: ON
Legal hold OFF on `local/backups/db.dump`.
```

`--version-id V` selects a specific version. A legal hold works independently of the retention: even after the retention has expired, a version under legal hold cannot be deleted. The bypass permission (`s3:BypassGovernanceRetention`) does not override a legal hold either, so turn it `off` first. Setting and releasing a legal hold needs the `s3:PutObjectLegalHold` permission.

`pinion retention info` shows the retention and the legal hold together.

```text
`local/backups/db.dump`: GOVERNANCE until 2026-12-30T01:00:00Z, legal hold ON
```

## Delete a protected version

Deleting a version under GOVERNANCE retention needs both:

- the `s3:BypassGovernanceRetention` permission, and
- the header `x-amz-bypass-governance-retention: true` on the request.

```sh
aws --endpoint-url http://127.0.0.1:9000 s3api delete-object \
  --bucket backups --key db.dump --version-id 91458813fa4308e58117072f6b4f3b44 \
  --bypass-governance-retention
```

Without the permission or the header, the request fails:

```text
pinion: AccessDenied: Access Denied because object protected by object lock: GOVERNANCE retention until 2026-12-30T01:00:00Z
  hint: The version is under Object Lock retention or legal hold. GOVERNANCE retention can be bypassed with x-amz-bypass-governance-retention: true and s3:BypassGovernanceRetention; COMPLIANCE cannot.
```

Root and users with the built-in policies `readwrite` or `consoleAdmin` (both allow `s3:*`) have the bypass permission. It is safer to take it away from the keys of applications that write backups with an explicit deny, which wins over any allow.

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {"Effect": "Allow", "Action": ["s3:*"], "Resource": ["arn:aws:s3:::backups", "arn:aws:s3:::backups/*"]},
    {"Effect": "Deny", "Action": ["s3:BypassGovernanceRetention"], "Resource": ["arn:aws:s3:::backups/*"]}
  ]
}
```

```sh
pinion admin policy create local backup-writer ./backup-writer.json
pinion admin user add local backup-agent --policy backup-writer
```

See [Users and permissions](/iam/) for more on users and policies.

## How it interacts with other features

| Feature | Interaction with Object Lock |
|---|---|
| `pinion rm`, deletes without a version | Succeed even during retention. They only add a delete marker; the protected version stays |
| Deletes with a `versionId` | Fail with `AccessDenied` during retention or a legal hold |
| Overwrites (PUT) | Create a new version; the previous one stays protected |
| Lifecycle rules, the trash | Protected versions are never removed, even when a rule matches (the count appears as `locked` in `pinion lifecycle run --output json`). They are removed by a scan after the retention has expired |
| `pinion restore` | Works, because it only adds versions. Restored versions get the bucket's default retention too |
| Versioning | Cannot be suspended on a bucket with Object Lock |
| Replication | Replicas arrive at the destination as ordinary writes. The retention and legal hold of the source version are not replicated. To protect the copies too, enable Object Lock with a default retention on the destination bucket ([Replication](/replication/)) |
| Protection level | Object Lock on every bucket, on top of the trash and replication, gives protection level 4 ([Protect data](/data-protection/#protection-levels)) |

## Use it from the aws CLI

Object Lock is part of the S3 API, so the aws CLI can manage it too.

```sh
export AWS_ENDPOINT_URL=http://127.0.0.1:9000

# Create a bucket with Object Lock and set a default retention
aws s3api create-bucket --bucket backups --object-lock-enabled-for-bucket
aws s3api put-object-lock-configuration --bucket backups \
  --object-lock-configuration '{"ObjectLockEnabled":"Enabled","Rule":{"DefaultRetention":{"Mode":"GOVERNANCE","Days":30}}}'
aws s3api get-object-lock-configuration --bucket backups

# Give a retention and a legal hold when writing
aws s3api put-object --bucket backups --key db.dump --body db.dump \
  --object-lock-mode COMPLIANCE --object-lock-retain-until-date 2027-12-31T00:00:00Z \
  --object-lock-legal-hold-status ON

# Retention and legal hold of a version
aws s3api get-object-retention --bucket backups --key db.dump
aws s3api put-object-retention --bucket backups --key db.dump \
  --retention '{"Mode":"GOVERNANCE","RetainUntilDate":"2027-06-30T00:00:00Z"}'
aws s3api put-object-legal-hold --bucket backups --key db.dump --legal-hold Status=OFF
```

Always send `x-amz-object-lock-mode` and `x-amz-object-lock-retain-until-date` together. The date must be in the future.

## Supported S3 API

| API or header | Purpose |
|---|---|
| CreateBucket (`x-amz-bucket-object-lock-enabled: true`) | Creates a bucket with Object Lock; versioning is enabled too |
| PutObjectLockConfiguration, GetObjectLockConfiguration | The bucket's Object Lock and default retention (`Days` or `Years`) |
| PutObjectRetention, GetObjectRetention | The retention of a version |
| PutObjectLegalHold, GetObjectLegalHold | The legal hold of a version |
| `x-amz-object-lock-mode`, `x-amz-object-lock-retain-until-date`, `x-amz-object-lock-legal-hold` | Set on PutObject, CopyObject and CreateMultipartUpload when writing; returned by GetObject and HeadObject |
| `x-amz-bypass-governance-retention: true` | Overrides GOVERNANCE on DeleteObject, DeleteObjects and PutObjectRetention (needs `s3:BypassGovernanceRetention`) |

Giving a retention when writing needs `s3:PutObjectRetention`, and giving a legal hold needs `s3:PutObjectLegalHold`.

## Limits and caveats

- Object Lock is enabled per bucket and cannot be turned off.
- The default retention is either `Days` or `Years`, a whole number of 1 or more.
- Retention is checked against the server's clock.
- A bucket that still holds versions under retention cannot be emptied, so it cannot be deleted.
- Object Lock prevents deletion, not disk failure. Combine it with multiple drives ([Distributed setup](/distributed/)) or [Replication](/replication/).

## Troubleshooting

| Error | Cause and fix |
|---|---|
| `InvalidRequest: Bucket is missing Object Lock Configuration.` | A retention or legal hold was set on a bucket without Object Lock. Enable it with `pinion lock set` |
| `InvalidBucketState: Versioning must be 'Enabled' on the bucket to apply a Object Lock configuration.` | Versioning is off or suspended. Run `pinion version enable` first |
| `InvalidBucketState: An Object Lock configuration is present on this bucket, so the versioning state cannot be changed.` | Versioning cannot be suspended on a bucket with Object Lock |
| `AccessDenied: ... cannot be shortened, removed or changed to another mode` | Tried to shorten or remove a COMPLIANCE retention, or to weaken GOVERNANCE without `--bypass` |
| `AccessDenied: ... a legal hold is set (remove it first)` | Release the legal hold with `pinion legalhold off`, then delete |
| `InvalidArgument: The retain until date must be in the future!` | Give a date in the future |

## Related

- [Protect data](/data-protection/): versioning, the trash and point-in-time restore.
- [Users and permissions](/iam/): create users without the bypass permission.
- [Replication](/replication/): keep a copy at another site.
- [CLI reference](/reference/cli/), [Error codes](/reference/errors/)
