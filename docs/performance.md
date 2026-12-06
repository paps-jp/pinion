# Measuring performance

Pinion's performance is measured at three layers. Measure before and after a change on the same machine, and show the difference in numbers (AGENTS.md).

| Layer | What it measures | Location |
|---|---|---|
| Components | Reed–Solomon, reading and writing shards (including hashing), SigV4 verification | `internal/erasure/bench_test.go`, `internal/auth/bench_test.go` |
| Backends | PUT / GET / degraded GET / HEAD / LIST on a single drive and on an erasure set (by size, with and without fsync). Both use the same workloads | `internal/storage/storagebench`, each backend's `bench_test.go` |
| S3 requests | End to end through the HTTP handler, signature verification, body checks, the backend and the response | `internal/s3/bench_test.go` |
| Load tests | Parallel load on a real server with warp (also gives the latency distribution) | `scripts/bench.sh` |
| Comparison | The same warp load on Pinion and other S3-compatible servers, one after another on one machine | `scripts/bench-compare.sh`, the `bench` workflow |

## How to run

```sh
# Go benchmarks (run with -count 6 and compare with benchstat)
go test -run '^$' -bench . -benchmem -count 6 \
  ./internal/erasure/ ./internal/auth/ ./internal/storage/disk/ ./internal/storage/erasure/ ./internal/s3/ > new.txt
go run golang.org/x/perf/cmd/benchstat@latest old.txt new.txt

# Only some of them
go test -run '^$' -bench 'Set/Put/4KiB' -benchmem ./internal/storage/erasure/
PINION_BENCH_DRIVES=8 go test -run '^$' -bench Set -benchmem ./internal/storage/erasure/   # 8 drives (EC 4+4)
PINION_BENCH_DRIVES=4 go test -run '^$' -bench S3 -benchmem ./internal/s3/               # an erasure set through S3
PINION_BENCH_FSYNC=0  go test -run '^$' -bench S3 -benchmem ./internal/s3/               # without fsync

# warp (Docker; builds an image from this checkout)
scripts/bench.sh
DRIVES=4 scripts/bench.sh
DURATION=1m CONCURRENT=64 WORKLOADS="put:4KiB get:1MiB" scripts/bench.sh
TARGET=host:9000 ACCESS_KEY=... SECRET_KEY=... scripts/bench.sh   # an existing server (for comparison)
scripts/bench-compare.sh   # the same load on Pinion and other servers (see "Comparing with other servers")
```

- warp only runs the public `minio/warp` image (pinned to v1.3.1); its source is not used.
- Results go to `bench-results/<date and time>/` (ignored by git). Each workload has a summary (`.txt`) and warp's data (`.json.zst`), and `warp cmp` compares two runs (see the comment at the top of `scripts/bench.sh`).
- CI runs every benchmark once to check that none is broken (it does not measure times).
- **Watch your free disk space.** By default warp writes 2,500 objects before get and mixed (39 GiB at 16 MiB, about twice that on an erasure set). On Docker Desktop this goes into the virtual disk file, which does not shrink by itself when the data is deleted. `scripts/bench.sh` therefore limits the prepared data of get, stat, list and mixed to `PREP_GIB` per workload (default 2 GiB). It also stops when the free space on the disk that holds the results drops below `MIN_FREE_GIB` (default 30 GiB). PUT writes at full speed for `DURATION` (up to about 10 GiB in 30 seconds). Run large tests against a real server with `TARGET=...`.
- The Go benchmarks also write to a temporary directory (`%TEMP%` on C: on Windows). It is removed after each benchmark, but a 16 MiB PUT uses several GB per run.

### Reading the numbers

- The test drives are directories on the same disk. The erasure numbers show the cost of erasure processing and the OS's file operations, not the bandwidth of a layout with separate drives.
- On Windows, antivirus real-time protection steps in on every file creation, so small-object PUTs come out much slower than on Linux. Do not compare results from different machines or operating systems.
- Numbers with fsync depend heavily on the disk's write cache settings.

## Comparing with other servers

`scripts/bench-compare.sh` runs `scripts/bench.sh` against each server in turn, in Docker on the same machine, each with a fresh volume, and writes `report.md`: one row per workload, one column per server, the median over the rounds, the best of each row in bold. `go run ./scripts/benchreport DIR` rebuilds the report from the results.

