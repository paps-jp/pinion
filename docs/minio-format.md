# MinIO's on-disk format (observation notes)

These are notes from examining the files MinIO writes, so that Pinion can read the drives of a stopped MinIO directly. **MinIO's source code was not read** (rule 1 of AGENTS.md).

The method was as follows.

1. Run the public MinIO image in Docker.
2. Write objects with known content over the S3 API.
3. Observe the written files from the outside.

The procedure is in `scripts/minio-observe.sh`, and the objects written (the corpus) are defined in `internal/minioformat/corpus_test.go`. The drive contents captured by the observation are kept in `internal/minioformat/testdata/corpus.tar.gz`. The tests of `internal/minioformat` check that decoding these contents gives the same result as reading them back over S3 (`manifest.json`).

- **Version observed**: `RELEASE.2026-08-04T00-00-00Z` (pgsty/minio, a community fork of MinIO)
- **Layouts**: 1 drive (`xl-single`), 4 drives (EC 2+2), 8 drives (EC 4+4)
- **What was written**:
  - Sizes: 0 bytes, 12 bytes, 100 KiB, 200 KiB, 3 MiB
  - Multipart (2 parts)
  - Japanese keys, keys with a hierarchy
  - User metadata, tags
  - A versioned bucket (3 versions and a delete marker; one whose latest version is a delete marker)
  - Bucket policy and tags
  - Standard headers (Cache-Control, Content-Disposition, Content-Encoding, Content-Language, Expires)
  - An Object Lock bucket (an object with GOVERNANCE retention and a legal hold)

The contents of this document apply to the version observed. Other versions may differ.

## Drive layout

```
<drive>/
  .minio.sys/format.json                      deployment and set layout (JSON)
  .minio.sys/buckets/<bucket>/.metadata.bin/  bucket settings (itself an object)
  .minio.sys/config/config.json/              server configuration (plaintext JSON without a KMS)
  .minio.sys/config/iam/                      IAM ("IAM" below; plaintext JSON without a KMS)
  .minio.sys/{tmp,multipart}/                 working area (not read by the import)
  <bucket>/<key...>/xl.meta                   object metadata (all versions)
  <bucket>/<key...>/<data-dir UUID>/part.N    data (when not inline)
```

- **Keys**: they map directly onto the directory hierarchy. `dir/nested/key.bin` is `obs/dir/nested/key.bin/xl.meta`.
- **What is an object**: a directory that contains `xl.meta` is an object.
- **Data directories**: the directory that each version's `DDir` (the data directory UUID) points to. It contains only files (`part.N`), so it does not appear in the key listing.
- **Keys below keys**: MinIO accepts writing `a/b` below an existing key `a`, and returns it on GET. However, neither `a/b` nor `a/` appears in MinIO's listing (ListObjects). On disk, `a/b/xl.meta` sits next to `a/xl.meta`. The import includes these keys in the listing and moves them too, so that no data is lost.
- **Listing order**: S3 listings are in byte order of the keys (`a` < `a-b` < `a.b` < `a/b` < `a0`). Walking the directories naively returns `a/b` before `a-b`. So the import splits the directory `a` into two entries, "the key `a`" and "everything under `a/`", and sorts them so that the listing comes out in the right order (`WalkKeys`; it starts reading from a given position without collecting all keys).

### format.json

```json
{"version":"1","format":"xl","id":"<deployment ID>",
 "xl":{"version":"3","this":"<ID of this drive>",
       "sets":[["<drive ID>", ...]],"distributionAlgo":"SIPMOD+PARITY"}}
```

- **`format`**: `xl-single` for one drive, `xl` for several drives.
- **`sets`**: the drive IDs of each erasure set, in order. This order is called the "drive position".
- **The set of an object**: which set an object is placed in is determined by `distributionAlgo`. The import searches every set, so this calculation is not needed.

## xl.meta

```
"XL2 "  u16 major=1  u16 minor=3      (little-endian)
bin     metadata block (a sequence of MessagePack values)
uint32  checksum = low 32 bits of XXH64(metadata block, seed 0)
[inline data]  u8 format=1, followed by map{version ID string → bin}
```

- **Overall**: written in MessagePack (`msgpack.go`).
- **Checksum**: matched the value computed with the public XXH64 specification (`xxhash.go`).
- **Contents of the metadata block**:
  - Header version `3`, metadata version `3`, number of versions
  - Then, for each version, a pair of a header bin and a metadata bin
  - The order is **newest first**.
