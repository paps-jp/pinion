# Single-drive on-disk format (format v3)

This is what Pinion running on one drive (`pinion server /data`) writes to the data directory. The multi-drive erasure coding format is a separate one (`internal/storage/erasure`).

```
<data>/
  .pinion.sys/format.json                         {"format":"pinion","version":3,...}
  .pinion.sys/tmp/                                temporary files of writes in progress (removed at startup)
  .pinion.sys/multipart/<uploadId>/               parts of multipart uploads in progress
  .pinion.sys/config/                             IAM, KMS, replication, approvals and other settings
  .pinion.sys/takeover.json                       state while taking over MinIO (--minio-takeover)
  buckets/bkt-<name>/bucket.json                  bucket settings
  buckets/bkt-<name>/objects/<h2>/<sha256(key)>/meta.json    every version of a key (newest first)
  buckets/bkt-<name>/objects/<h2>/<sha256(key)>/d-<id>       data (one file per part; none for inline data)
  buckets/bkt-<name>/index/                       key index (v3)
```

- **Source of truth**: `meta.json`. The index is a copy that can be rebuilt from it.
- **Inline data**: a single-part object of at most `PINION_INLINE_MAX` bytes (default 32 KiB) is stored inside `meta.json` instead of a `d-<id>` file. Its version has `"inline"` (the stored bytes, base64) and `"inlineCrc"` (their CRC-32C in hex); its one part has an empty `"file"`. A write then creates one file instead of two and fsyncs once instead of twice, and a read opens no data file. A version that would take the inline data of a key above 1 MiB goes to a data file instead.
- **`meta.json` versions**: `"v":3` when a version holds inline data, `"v":2` otherwise, so metadata without inline data stays readable by older builds. Builds before inline data refuse a v3 `meta.json` (an unsupported format). Set `PINION_INLINE_MAX=0` to keep writing v2 while older builds may still read the drive.
- **`lowerHidden`**: a mark in `meta.json` that says this key replaced or hid a MinIO key below it. With this mark the file is kept even when it has no versions (a "hiding mark"; it is not shown in listings).

## Key index (`index/`, `internal/storage/kindex`)

The list of a bucket's keys (key, size, ETag, modification time, version ID, Content-Type, user metadata, tags) is kept on disk in sorted form. This makes two things independent of the number of keys:

- Startup does not have to reread every `meta.json`.
- Memory use does not grow in proportion to the number of keys.

| File | Contents |
|---|---|
| `manifest.json` | The list of live runs (oldest first), the totals of keys and bytes, and the next number |
| `run-<number>.idx` | Entries sorted by key, split into blocks of about 64KiB, each with a CRC32C. At the end: the first key of each block, a Bloom filter (10 bits per entry), the count and a CRC |
| `wal-<number>.log` | The names of the keys changed since the last flush (each with its length, the key and a CRC32C) |

### Writes

1. Before the write, the key's name is appended to the WAL (and fsynced when `Fsync` is on).
2. `meta.json` is written.
3. The change is applied to the in-memory table.
4. When the in-memory table exceeds 250,000 entries, it is flushed as a new run file, and the WALs before it are deleted.

### Merges

- When 4 runs of about the same size have accumulated, they are merged into one in the background.
- A merge that includes the oldest run drops deletion marks.
- The amount rewritten grows only logarithmically with the number of keys.

### Reads

- **Looking up one key**: the in-memory table, then the runs (newest first; the Bloom filter narrows them down, and only one block is read).
- **Building a listing**: a k-way merge of everything. For the same key the newer entry wins, and deletion marks hide older entries.

### After a failure

- Only the keys named in the WAL are applied, after rereading their `meta.json`. The WAL's contents themselves are not trusted, so a truncated tail is ignored.
- When the index is corrupt or missing (written by v2), the bucket is scanned once to rebuild it.

### File handling

Run files and WALs are open only while they are read or written. Because they are not kept open, old runs can be deleted after a merge, even on Windows.

### Format versions

- Format v3 is upgraded from v2 once, when the drive is opened. The upgrade cannot be undone.
- Older Pinion builds that only know v2 refuse to open a v3 drive. This prevents them from writing without updating the index and getting out of sync.