```sh
scripts/bench-compare.sh                                  # every server, 1 drive, 1 round
DRIVES=4 ROUNDS=3 scripts/bench-compare.sh                # 4 drives (erasure coding), median of 3
TARGETS="pinion rustfs" CPUS=2 MEMORY=4g scripts/bench-compare.sh
```

| Target | Image (pinned in the script) | Setup |
|---|---|---|
| `pinion` | built from this checkout (or `PINION_IMAGE`) | `pinion server /data` |
| `pinion-base` | another build of Pinion (`PINION_BASE_IMAGE`; the workflow's `base` input builds it from a ref such as `main`) | `pinion server /data` |
| `silo` | `pgsty/minio` (SILO, the community fork of MinIO; MinIO itself no longer publishes images) | `server /data` |
| `rustfs` | `rustfs/rustfs` | `RUSTFS_VOLUMES=/data` |
| `garage` | `dxflrs/garage` | `--single-node --default-bucket`, replication factor 1, default metadata engine |
| `seaweedfs` | `chrislusf/seaweedfs` | `weed server -s3` (master, volume, filer and S3 in one process) |

- Only the released images are run, as with warp; the other servers' source is not used.
- Every server runs with its defaults. They do not promise the same things: whether a write is on disk (fsync) when the server answers, and how many copies it keeps, differ. Garage and SeaweedFS have no erasure coding over drives, so `DRIVES=4` leaves them out.
- Rounds run the servers in a rotated order, so that a slow spell of the machine does not fall on one server only.
- The `bench` workflow (Actions → bench → Run workflow) runs the comparison on a GitHub-hosted runner (4 CPUs, shared) and shows the report as the job summary; the warp data is the `bench-results` artifact. With `base` set to a ref, the run also builds Pinion from that ref and runs it as `pinion-base`: a change and the code before it are measured on the same runner. The runner's disk and neighbours vary from run to run: compare the servers within one run, and do not compare one run with another.

### Results (2026-12-06, 1 drive)

[bench run 47590120905](https://github.com/paps-jp/pinion/actions/runs/47590120905): a GitHub-hosted runner (Ubuntu 26.04, 4 CPUs, 16 GB of memory), 1 drive per server, 3 rounds of 20 s per workload, concurrency 20, no CPU or memory limits. Pinion v1.0.0-rc.17 (commit ff74e07). Median of the 3 rounds; objects/s below 1 MiB, MiB/s from 1 MiB; the best of each row in bold.

| Workload | Pinion | SILO (MinIO) RELEASE.2026-08-04 | RustFS 1.0.7 | Garage v2.6.0 | SeaweedFS 4.56 |
|---|---|---|---|---|---|
| PUT 4 KiB | **3,677** | 2,031 | 2,153 | 1,464 | 2,910 |
| PUT 1 MiB | 236 | 211 | 209 | 218 | **322** |
| PUT 16 MiB | 222 | 252 | 239 | 258 | **339** |
| GET 4 KiB | **12,959** | 6,704 | 10,699 | 3,665 | 5,612 |
| GET 1 MiB | **3,325** | 2,597 | 1,330 | 676 | 1,796 |
| GET 16 MiB | 510 | 480 | 505 | **759** | 420 |
| STAT 4 KiB | **15,885** | 8,459 | 11,020 | 6,889 | 9,352 |
| LIST 1 KiB | **106,675** | 45,997 | 56,833 | 29,974 | 66,570 |
| mixed 64 KiB | **5,025** | 4,241 | 3,333 | 2,002 | 4,193 |

- Pinion leads on small objects, on GET up to 1 MiB, on STAT, LIST and the mixed load: 1.2 to 2.3 times SILO.
- Large writes are its weak point: SeaweedFS writes 1 MiB and 16 MiB objects about 1.4 times faster, and Pinion is last on PUT 16 MiB. Garage reads 16 MiB objects about 1.5 times faster.
- The servers keep their defaults, so this is not speed at equal durability: they differ in whether a write is fsynced before the answer and in how many copies they keep.
- The table leaves out warp's request latencies: at concurrency 20 they do not agree with the throughput (12,959 GETs/s means about 1.5 ms per request, warp reports a median of 7.4 ms). They are in the job summary and the `bench-results` artifact.
- Erasure coding over 4 drives (`DRIVES=4`) has not been compared yet.

## Baseline (v1.0.0-rc.8, 2026-11-30)

- Machine: Intel Core i9-12900F (24 threads), 48 GB of memory, NVMe SSD, Windows 11
- Go benchmarks: run directly on Windows (NTFS, go1.27, `-count 1`)
- warp: against Pinion on Docker Desktop (a WSL2 Linux VM, ext4), 30 seconds, concurrency 20

### Components

| Benchmark | 2+2 | 4+2 | 8+4 | 12+4 |
|---|---|---|---|---|
| `CodecEncode` (1 MiB blocks) | 1,499 MB/s | 1,370 MB/s | 655 MB/s | 575 MB/s |
| `CodecReconstruct` (as many shards lost as there are parity shards) | 1,009 MB/s | 1,067 MB/s | 608 MB/s | 623 MB/s |
| `EncodeStream` (MD5 + RS + SHA-256, 64 MiB) | 355 MB/s | 391 MB/s | 245 MB/s | 263 MB/s |
| `DecodeStream` healthy | 1,235 MB/s | 1,098 MB/s | 1,049 MB/s | 958 MB/s |
| `DecodeStream` degraded | 576 MB/s | 573 MB/s | 387 MB/s | 398 MB/s |

| Benchmark | Time | Allocations |
|---|---|---|
| `VerifyHeader` (one SigV4 header signature verification) | 7.6 µs | 79 allocs / 5.9 KB |
| `SigningKey` (signing key derivation) | 2.6 µs | 29 allocs / 2.1 KB |

### Backends (per operation; PUT uses new keys)

| Workload | Single drive | Erasure 2+2 (4 drives) |
|---|---|---|
| PUT 4 KiB (with / without fsync) | 17.2 ms / 2.8 ms | 27.9 ms / 5.7 ms |
| PUT 1 MiB (with / without fsync) | 51 MB/s / 281 MB/s | 29 MB/s / 109 MB/s |
| PUT 16 MiB (with / without fsync) | 279 MB/s / 672 MB/s | 150 MB/s / 272 MB/s |
| PUT 4 KiB parallel (with fsync) | 3.1 ms | 7.2 ms |
| GET 4 KiB / 1 MiB / 16 MiB (one stream) | 189 µs / 2,530 MB/s / 2,962 MB/s | 430 µs / 600 MB/s / 881 MB/s |
| GET 1 MiB / 16 MiB (parallel) | 6,174 MB/s / 13,870 MB/s | 1,980 MB/s / 2,411 MB/s |
| GET 1 MiB / 16 MiB (one drive down) | — | 399 MB/s / 556 MB/s |
| Memory allocated by a 16 MiB GET | 5 KB | 33.9 MB |
| HEAD (parallel) | 29 µs | 112 µs |
| LIST 1000 keys (out of 10,000) | 309 µs | 148 µs |

### S3 requests (Go, from `internal/client` to an httptest server)

| Workload | Single drive | Erasure 2+2 |
|---|---|---|
| PUT 4 KiB (one stream / parallel) | 20.3 ms / 4.3 ms | 31.3 ms / 8.1 ms |
| PUT 16 MiB | 135 MB/s | 99 MB/s |
| GET 4 KiB (parallel) | 203 µs | 272 µs |
| GET 16 MiB (parallel) | 1,436 MB/s | 990 MB/s |
| HEAD (parallel) | 166 µs | 189 µs |
| LIST 1000 keys | 8.3 ms (56,700 allocations) | 7.3 ms |

### warp (Pinion on Docker, concurrency 20)

| Workload | 1 drive | 4 drives (EC 2+2) |
|---|---|---|
| PUT 4 KiB | 766 obj/s (p50 25.6 ms, p99 81.5 ms) | 222 obj/s (p50 73.2 ms, p99 197 ms) |
| PUT 1 MiB | 264 MiB/s (p50 70 ms) | 59 MiB/s (p50 312 ms) |
| PUT 16 MiB | 347 MiB/s | 149 MiB/s |
| GET 4 KiB | 22,917 obj/s (p50 0.6 ms, p99 3.2 ms) | 12,621 obj/s (p50 1.3 ms, p99 4.3 ms) |
| GET 1 MiB | 4,593 MiB/s | 1,579 MiB/s |
| GET 16 MiB | 4,501 MiB/s | 1,388 MiB/s |
| STAT 4 KiB | 35,358 obj/s | 23,655 obj/s |
| LIST | 341,830 obj/s | 281,264 obj/s |
| MIXED 64 KiB (GET rate) | 708 obj/s | 429 obj/s |

## What the baseline shows

Candidate improvements and the benchmarks that confirm them. (Done) marks the ones addressed in "Improvement log" below.

| Observation | Evidence | Benchmark to confirm |
|---|---|---|
| (Done) Erasure writes spend more time around the encoding than in it. RS encoding alone runs at 0.6–1.5 GB/s, but the stream with MD5 and SHA-256 runs at 0.25–0.39 GB/s, and the writes to all drives happen one after another in a single goroutine | The gap between `CodecEncode` and `EncodeStream` | `EncodeStream`, `Set/EC*/Put/*`, warp `put` |
| (Partly done) RS encoding itself slows down as parity grows (655 MB/s at 8+4), because of a loop that looks up a table one byte at a time | `CodecEncode` | `CodecEncode`, `CodecReconstruct` |
| (Partly done) With 4 drives, PUT 1 MiB drops to 1/4.5 and GET 16 MiB to 1/3.2 | The gap between 1 and 4 drives in warp | warp `DRIVES=4` |
| (Done) Erasure GET does not reuse buffers (a 16 MiB GET allocates 33.9 MB) | B/op of `Set/EC*/Get/16MiB` | Same |
| (Done) Signing key derivation takes 35% of SigV4 verification (it can be cached per date and region) | `SigningKey` and `VerifyHeader` | `VerifyHeader` |
| Erasure HEAD is 4 times slower than on a single drive (it reads and compares `meta.json` on every drive) | `Set/*/Stat` | `Set/*/Stat`, warp `stat` |
| LIST through S3 takes 27 times as long as in the backend (generating and parsing XML; the client-side parsing is counted in the same process) | `Set/List/1000` and `S3/List/1000` | `S3/List/1000` |
| A small PUT with fsync takes 17 ms on one stream. In parallel, group commit brings it down to 3 ms per request | `Put/4KiB/fsync` and `PutParallel` | Same |
| GET with one drive down runs at 60–70% of the healthy speed | `GetDegraded` and `Get` | `GetDegraded` |

## Improvement log

### 2026-11-30: parallel erasure reads and writes, SigV4 signing key cache

(The warp runs this time used the script from before the limit on prepared data, so preparing get-16MiB wrote 39–78 GiB per run.)

Changes:

- Erasure writes: each drive gets its own goroutine, and the shards' SHA-256 and writes run in parallel. Reading, MD5 and encoding of the next blocks proceed at the same time (up to 3 blocks ahead). Block buffers are reused with `sync.Pool`.
- Erasure reads: the shards needed for a block are read and verified in parallel, and the next block is decoded ahead in the background. Buffers are reused, and the data shards are returned without copying.
- Reed–Solomon: shards are processed 16 KiB at a time (all inputs are added in while the output stays in L1), and shards of 64 KiB or more are split across up to 8 goroutines. Additions with coefficient 1 are 8-byte XORs. Multiplication stays a loop that looks up a table one byte at a time (an 8-byte version measured slower).
- SigV4: up to 4096 signing keys (determined by the date, region, service and secret key) are cached.

The on-disk format does not change. The Go benchmarks are the medians of `-count 5–6` compared with benchstat; warp is a single run each (30 seconds).

| Benchmark | Before | After | Difference |
|---|---|---|---|
| `VerifyHeader` | 7.68 µs / 79 allocs | 4.86 µs / 51 allocs | −37% |
| `CodecEncode` 2+2 / 8+4 | 1.44 GiB/s / 614 MiB/s | 5.07 GiB/s / 2.37 GiB/s | 3.5x / 3.9x (from parallelism; unchanged on 1 CPU) |
| `EncodeStream` 2+2 / 8+4 | 323 / 239 MiB/s | 830 / 787 MiB/s | 2.6x / 3.3x, allocations −89–97% |
| `DecodeStream` 4+2 healthy / degraded | 1.06 GiB/s / 501 MiB/s | 4.27 GiB/s / 2.08 GiB/s | 4.0x / 4.1x, allocations −99.9% |
| `Set/EC2+2/Put/1MiB` (with / without fsync) | 21.9 / 81.3 MiB/s | 82.4 / 144 MiB/s | 3.8x / 1.8x |
| `Set/EC2+2/Put/16MiB` (with / without fsync) | 114 / 231 MiB/s | 204 / 569 MiB/s | 1.8x / 2.5x |
| `Set/EC2+2/Put/4KiB/fsync`, `PutParallel/4KiB` | 10.4 ms, 7.85 ms | 28.6 ms, 7.44 ms | No significant difference (fsync varies widely) |
| `Set/EC2+2/Get/1MiB` / `16MiB` | 414 / 706 MiB/s | 1,225 / 1,865 MiB/s | 3.0x / 2.6x |
| `Set/EC2+2/GetParallel/16MiB` | 2.10 GiB/s | 5.50 GiB/s | 2.6x |
| `GetDegraded/16MiB` | 601 MiB/s | 1,812 MiB/s | 3.0x |
| `S3/Put/1MiB` (4 drives) | 22.5 MiB/s | 65.5 MiB/s | 2.9x |
| `S3/Put/16MiB` (4 drives) | 109 MiB/s | 115 MiB/s | No significant difference |
| `S3/Get/16MiB` / `GetParallel/16MiB` (4 drives) | 491 MiB/s / 1.07 GiB/s | 865 MiB/s / 1.63 GiB/s | 1.8x / 1.5x |
| warp GET 1 MiB / 16 MiB (4 drives) | 1,579 / 1,388 MiB/s | 2,843 / 2,667 MiB/s | 1.8x / 1.9x (p50 from 11.5 to 6.3 ms and from 216 to 110 ms) |
| warp PUT 4 KiB / 1 MiB / 16 MiB (4 drives) | 222 obj/s / 59 / 149 MiB/s | 318 obj/s / 71 / 132 MiB/s | +43% / +19% / −11% (one run each; PUT at concurrency 20 is capped by Docker's disk writes and fsync) |

What remains (next candidates):

- A single-stream PUT is capped by MD5 (the ETag, which can only be computed serially) and by S3's body checks (CRC64NVME, plus MD5 again when `Content-MD5` is present). This is why `S3/Put/16MiB` does not change.
- The speed of the multiplication itself (about 1.5 GB/s on 1 CPU) is the limit of table lookups in pure Go. Going further needs SIMD (assembly, or waiting for `simd/archsimd` to become official).
- Reading from parity instead of waiting for a slow drive (hedging) and read timeouts are not implemented yet.

### 2026-12-03: small objects inside meta.json (inline data)

Changes:

- An object of at most 32 KiB (on sets of up to 4 drives; 128 KiB ÷ drives on wider sets, at least 4 KiB) is stored inside `meta.json` instead of a data file. A PUT writes and fsyncs one file per drive instead of two, and a GET reads the data together with the metadata. On an erasure set every drive keeps a full copy (see `docs/disk-format.md`).
- `PINION_BENCH_INLINE=0` turns inline data off in the benchmarks, for comparisons like the one below. The shared suite gained a 16 KiB size.

Medians of `-count 5`, inline off → on, on the same machine (Windows, NTFS, the 4 drives are directories on one NVMe SSD):

| Benchmark | Single drive | Erasure 2+2 (4 drives) |
|---|---|---|
| `Put/4KiB/fsync` | 5.73 → 2.85 ms (−50%) | 10.04 → 3.20 ms (−68%) |
| `Put/16KiB/fsync` | 5.37 → 3.09 ms (−42%) | 9.09 → 3.42 ms (−62%) |
| `Put/4KiB/nosync` | 3.38 → 1.44 ms (−57%) | 4.34 → 2.20 ms (−49%) |
| `PutParallel/4KiB/fsync` | 1.49 → 0.98 ms (−34%) | 3.67 → 1.86 ms (−49%) |
| `Get/4KiB` | 199 → 107 µs (−46%) | 488 → 223 µs (−54%) |
| `GetParallel/4KiB` | 64.7 → 36.5 µs (−44%) | 173 → 111 µs (−36%) |
| Allocations, `Put/4KiB` | 77 → 59 | 376 → 173 |
| `Put/64KiB/fsync` (over the limit, data files either way) | 5.84 → 5.24 ms | 10.4 → 8.3 ms |

The 64 KiB rows take the same path in both runs; their differences show the run-to-run variance of fsync on this machine, not an effect of the change.

warp (Docker Desktop, concurrency 20, 30 seconds, one run each). A first run showed GET and STAT of 4 KiB on 4 drives 30% slower with inline data: every read compared the copies of `meta.json`, now about 5.5 KiB instead of 0.5 KiB, by converting each to a string map key, and every PUT allocated a 32 KiB read buffer. The vote now compares the copies in place and the buffer comes from a pool (STAT allocations 69 → 39 KB). The second run, off → on:

| Workload | 1 drive | 4 drives (EC 2+2) |
|---|---|---|
| PUT 4 KiB | 1,666 → 2,002 obj/s (p50 12.0 → 8.9 ms) | 753 → 787 obj/s (p50 27.1 → 25.4 ms) |
| GET 4 KiB | 23,252 → 33,054 obj/s | 13,927 → 16,240 obj/s |
| STAT 4 KiB | 16,690 → 36,007 obj/s | 24,789 → 22,735 obj/s |

Single warp runs on Docker Desktop vary widely: the same configuration measured 460 and 1,430 obj/s for PUT 16 KiB on one drive, and 1,518 and 787 obj/s for PUT 4 KiB on 4 drives with inline data, in the two runs. The Go benchmarks above are the reliable comparison; measure concurrent PUTs on a Linux host with real drives before deciding on the next step.

What remains: a small PUT still fsyncs once per drive and request. Batching the fsyncs of concurrent writes (group commit, or a per-drive log of `meta.json` records with CRCs that is fsynced once per batch before the requests are acknowledged) is the next candidate; see the warp results with concurrency first. The rename of `meta.json` into place is not followed by an fsync of the directory.

### 2026-12-04: the meta log (one shared fsync per small write)

A small PUT on a single drive fsynced twice: the key index's WAL (one fsync shared by concurrent writers) and its own `meta.json` (one per request). Measured on the production host (Linux, btrfs on SSD, shared with live load; `PutParallel/4KiB/fsync`, `-cpu` = concurrent writers), per second:

| Writers | `meta.json` fsynced (before) | `meta.json` not fsynced (ceiling) |
|---|---|---|
| 1 | 10–27 | 46–60 |
| 64 | 489–539 | 1,124–1,455 |

Two ways to remove the second fsync were tried:

- **A shared `syncfs` instead of the file's fsync** (writers wait for one file system sync together): 1–58 per second with 64 writers. On btrfs a `syncfs` commits the whole 22 TB file system, other writers' data included, and takes about a second. Rejected.
- **The meta log** (kept): the WAL record carries the new `meta.json`, so the WAL's group commit alone makes the write durable; `meta.json` is written without its own fsync, and a checkpoint every 30 seconds (or 256 MiB of records) runs `syncfs` in the background and rewrites the covered segments as plain key records. A start after a crash replays the log (see `docs/disk-format.md`).

Meta log off → on, same host and benchmark (`PINION_BENCH_META_LOG=0` turns it off):

| Run | 1 writer | 16 writers | 64 writers |
|---|---|---|---|
| 3 s (no checkpoint during the run) | 21–31 → 57–61 | 186–248 → 431–487 | 236–451 → 1,397–1,520 |
| 15 s | 29 → 36–44 | 208 → 241–382 | 390 → 784–991 |
| 40 s, with a checkpoint | | | 417 → 680 |

The checkpoint's `syncfs` stalls writers while btrfs commits, so the sustained gain (1.6 times with 64 writers over 40 seconds) is lower than the short runs. Checkpoints every 5 seconds did worse than every 15 or 30 seconds; 30 seconds matches btrfs's own commit interval.

What remains: erasure sets still fsync `meta.json` on each drive per request; the same log would need a per-drive WAL there.

### 2026-12-04: erasure reads answer once the vote is decided

A HEAD or GET on an erasure set read `meta.json` from every drive and waited for all of them before comparing the copies, so it was as slow as the slowest drive. It now answers as soon as enough drives agree that the others cannot change the outcome: a content held by at least the read quorum and by more drives than any other content could still reach. That is the full vote's answer in every case (a randomized test compares the two for 4, 5, 6 and 8 drives). The late copies are still compared in the background, and a stale one is queued for healing as before.

Windows, NVMe, 4 drives (EC 2+2) on the same disk, 4 KiB objects, three interleaved runs each:

| Benchmark | Wait for every drive | Answer when decided |
|---|---|---|
| HEAD, 24 in parallel (per operation) | 128–140 µs | 113–157 µs (within noise) |
| HEAD, one at a time | 319–394 µs | 296–348 µs |
| HEAD, one at a time, one drive 1 ms late (`BenchmarkStatSlowDrive`) | 1,560–1,584 µs | 363–385 µs |

Throughput does not change: every drive is still read. The gain is in latency when the drives differ, such as a busy or failing disk, or remote drives in distributed mode.

### 2026-12-04: CRC-32C block hashes on erasure sets

A CPU profile of 16 MiB PUTs and GETs on 4 drives (Windows) split the time as: system calls (file I/O) 61%, the ETag's MD5 14%, the shards' SHA-256 10%, Reed–Solomon 7%. SHA-256 looks small, but a single GET hashes its data shards in a few goroutines while the client waits: 16 MiB at 2.2 GB/s per core (with the CPU's SHA instructions) is about 3.6 ms of a 7 ms GET.

One core, a 512 KiB shard block:

| CPU | SHA-256 | CRC-32C |
|---|---|---|
| i9-12900F (this machine) | 2.2 GB/s | 31 GB/s |
| i3-N305 (the production host) | 1.7–1.9 GB/s | 16–20 GB/s |

Erasure set, 4 drives (EC 2+2), MB/s, three interleaved runs each (`PINION_BENCH_BITROT_HASH=sha256` selects the old hash):

| Benchmark | SHA-256 | CRC-32C |
|---|---|---|
| `Get/16MiB` (one at a time) | 2,175–2,475 | 4,406–4,783 |
| `Get/1MiB` | 1,325–1,528 | 1,582–1,876 |
| `GetParallel/16MiB` | 5,331–5,510 | 4,958–5,555 |
| `Put/16MiB/nosync` | 583–658 | 566–670 |

PUT is bound by the MD5 of the ETag, which runs over the whole object in one stream; parallel GETs by the disk and memory copies. The single-drive backend has no shard hashes, so it is not affected.

### 2026-12-04: per-key files vs an append-only pack (prototype, not built)

A throwaway program compared, on the production host (btrfs on SSD, 22 TB, 65% full, with the live server writing), 200,000 objects of 4 KiB written by 64 writers in two ways: the meta log path (a log record with a shared fsync, then a key directory and `meta.json` written and renamed, and `syncfs` every 30 seconds) and an append-only pack (the log record only).

| | Key directory + `meta.json` | Pack |
|---|---|---|
| Writes per second (whole run) | 750 | 1,271 (about 1,450 when steady) |
| Latency p50 / p99 | 59 / 166 ms | 38 / 101 ms |
| Space | 2.72 GB (13.6 KB per object) | 1.12 GB (5.6 KB per object) |
| Reads, page cache dropped, p50 / p99 | 0.10 / 2.5 ms | 0.13 / 2.1 ms |

- The only `syncfs` of the file run took **4 minutes 30 seconds**: it commits every dirty page of the file system, the live server's included. The meta log's checkpoint has the same cost on a busy volume (it runs in the background, but writes slowed to 0–213 per second at times in this run).
- Reading 2,000 random `meta.json` files of the live bucket (236 million keys): p50 56–67 µs, p99 0.6–3.3 ms. Directory lookups stay cached (27 GB of page cache), so reads are no reason for packs.
- The design of a pack store (per-record sequence numbers, segments deleted only by a compactor, format v5) was then built as `PINION_PACK=on` (off by default; see `docs/disk-format.md`). Before that, the takeover's conversion was changed to store small versions inline (one file per key instead of two). The built store was measured afterwards (below).

### 2026-12-04: the meta log on the production host, and its stop and start

The disk backend itself (`PutObject` of 4 KiB, 64 writers, 150 seconds, a fresh bucket on the production volume with the live server writing):

| | Meta log on | Meta log off |
|---|---|---|
| Puts per second | 1,056 | 685 |
| Latency p50 / p99 / p99.9 | 45 / 112 / 5,246 ms | 74 / 193 / 5,413 ms |

Both runs fell close to 0 writes per second in the same 10-second windows (around 35, 75 and 115 seconds): btrfs's own periodic commits or the live load, not the checkpoint. Each checkpoint's `syncfs` took about 2 minutes; writers did not wait for it, but a stop did (`Close` ran a last checkpoint) and took 2 minutes 15 seconds, more than `docker stop` waits. After the changes (the stop waits at most 5 seconds for the sync, the start replays without one):

| | Before | After |
|---|---|---|
| Stop | 2 min 15 s | 5.0 s |
| The start after it (replaying 72,000 records) | 38 s | 7.5 s |

### 2026-12-04: Reed–Solomon with AVX2

A CPU profile of the shard pipeline (`EncodeStream`, 64 MiB) put Reed–Solomon at 26% (EC 4+2) to 43% (EC 12+4) of the CPU of a PUT, behind the ETag's MD5; a degraded read spent about 28% in it. The multiplication by a constant looked up a 256-byte table per byte. On amd64 with AVX2 it now looks up the products of the low and the high 4 bits of 32 bytes at once (`VPSHUFB`, Go assembly in `internal/erasure`); other CPUs and `-tags purego` keep the table code, and the tests compare the two for every coefficient, length and offset. The production host (i3-N305) has AVX2 but is a single drive, so it does not use this code.

i9-12900F (Windows), MB/s of data, medians of interleaved runs (`-tags purego` → AVX2):

| Benchmark | Table | AVX2 |
|---|---|---|
| `CodecEncode/4+2`, one core | 1,457–1,917 | 15,216–18,624 |
| `CodecEncode/12+4`, one core | 841–861 | 6,334–6,776 |
| `CodecReconstruct/12+4`, one core | 606–854 | 5,787–7,252 |
| `EncodeStream/4+2` (MD5, RS, CRC-32C) | 514–578 | 725–864 |
| `DecodeStream/12+4/degraded` | 765–1,222 | 3,857–4,578 |
| Set EC 2+2 `Put/16MiB/nosync` | 384–421 | 449–555 |
| Set EC 12+4 `Put/16MiB/nosync` | 260–356 | 451–496 |
| Set EC 12+4 `GetDegraded/16MiB` | 2,206–2,455 | 3,894–4,400 |

A single PUT is still bound by the ETag's MD5 (one stream); small objects and healthy reads (no Reed–Solomon) do not change.

### 2026-12-04: the pack store on the production host

The disk backend (`Set/PutParallel/4KiB/fsync`, new keys, `PINION_BENCH_PACK=1` for the pack store) in a throwaway directory on the production volume (btrfs on SSD, 66% full, the live server writing; load average 11), at the lowest CPU and I/O priority, the two modes interleaved twice. Puts per second:

| Writers | Meta log (key directory + `meta.json`) | Pack store |
|---|---|---|
| 1 (5 s) | 46–52 | 52–55 |
| 16 (5 s) | 367–400 | 364–374 |
| 64 (40 s, including a checkpoint) | 640–709 | 1,088–1,200 |

- Up to 16 writers both are bound by the shared fsync of the log, which the two modes have in common.
- With 64 writers the pack store does about 1.7 times as many writes: a write creates no directory and no file, and its checkpoint has no `syncfs` to run (the log alone is the record). The prototype measured 750 → 1,271 under the same kind of load.
- Space and cold reads were not measured again (the prototype: 13.6 → 5.6 KB per 4 KiB object, reads alike).