- **Version header**: an array of 7 elements.
  - `[version ID (16 bytes), modification time (ns), signature (4 bytes), type, flags, n1, n2]`
  - **Type**: 1 is an object, 2 is a delete marker.
  - **Flags**: 6 when inline, 2 when not inline.
  - **n1, n2**: `0, 1` on one drive, and `2, 2` and `4, 4` with EC. They look like the parity count and the data count, but they are not used for reading.
  - **Agreement between drives**: the header was the same on all drives (it does not include `EcIndex`). So it is used for majority voting between drives.
  - **Signature**: matched neither XXH64 nor CRC32 (unexplained). It is not needed for reading, however.
- **Version ID**: the null version is 16 zero bytes. In the inline data keys it is `"null"`.

### Version metadata (object: `Type: 1`)

```
{ "Type": 1,
  "V2Obj": { "ID", "DDir", "EcAlgo": 1, "EcM": data count, "EcN": parity count,
             "EcBSize": 1048576, "EcIndex": shard number of this drive (1-based),
             "EcDist": [shard number for each drive position], "CSumAlgo": 1,
             "PartNums", "PartETags": nil, "PartSizes", "PartASizes",
             "Size", "MTime", "MetaSys": {...}, "MetaUsr": {...} },
  "v": <integer> }
```

- **`MetaUsr`**: holds the S3 metadata, with the names as they are.
  - `etag`: without quotes. For multipart it has the form `…-2`.
  - `content-type`
  - `X-Amz-Meta-<name>`: upper and lower case as sent.
  - `X-Amz-Tagging`: the URL-encoded tags.
  - `cache-control`, `content-disposition`, `content-encoding`, `content-language`, `expires`: the standard headers (lower case).
  - `x-amz-object-lock-mode`, `x-amz-object-lock-retain-until-date` (RFC 3339 with milliseconds), `x-amz-object-lock-legal-hold` (`ON`): the Object Lock settings.
- **`MetaSys`**:
  - `x-minio-internal-inline-data: "true"`: means the data is inlined in xl.meta.
  - `X-Minio-Internal-actual-size`: a decimal string present for multipart objects.
  - **Not supported**: encrypted or compressed objects are assumed to be marked here, and the import does not handle them (the names of the markers have not been observed).
- **`PartSizes` and `PartASizes`**: the stored size and the original size. They were the same when the object was neither encrypted nor compressed.

### Delete marker (`Type: 2`)

`{"Type": 2, "DelObj": {"ID", "MTime", "MetaSys": {}}, "v": …}`

## Data (part.N and inline)

- **How blocks are split**:
  - A part is split into blocks of `EcBSize` (1 MiB).
  - Each block is split into `EcM` data shards. The size of one shard is ⌈block length / EcM⌉, and the remainder is padded with zeros.
  - The last block is shorter (for example, with 3 MiB + 123 bytes the last block is 123 bytes, and split in two it is 62 bytes each).
- **Shard files**: for each block, `[32-byte hash][shard chunk]`, one after another.
  - Example: on one drive with 3 MiB + 123 bytes, the file size is 3145851 + 4 × 32.
- **Hash (`CSumAlgo: 1`)**:
  - Matched none of SHA-256, SHA-512/256, MD5 and SHA-1.
  - It is thought to be a keyed hash (public material describes it as HighwayHash). The key is unknown, so **it is not verified**.
  - Instead, the correctness of the content is checked in these two ways.
    1. Recompute the parity and compare it with the shards (a single damaged shard is identified and repaired)
    2. Compare the ETag (MD5)
- **Shard placement**: the drive at drive position p holds shard `EcDist[p]`. `EcDist` was an order rotated per object (for example `[4 1 2 3]`).
- **Parity**:
  - Observed with known data. With data shards of 0x01 and 0x00, the parity matrix of the 2+2 layout was `[[3,2],[2,3]]`.
  - This is the same as the systematic form of a Vandermonde matrix over GF(2^8) (polynomial 0x11d), and it **matches** Pinion's `internal/erasure`.
  - With the 4+4 layout too, the parity of every object matched.
- **Inline data**:
  - Small objects are placed at the end of each drive's xl.meta, in the same form as that drive's shard file.
  - In the observation, a shard of 100 KiB per drive was inlined, and one of 200 KiB was a separate file.
  - A 0-byte object has no data.

