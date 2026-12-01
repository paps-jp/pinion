# Research report: can MinIO's on-disk data (xl.meta) be read directly?

Date of research: 2026-11-28 / Subject: the community fork `pgsty/minio` (`RELEASE.2026-08-04T00-00-00Z`, xl.meta format v1.3)

## Conclusion

**Yes, it can be read directly. Objects were fully recovered from the files on disk alone, without running MinIO.**

- On both a single-drive layout and a 4-drive erasure coding layout (2 data, 2 parity), all 16 test objects were recovered. The test data includes old versions, delete markers and multipart objects.
- The content MD5, size, ETag, Content-Type, tags and **original modification time (in nanoseconds)** all matched the ground truth read through the S3 API.
- **Data was also recovered with two drives missing, using parity.** The parity scheme matches the default settings of `klauspost/reedsolomon` (MIT license) on every block.
- One thing could not be verified: **the per-block hash used to detect data corruption**. It appears to be a keyed hash, and it could not be matched. Instead, **the ETag (MD5) verifies the content of the whole object**. Multipart ETags also matched when recomputed from the recovered parts.

→ A rescue tool, `pinion recover-minio`, **can be built**. It would be a way to rescue data when MinIO no longer starts, and it can also do what a copy through the S3 API cannot: "carry over the original modification times and the version history".

## Method (clean room)

- **No MinIO source code was looked at.** The only bases were these three:
  1. Writing test data by operating MinIO only through the S3 API
  2. Observing the files written to disk
  3. The public msgpack specification
- Steps:
  1. Write test data with known content through the S3 API, and record the values read back through the S3 API as the ground truth
  2. Analyse the files on disk
  3. Recover from the files alone, and compare every entry with the ground truth
- The scripts used are in `docs/research/xlmeta/`.

| File | Contents |
|---|---|
| `corpus/main.go.txt` | Writes the test data and records the ground truth (uses minio-go) |
| `xldump.py` | Prints the structure of xl.meta following the public msgpack specification |
| `recover.py` | Recovers from the files on disk alone and compares with the ground truth |
| `rscheck/main.go.txt` | Checks that the parity matches klauspost/reedsolomon, and recovers from missing drives |

## Findings

### Directory layout

```
<drive>/.minio.sys/format.json              drive and set layout (JSON)
<drive>/.minio.sys/buckets/<bucket>/.metadata.bin/xl.meta   bucket settings (itself in object format)
<drive>/.minio.sys/config/...               server settings and IAM (also in object format)
<drive>/<bucket>/<key...>/xl.meta           object metadata (the key becomes the directory name as is)
<drive>/<bucket>/<key...>/<data-dir UUID>/part.N   the data itself (a UUID directory per version)
```

- **For small objects of about 128KiB or less, the data itself is also stored inside xl.meta** (a 100KiB object had only xl.meta; a 200KiB object was split into a part file).
- `format.json` holds `format` (`xl-single` or `xl`), `sets` (the list of drive IDs for each set), `this` (the ID of the drive itself) and `distributionAlgo` (`SIPMOD+PARITY`).

### Structure of xl.meta (v1.3)

```
"XL2 " + uint16 major version (1) + uint16 minor version (3)          ← little-endian
bin32 { 3, 3, number of versions, [bin(header), bin(body)] × number of versions }
uint32 (appears to be a checksum of the metadata)
[ 1, map{ version ID (string; "null" when unversioned) → bin(data with hashes) } ]   ← only when inline
```

The **header** is an array `[version ID (16 bytes), modification time (ns), signature (4 bytes), type, flags, …]`. Type 1 is a regular object and 2 is a delete marker. Versions are ordered newest first.

The **body** is a map `{Type, V2Obj | DelObj, v}`. The main fields of `V2Obj` are:

| Field | Meaning (inferred from observation) |
|---|---|
| `ID` | Version ID (16 bytes; all zeros means the unversioned "null") |
| `DDir` | UUID of the directory that holds the data |
| `EcAlgo` / `EcM` / `EcN` | Erasure coding scheme / number of data shards / number of parity shards |
| `EcBSize` | Block size (1MiB) |
| `EcIndex` / `EcDist` | The number of the shard this drive holds / the mapping from drive order to shard numbers |
| `CSumAlgo` | The per-block hash scheme (1) |
| `PartNums` / `PartSizes` / `PartASizes` | Part numbers / stored sizes / original sizes (they differ when compressed) |
| `Size` / `MTime` | Stored size / modification time (ns) |
| `MetaSys` | Internal information (`x-minio-internal-inline-data`, `X-Minio-Internal-compression` and so on) |
| `MetaUsr` | `etag`, `content-type`, `cache-control`, `X-Amz-Meta-*`, `X-Amz-Tagging` (tags kept in query string form) |

