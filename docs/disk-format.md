# Single-drive on-disk format (format v3; v4 while the meta log is in use; v5 with the pack store)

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
  buckets/bkt-<name>/index/                       key index (v3); on a v5 drive also the metadata of pack keys
```

- **Source of truth**: `meta.json`. The index is a copy that can be rebuilt from it. On a v5 drive a pack key has no directory: its `meta.json` is a record in the index's log, which is then the source of truth for that key (see [Pack store](#pack-store-format-v5)).
- **Inline data**: a single-part object of at most `PINION_INLINE_MAX` bytes (default 32 KiB) is stored inside `meta.json` instead of a `d-<id>` file. Its version has `"inline"` (the stored bytes, base64) and `"inlineCrc"` (their CRC-32C in hex); its one part has an empty `"file"`. A write then creates one file instead of two and fsyncs once instead of twice, and a read opens no data file. A version that would take the inline data of a key above 1 MiB goes to a data file instead.
- **`meta.json` versions**: each `meta.json` is written in the oldest version that describes it, so it stays readable by older builds where possible. Older builds refuse a newer version (an unsupported format).
  - `"v":4` when a version's shard files (erasure sets) use the CRC-32C block hash: its `"ec"` has `"hash":"crc32c"`. Set `PINION_BITROT_HASH=sha256` to keep writing SHA-256 shard files while older builds may still read the drives.
  - `"v":3` when a version holds inline data. Set `PINION_INLINE_MAX=0` to keep writing data files while older builds may still read the drive.
  - `"v":2` otherwise.
- **Shard files** (erasure sets): every block of a `d-<id>` file is preceded by the hash of that block, 4 bytes for CRC-32C (little endian) or 32 bytes for SHA-256 (no `"hash"` in `"ec"`, objects written before CRC-32C). An object keeps its hash when it is healed or its metadata changes; moving it to another pool rewrites it with the target's hash.
- **`lowerHidden`**: a mark in `meta.json` that says this key replaced or hid a MinIO key below it. With this mark the file is kept even when it has no versions (a "hiding mark"; it is not shown in listings).

## Key index (`index/`, `internal/storage/kindex`)

The list of a bucket's keys (key, size, ETag, modification time, version ID, Content-Type, user metadata, tags) is kept on disk in sorted form. This makes two things independent of the number of keys:

- Startup does not have to reread every `meta.json`.
- Memory use does not grow in proportion to the number of keys.

| File | Contents |
|---|---|
| `manifest.json` | The list of live runs (oldest first), the totals of keys and bytes, and the next number. Version 2 (pack store) adds where recovery starts and the log's segments (see below) |
| `run-<number>.idx` | Entries sorted by key, split into blocks of about 64KiB, each with a CRC32C. At the end: the first key of each block, a Bloom filter (10 bits per entry), the count and a CRC. Run version 2 (pack store) adds to each entry its sequence number and, for a pack key, the location of its record in the log |
| `wal-<number>.log` | The keys changed since the last flush. A plain segment holds key names (each with its length, the key and a CRC32C). A meta log segment starts with `PNMLOG1\n` and holds records of a kind, a key and a payload, each with its length and a CRC32C (see below). A pack segment starts with `PNPACK1\n` (see below) |

### Writes

1. Before the write, the key's name is appended to the WAL (and fsynced when `Fsync` is on). Concurrent writers share one fsync (group commit).
2. `meta.json` is written (fsynced on its own).
3. The change is applied to the in-memory table.
4. When the in-memory table exceeds 250,000 entries, it is flushed as a new run file, and the WALs before it are deleted.

### Meta log (Linux, with fsync)

On Linux with fsync on, the WAL record carries the change itself, so a small write needs one shared fsync instead of two. `PINION_META_LOG=off` turns it off.

| Record | Meaning |
|---|---|
| `F` | The key's new `meta.json` (up to 256 KiB; small objects are inside it) |
| `G` | The key's `meta.json` is removed |
| `R` | CRC32C and length of a larger `meta.json`, written and fsynced on its own with its directories |
| `A` | The key's previous record did not happen (its writer failed after logging it) |
| `K` | The key changed and its `meta.json` on disk is current |

- **Writes**: the record is appended and the group commit returns; then `meta.json` is written without its own fsync, and the write is acknowledged. Data files moved into the key's directory (larger objects) are made durable first by syncing the directory.
- **Checkpoint**: every 30 seconds or 256 MiB of records, the current segment is closed. Once the writers of the older segments are done, the file system is synced (`syncfs`) and those segments are rewritten as plain key segments. The sync can take minutes on a busy volume (it writes back every dirty page of the file system); writers do not wait for it, and a sync of 10 seconds or more is logged.
- **Stop**: a stop runs a last checkpoint, but waits at most 5 seconds for its sync (a background checkpoint still waiting is abandoned). If the sync does not finish in time, the segments stay as they are and the next start replays them: nothing is lost.
- **Replay**: when a bucket's index opens, before anything reads `meta.json` (and before a rebuild), the meta log is replayed. For each key the last record that was not aborted decides: `F` rewrites `meta.json` if it differs (and removes data files it does not reference), `G` removes the key, `R` is checked against the file (if it did not land, the record before it decides). The opening does not wait for a sync: the replayed segments stay, and the next checkpoint syncs and rewrites them. (A server without the meta log syncs and rewrites them at once.)
- **Format v4**: while a server uses the meta log, `format.json` says version 4, and it goes back to 3 after a stop whose last checkpoint finished. Builds without the replay refuse a v4 drive, so after a crash only a build that replays the log opens it.

### Merges

- When 4 runs of about the same size have accumulated, they are merged into one in the background.
- A merge that includes the oldest run drops deletion marks.
- The amount rewritten grows only logarithmically with the number of keys.

### Reads

- **Looking up one key**: the in-memory table, then the runs (newest first; the Bloom filter narrows them down, and only one block is read).
- **Building a listing**: a k-way merge of everything. For the same key the newer entry wins, and deletion marks hide older entries.

### After a failure

- The meta log, if any, is replayed first (see above).
- Then only the keys named in the WAL are applied, after rereading their `meta.json`. A truncated tail of the WAL is ignored.
- When the index is corrupt or missing (written by v2), the bucket is scanned once to rebuild it.

### File handling

Run files and WALs are open only while they are read or written. Because they are not kept open, old runs can be deleted after a merge, even on Windows.

## Pack store (format v5)

`PINION_PACK=on` keeps the metadata of new small keys in the key index's log instead of a directory and `meta.json` per key. A write of such a key appends one record and shares the log's group commit: no directory, no file, no rename, and nothing for the file system sync to write back. It applies to every bucket of the drive.

- **Pack keys**: a key created while the setting is on, whose versions are all inline or delete markers (no data file) and whose `meta.json` is at most 256 KiB. The takeover of MinIO creates pack keys the same way.
- **File keys**: every key that existed before (they are never rewritten) and every key that needs a data file or a larger `meta.json`. They keep their directory and `meta.json`, and log their changes as the meta log does.
- **One way**: a pack key that later needs a data file or a larger `meta.json` becomes a file key (its directory is created and the log says so). A file key never becomes a pack key.
- **Deleting** a pack key appends a deletion record; a key that hides a MinIO key below it keeps a record with `lowerHidden` instead.
- **Converting an index**: when a bucket's index first opens on a v5 drive, its WAL is recovered as before (a meta log replayed and synced) and removed, and the manifest becomes version 2. Its runs stay as they are (version 1); no key is scanned or rewritten.

### The log

Each segment starts with `PNPACK1\n`. A record is

```
[u32 length][kind, uvarint LSN, uvarint key length, key, payload][u32 CRC32C of what is between]
```

| Record | Meaning |
|---|---|
| `P` | The key's `meta.json` (a pack key) |
| `F` | The key's new `meta.json` (a file key; the file is written as well) |
| `R` | CRC32C and length of a larger `meta.json` of a file key, written and synced with its directories |
| `G` | The key is deleted |
| `g` | A `G` the garbage collector copied |
| `A` | The record with the given LSN did not happen (its writer failed after logging it) |
| `K` | A file key changed and its `meta.json` on disk is current |

- **LSN**: every record of a bucket's index has a sequence number that only grows. For each key the record with the highest LSN decides, wherever it sits in the log; a copy keeps the LSN of the original.
- **Segments**: a new segment starts once the current one passes 256 MiB. Segments are never rewritten; only the garbage collector deletes one. A new segment's directory entry is synced.
- **Runs** (version 2) hold, for every key, its LSN and, for a pack key, the segment, offset and length of its record. A merge keeps the entry with the higher LSN. Version 1 runs stay readable.
- **Manifest** (version 2):
  - `walFrom`: the first segment the runs do not cover.
  - `replayFrom`: the first record whose file changes (`F`, `R`, `G` of a file key) may not be durable yet.
  - `lsn`: the highest LSN given out.
  - `segs`: per segment its lowest LSN of a dead pack record (`min`), the bytes of the pack records the index points to (`live`) and of the deletions it must keep (`tomb`).

### Writes, checkpoints and reads

- **Pack key**: the `P` record is appended, the group commit makes it durable, and the index points to it. Nothing else is written.
- **File key**: as with the meta log (an `F` or `R` record, then `meta.json`). With fsync but without the meta log (not Linux, or `PINION_META_LOG=off`), the writer also syncs the file and its directories itself, so the log does not depend on a file system sync.
- **Checkpoint**: every 30 seconds or 256 MiB of records. If `F`, `R` or `G` records were logged since the last one, the file system is synced (`syncfs`); then `replayFrom` moves past the records it covers. Segments are not rewritten, and a log of pack writes only needs no file system sync.
- **Reads**: the index gives the record's location; the record is read and its CRC checked against the key. A record the garbage collector moved meanwhile is looked up again.

### Recovery

- The manifest is read first. The log is read from the earlier of `walFrom` and `replayFrom`.
- For each key the record with the highest LSN that was not aborted decides:
  - `P`: the index points to it.
  - `F`: `meta.json` is rewritten if it differs (after `replayFrom`), and the index reads it.
  - `R`: checked against the file; if it did not land, the record before it decides.
  - `G`: the key is removed.
  - none left: the entry in the runs stands.
- **Rebuild**: only when the manifest is missing or corrupt (other errors, such as a permission error or too many open files, are reported, not rebuilt). The segments are read and the key directories scanned, and both are sorted on disk in chunks of 262,144 entries, then merged, so the memory does not grow with the number of keys. For a key in both, the file wins; deletions keep deleted keys deleted.

### Garbage collection

Every minute, a segment whose live pack records and needed deletions take less than half of it is collected: its live `P` records and needed deletions are copied, with their LSNs, to the current segment, the copies are made durable, the index points to them, and the old segment is deleted.

- A deletion is needed while an older segment that may hold a dead record of its key remains (a rebuild would bring the key back otherwise). Once every segment before it is gone, it is dropped.
- When the needed deletions exceed both 64 MiB and a tenth of the live pack records, the oldest segment is collected even if it is mostly live, so the deletions before it can go.
- A record is copied only if the index still points to it, and the copy and the index change happen under the log's lock, so a write of the same key either comes before (the record is dead and stays behind) or after (it wins by its higher LSN).
- The collector copies at most 16 MiB per second.

## Format versions

- Format v3 is upgraded from v2 once, when the drive is opened. The upgrade cannot be undone.
- Older Pinion builds that only know v2 refuse to open a v3 drive. This prevents them from writing without updating the index and getting out of sync.
- Format v4 marks a drive whose WAL may hold meta log records (a server with the meta log is running, or stopped before its last checkpoint finished). It goes back to v3 after a stop whose last checkpoint finished, so earlier v3 builds still open the drive then. On a busy volume where the sync does not finish in 5 seconds, a start with `PINION_META_LOG=off` replays the log, waits for the sync and sets v3.
- Format v5 marks a drive with pack keys (or that has had `PINION_PACK=on` once). It is set before any index converts and stays for good: a stop does not lower it, and builds before the pack store refuse the drive. A v5 drive reads, recovers and collects its pack keys whatever `PINION_PACK` says; `PINION_PACK=off` only stops making new pack keys. The file keys of a converted drive stay as they were.