## Bucket settings (.metadata.bin)

`.minio.sys/buckets/<bucket>/.metadata.bin` is stored in the same form as a regular object (bucket name `.minio.sys`, key `buckets/<bucket>/.metadata.bin`).

- **Structure of the content**: `u16 format=1, u16 version=1` (little-endian), followed by a MessagePack map.
- **Values held**: `Name`, `Created`, `LockEnabled`
- **Configuration documents**: `PolicyConfigJSON`, `LifecycleConfigXML`, `VersioningConfigXML`, `ObjectLockConfigXML`, `TaggingConfigXML`, `EncryptionConfigXML`, `NotificationConfigXML`, `ReplicationConfigXML`, `QuotaConfigJSON`, `BucketTargetsConfigJSON` and others.
  - They hold **the S3 XML and JSON as they are**. Settings that are not configured are empty bins.
- **Times**: `*UpdatedAt` and `Created` are extension type 5, with 12 bytes of content (8 bytes of seconds + 4 bytes of nanoseconds, big-endian).

Since they are plain S3 XML, they can be passed as they are to Pinion's S3 API to set them again.
- A bucket created with Object Lock enabled has `LockEnabled` true, and `ObjectLockConfigXML` contains `<ObjectLockEnabled>Enabled</ObjectLockEnabled>`. The versioning XML stayed empty (it is read as: if there is Object Lock, versioning is enabled).

## IAM (.minio.sys/config/iam)

Observed on MinIO without a KMS (RELEASE.2025-09-07 and earlier versions). Each item is an object inside `.minio.sys`, and its content is plaintext JSON.

- **Users**: `config/iam/users/<name>/identity.json` is `{"version":1,"credentials":{"accessKey":…,"secretKey":…,"status":"on"},"updatedAt":…}`, and `config/iam/policydb/users/<name>.json` is `{"version":1,"policy":"readwrite,diagnostics",…}` (policy names separated by commas).
- **Service accounts**: `config/iam/service-accounts/<access key>/identity.json`. `credentials` has `accessKey`, `secretKey`, `sessionToken`, `expiration` (`1970-01-01T00:00:00Z` for no expiry), `status` (`on`/`off`), `parentUser` and `name`, and older ones also have `claims`.
  - `sessionToken` is a JWT (HS512), and its payload (the second part) contains `accessKey`, `parent` and `sa-policy`. When `sa-policy` is `embedded-policy`, `sessionPolicy` contains the policy document in base64, which narrows the parent's rights further. When it is `inherited-policy`, the rights are exactly the parent's.
  - After the policy of a service account was changed, the JWT payload had the new policy, while `sessionPolicy` in `credentials.claims` still had the old one. Pinion reads the JWT payload first and uses `claims` only when that cannot be read. The signature is not checked (the file itself is trusted).
  - For a service account whose parent is root, `parentUser` is MinIO's root access key.
  - Root's service accounts had no `policydb` entries.
- **Other**: `config/iam/format.json`.

At every start, `--minio-takeover` imports the users and service accounts into Pinion's IAM (`internal/minioformat/iam.go`, `internal/server/server.go`). If Pinion already has the same access key, it is left alone. Entries whose `sa-policy` is unknown, whose embedded policy cannot be read, or whose parent is not on Pinion are not imported, so that they do not get broader rights than before.

## Import

`pinion migrate import DRIVE... TARGET` reads this format and imports it into Pinion (section 7 of [migration-from-minio.md](migration-from-minio.md)). `internal/minioformat.Backend` acts as a read-only `storage.SetBackend`, and `migrate run` reads it through Pinion's S3 API.

## Unknowns and out of scope

| Item | Status |
|---|---|
| Key of the block hash | Unknown. Parity and ETag are checked instead |
| Signature of the version header | Unknown (not needed for reading) |
| IAM groups, custom policies, IAM encrypted with a KMS | Not observed |
| Objects encrypted with SSE, compressed objects | Not observed. Reads return `ErrUnsupported`; move them with `migrate` over S3 |
| Multipart uploads in progress (`.minio.sys/multipart`) | Not imported |
| Older formats (`xl.json`, xl.meta before 1.3) and other versions | Not observed. Reads return `ErrUnsupported` |
| Multiple server pools | Not observed (expected to be readable through each drive's format.json) |
| Replication status | Not observed |