### Data placement

- The part file on each drive repeats **`[32-byte hash][shard data]`** for each block.
  - The shard size is "block size ÷ number of data shards", rounded up.
  - Only the last block is shorter.
  - Inline data has the same form.
- The data shards are simply the original block split in order. So when all drives are present, **the data is recovered just by putting the shards back in order, without any computation**.
- The parity matched the values computed with the default settings of `klauspost/reedsolomon.New(data shards, parity shards)`. Missing shards can be recovered with this library.

### Verification results

| Layout | Objects recovered | Items compared | Result |
|---|---|---|---|
| 1 drive (`xl-single`) | 16/16 | MD5, size, ETag, Content-Type, tags, modification time, versions, delete markers | All match |
| 4 drives (EC 2+2), all drives present | 16/16 | Same as above | All match |
| 4 drives (EC 2+2), two data shards lost | A 10MB object | Match with parity (11/11 blocks), MD5 after recovery | Match |
| Recomputing a multipart ETag | 4 parts | `md5(md5 of each part)-4` | Match |
| Bucket settings, IAM format, server settings | 4 | Extracted and inspected | Readable (fields such as `LifecycleConfigXML` and `EncryptionConfigXML` were present) |
| Compression (S2) | Observation only | Checked the record of the scheme and the original size | Decompression not verified |

## Unknowns and risks

| Item | Details | Mitigation |
|---|---|---|
| Per-block hash | Matched none of SHA-256, BLAKE2 or SHA3. It appears to be keyed HighwayHash, and the key cannot be known without looking at the source | Verify the whole object with the ETag (MD5). On EC layouts, identify corrupted shards by consistency with parity |
| **Differences between format versions** | Only v1.3 was observed. Older MinIO (earlier xl.meta versions, `xl.json` from around 2020 and before, FS mode from before 2022) has not been examined | **The actual version of the in-house MinIO needs to be checked** (looking at a single file on disk is enough) |
| Encryption (SSE-S3 / SSE-KMS / SSE-C) | Not examined. It needs the KMS key or the user's key | Report encrypted objects as "cannot be rescued" |
| Decompression | S2 is a public format, and a BSD-licensed library exists | Implement decompression and verify it |
| Multiple sets and pools | Only one set was observed | Split the drives into sets with `sets` in `format.json` and scan every set; then no placement computation is needed |
| IAM users | The test environment had no users this time. Newer MinIO may encrypt them with the root key | Examine separately |
| Data from interrupted writes or repairs | The contents of `.minio.sys/tmp` and the handling of multipart uploads stopped midway have not been examined | Exclude them from reading and print a warning |

## Legal considerations

- This analysis only observed files and did not refer to MinIO's source code. Such analysis for the purpose of interoperability may be permissible, but **it will be reviewed by a patent attorney or lawyer before it ships in a product**.
- The implementation will be based only on this report and the observations. Implementers (human or AI) will continue to be kept away from MinIO's source.
- Both libraries planned for use have permissive licenses.
  - `klauspost/reedsolomon`: MIT
  - `klauspost/compress`: BSD-3
- However, Pinion has a policy that "the core is written with the standard library only". It must be decided whether to make an exception for the rescue tool alone, or to implement Reed-Solomon and S2 in-house.

## Proposal: `pinion recover-minio` (a read-only rescue and migration tool)

```console
$ pinion recover-minio plan  /mnt/minio1 /mnt/minio2 /mnt/minio3 /mnt/minio4    # diagnose the format, the set layout and what can be rescued
$ pinion recover-minio run   /mnt/minio{1...4} local --versions all --preserve-mtime
```

- It opens MinIO's drives read-only and imports them into Pinion. It imports:
  - buckets and objects
  - metadata and tags
  - **the original modification times**
  - **all versions** (once Pinion supports versioning)
  - bucket settings
- Verification uses the ETag (MD5). On EC layouts, data can be recovered even with drives missing, as long as as many drives as there are data shards remain.
- The original modification time cannot be set through the S3 API, so Pinion's internal import path (writing directly to the storage layer) is used.
- Estimate: 4–6 weeks for 1–2 people (P1–P2).
  1. Write a specification of the format
  2. Implement it in Go
  3. Check compatibility with older MinIO versions
  4. Implement decompression
  5. Get the legal review

## Next steps

1. **Check the xl.meta version of the in-house MinIO**: whether any one xl.meta on the disks of `.16` and `.17` can be looked at.
2. **Consult legal**: whether a compatible tool built through analysis may ship as a product.
3. **Decide the policy on dependencies**: whether to allow external libraries for the rescue tool alone.
