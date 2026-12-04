---
title: Distributed deployments
description: Spread data over several drives and nodes with erasure coding, and keep reading and writing when disks or nodes fail.
---

With a single drive, losing that disk loses the data. Give Pinion two or more drives and it stores objects with erasure coding (data is split into fragments, parity fragments are added, and each fragment goes to a different drive), so reads and writes continue while up to a chosen number of drives are down. The drives can sit in one server or be spread over several nodes. This page explains how to choose a layout, how to start it, how much capacity you get, how healing works, how to replace a drive, and how to rehearse failures. The Console's Cluster page shows the nodes, drives and pools and runs heal, verify and decommission ([Console](/console/#cluster)).

## How it works

- **Erasure sets**: drives are grouped into erasure sets (sets) of 2 to 16 drives. The set size is the largest number from 2 to 16 that divides the drive count: 8 drives make one set of 8, 32 drives make two sets of 16.
- **Placement**: each object goes to one set chosen from its key, and its fragments are written to every drive of that set.
- **Encoding**: data is Reed–Solomon encoded in 1 MiB blocks. With a set of N drives and parity P, each block becomes N − P data fragments and P parity fragments. On amd64 CPUs with AVX2 (most x86-64 servers since 2013), encoding and rebuilding use vector instructions and are about 7 to 9 times as fast per core.
- **Small objects**: an object of at most 128 KiB ÷ N (between 4 KiB and 32 KiB; 32 KiB on 4 drives) is not encoded. A full copy is stored inside `meta.json` on every drive of the set, so a write creates one file per drive instead of two and a read opens no data file. A CRC-32C and the comparison of the copies between drives detect damage, and healing copies `meta.json` to the drives that lack it. `PINION_INLINE_MAX` changes the limit, and `0` turns it off.
- **Corruption detection**: every block of a fragment carries a CRC-32C (a SHA-256 in objects written before v1.0.0-rc.13, which keep it). When a read finds a corrupt block (bitrot), Pinion rebuilds the data from the other fragments, returns it, and queues the object for healing.
- **Read quorum**: N − P drives of the set must be readable. A HEAD or GET reads `meta.json` from every drive but answers as soon as the answer is certain (enough drives agree that the rest cannot change it), so one slow drive does not delay it; the remaining copies are still compared in the background and a stale one is queued for healing.
- **Write quorum**: N − P drives, or N − P + 1 when data and parity are equal (N = 2P).

Below quorum the request fails with `ServiceUnavailable` ("Not enough drives are online to serve the request (quorum lost)").

## Use several drives in one server

1. Prepare the drives: one directory per physical disk, all of the same size. Every object writes fragments of the same size to every drive of its set, so the smallest drive fills up first.
2. Pass the drives with `{1...N}` and start the server.

   ```sh
   pinion server /mnt/disk{1...4}
   ```

   ```text
   Pinion {{version}}  (S3 compatible, MinIO compatible)
     S3 API     : http://127.0.0.1:9000
     Console    : http://127.0.0.1:9001
     Data       : 4 drives, 1 set(s) of 4, EC:2 (/mnt/disk1 ...)
     Root user  : admin
     Credentials: /home/you/.pinion/credentials.json
     Health     : http://127.0.0.1:9000/minio/health/ready
     Protection : level 1 - erasure coded (EC:2): each set of 4 drives survives 2 drive failures
   ```

3. Check the state.

   ```sh
   pinion admin info local
   ```

   `erasure` shows the number of sets, their size and the parity; `driveStatus` shows whether each drive is online and how much space it has left.

### Drive syntax

| Argument | Expands to |
|---|---|
| `/mnt/disk{1...4}` | `/mnt/disk1`, `/mnt/disk2`, `/mnt/disk3`, `/mnt/disk4` |
| `/mnt/disk{01...16}` | `/mnt/disk01` to `/mnt/disk16` (leading zeros keep their width) |
| `http://node{1...4}:9000/data{1...2}` | 8 endpoints in the order `node1` `data1`, `node1` `data2`, `node2` `data1`, ... |
| `PINION_VOLUMES="/mnt/a /mnt/b"` | the environment instead of arguments (space or comma separated; `MINIO_VOLUMES` also works) |

> [!WARNING]
> Do not change the drive list (count or order) of a pool once it is formatted. A different count stops the server with "only N of M drives agree on the pool layout". To grow, add a pool (below).

## Grow with pools

A deployment grows by **pools**. A pool is a group of erasure sets formatted together; a new pool adds capacity without touching the data already stored.

```sh
# today: one pool of 4 drives
pinion server /mnt/disk{1...4}
# later: add 4 drives as a second pool, and restart
pinion server /mnt/disk{1...4} /mnt/disk{5...8}
```

- **Which drives form a new pool**: each argument with an ellipsis is a group, and consecutive plain arguments form one group. At startup, a group whose drives are all empty becomes a new pool (its set size and parity are chosen as for a new deployment, or `--parity`). The drives of the existing pools are recognized from their formats, so give the existing arguments exactly as before. A brand-new deployment is still one pool, however its arguments are written.
- **Where data goes**: every key lives in one pool with all its versions. Existing keys stay where they are; a new key goes to a pool picked by free space (pools with more free space get more keys). Reads find the key in whichever pool holds it.
- **The banner and `pinion admin pool ls ALIAS`** list the pools, their states, their objects and the progress of a decommission.
- **On-disk format**: adding the first extra pool writes `.pinion.sys/pools.json` on every drive and raises the format to version 4. Builds older than this one refuse to start on these drives instead of misreading them, so upgrade every node before adding a pool, and do not downgrade afterwards.
- Pools are supported on a single server with local drives. Adding a pool to a distributed deployment (`http://node{1...4}/...`, `pinion cluster`), to a single-drive server or to a MinIO takeover is not supported yet. Capacity is not rebalanced between pools.

### Decommission a pool

To retire old disks, move everything off their pool, then remove its drives:

```sh
pinion admin pool decommission local 0   # pool 0 takes no new data; its keys move to the other pools
pinion admin pool ls local               # progress: keys and bytes moved, the current bucket
pinion admin pool cancel local 0         # stop: the pool takes data again (moved keys stay moved)
```

- Keys move with every version unchanged: version IDs, dates, ETags, metadata, tags, Object Lock retention and legal holds, encryption. The data is erasure-coded again for the target pool. Objects under Object Lock move too (they are not deleted, only relocated).
- The decommission runs in the background in passes and saves its progress in `pools.json`; after a restart it continues where it stopped. S3 traffic continues meanwhile: a write to a key that is still on the pool first moves the key, and new keys go to the other pools.
- It finishes when a pass finds nothing left and no multipart upload is open on the pool (it waits for open uploads to complete or be aborted). The state then becomes `decommissioned`, and the server state kept on the first drive (IAM, configuration, event queues) is copied to the next pool when the first drive belongs to the decommissioned pool.
- Then remove the pool's drives from the command line and restart. A pool that is not decommissioned cannot be left out: the server refuses to start without it. The last pool taking data cannot be decommissioned.
- The admin API has `GET /pinion/admin/v1/pools` and `POST /pinion/admin/v1/pools/N/decommission` (and `/cancel`), with the permissions `admin:ServerInfo` and `admin:Decommission`.

## Choose the parity

The parity (how many drives of a set may fail) is set with `PINION_STORAGE_CLASS_STANDARD=EC:N` (`MINIO_STORAGE_CLASS_STANDARD` also works). Without it, the parity follows the set size:

| Set size | Default parity |
|---|---|
| 2 to 3 drives | EC:1 |
| 4 to 5 drives | EC:2 |
| 6 to 7 drives | EC:3 |
| 8 or more drives | EC:4 |

- Valid values are 1 to half the set size (EC:1 to EC:8 for a set of 16). Anything else stops the server with "parity EC:N is invalid for sets of M drives".
- It applies to objects written from now on; existing objects keep the parity they were written with.
- On multiple nodes, use the same value everywhere.

```sh
PINION_STORAGE_CLASS_STANDARD=EC:3 pinion server /mnt/disk{1...8}
```

## Plan the capacity

Usable capacity is raw capacity × (N − P) ÷ N, a little less in practice because of metadata. Small objects kept inside `meta.json` take a full copy on every drive, up to 128 KiB per object across the set.

With the default parity (failures are counted per set):

| Drives | Sets | Parity | Usable | Failures tolerated for reads | Failures tolerated for writes |
|---|---|---|---:|---:|---:|
| 2 | 1 × 2 | EC:1 | 50% | 1 | 0 |
| 3 | 1 × 3 | EC:1 | 67% | 1 | 1 |
| 4 | 1 × 4 | EC:2 | 50% | 2 | 1 |
| 6 | 1 × 6 | EC:3 | 50% | 3 | 2 |
| 8 | 1 × 8 | EC:4 | 50% | 4 | 3 |
| 12 | 1 × 12 | EC:4 | 67% | 4 | 4 |
| 16 | 1 × 16 | EC:4 | 75% | 4 | 4 |
| 32 | 2 × 16 | EC:4 | 75% | 4 per set | 4 per set |

A set of 16 drives with other parities, for 16 drives of 10 TB (160 TB raw):

| Parity | Data fragments | Usable | Usable capacity | Failures tolerated for reads | Failures tolerated for writes |
|---|---:|---:|---:|---:|---:|
| EC:2 | 14 | 87.5% | 140 TB | 2 | 2 |
| EC:4 | 12 | 75% | 120 TB | 4 | 4 |
| EC:6 | 10 | 62.5% | 100 TB | 6 | 6 |
| EC:8 | 8 | 50% | 80 TB | 8 | 7 |

> [!TIP]
> On several nodes, a stopped node takes all of its drives offline at once. Keep the number of drives one node holds in a set at or below the parity. With 4 nodes × 4 drives (one set of 16, EC:4), for example, reads and writes continue while one node is down.

## Run on several nodes

Run the same command on every node, written the same way as for MinIO.

1. Make these the same on every node:
   - The same endpoint list, in the same order.
   - The same `PINION_ROOT_USER` and `PINION_ROOT_PASSWORD`: inter-node requests are signed with a key derived from the root credentials.
   - The same `PINION_KMS_SECRET_KEY` if you use SSE.
   - Clocks synchronized with NTP.
   - The port in the list equal to the port the node listens on with `--address` (default 9000). Open that port between the nodes.
2. Start every node.

   ```sh
   export PINION_ROOT_USER=admin
   export PINION_ROOT_PASSWORD='the-same-password-on-every-node'
   pinion server http://node{1...4}:9000/data{1...4}
   ```

   ```text
   Pinion {{version}}  (S3 compatible, MinIO compatible)
     S3 API     : http://127.0.0.1:9000
     Console    : http://127.0.0.1:9001
     Data       : 16 drives, 1 set(s) of 16, EC:4 (/data1 ...)
     Nodes      : 4 (this is node1, http://node1:9000)
     Root user  : admin
     Credentials: environment
     Health     : http://127.0.0.1:9000/minio/health/ready
     Protection : level 2 - erasure coded across 4 nodes (EC:4): each set of 16 drives survives 4 drive or node failures
   ```

3. Each node waits until all nodes are up. Meanwhile S3 requests get `503` and `/minio/health/ready` returns `503`. The first node formats the empty drives of the whole pool; the others wait for it.
4. Clients may connect to any node; a load balancer in front of all nodes is the usual setup.

- A node finds itself in the list by host name (or its IP addresses) and listening port. If it cannot, it stops with "none of the endpoints is this node".
- Nodes talk HTTP/2 on the S3 port: cleartext HTTP/2 (h2c) without TLS, HTTPS with TLS.
- When a node stops, the others keep serving with the remaining drives. A node that comes back catches up on what was written meanwhile through healing.

### Protect inter-node traffic with TLS

1. Give every node a certificate that names its host (`public.crt` and `private.key`).
2. Put the CA that issued the other nodes' certificates into `CAs/`. Not needed when every node shares one certificate.

   ```text
   /etc/pinion/certs/
     public.crt
     private.key
     CAs/
       internal-ca.crt
   ```

3. Use `https://` endpoints and start.

   ```sh
   pinion server --certs-dir /etc/pinion/certs https://node{1...4}:9000/data{1...4}
   ```

When a node calls another, it verifies the peer against the system CAs, its own certificate and the CAs in `CAs/`. See the TLS section of [Running in production](/operations/) for the file layout.

## Distribute certificates with pinion cluster

Instead of preparing certificates by hand, `pinion cluster` creates a CA for the cluster and issues the node certificates. Inter-node traffic then uses mutual TLS (mTLS: both sides present certificates), and internal RPC calls without a cluster certificate are refused.

1. Create the cluster on the first node (node1).

   ```sh
   pinion cluster init --advertise https://node1:9000 https://node{1...4}:9000/data{1...4}
   ```

   ```text
   Cluster 9fd034fa63b2fcee131e52051f79c9d8 created in /home/you/.pinion/cluster (4 nodes, 16 drives).

   1. Start this node:            pinion server
   2. On every other node, run:   pinion cluster join pinion-join-eyJ1Ijoi... --advertise https://THAT-NODE:PORT
      then:                       pinion server

   The pool is formatted once all 4 nodes are up. The token is secret; `pinion cluster token` issues a new one.
   ```

2. Start the server on node1. No arguments are needed: the drive list, the listening port and the certificates come from the cluster directory.

   ```sh
   pinion server
   ```

3. On every other node, join with the printed token and start. node1's server must be running for the join to work.

   ```sh
   pinion cluster join pinion-join-eyJ1Ijoi... --advertise https://node2:9000
   pinion server
   ```

   ```text
   Joined cluster 9fd034fa63b2fcee131e52051f79c9d8 as https://node2:9000. Start the node with: pinion server
   ```

4. Check the state.

   ```sh
   pinion cluster status local
   ```

   ```text
   NODE                               ONLINE   METADATA
   https://node1:9000                 true     voter      (answering)
   https://node2:9000                 true     leader
   https://node3:9000                 true     voter
   https://node4:9000                 true     voter

   metadata log: leader https://node2:9000, term 1, commit 1
   ```

| Command | What it does |
|---|---|
| `pinion cluster init --advertise https://HOST:PORT ENDPOINT...` | creates the CA and this node's certificate and prints a join token; `--advertise` must be `https://` and one of the listed nodes |
| `pinion cluster join TOKEN --advertise https://HOST:PORT` | checks the CA named in the token, joins and receives a node certificate |
| `pinion cluster token` | issues a new join token (only on the node with the CA); the previous token stops working |
| `pinion cluster status ALIAS` | shows the nodes and their role in the metadata (Raft) group |
| `pinion cluster remove ALIAS NODE_URL` | removes a node from the metadata membership |

- Every subcommand accepts `--cluster-dir DIR` (`PINION_CLUSTER_DIR`, default `~/.pinion/cluster`); so does `pinion server --cluster-dir DIR`.
- The directory holds `cluster.json`, `ca.crt`, `node.crt` and `node.key`. `ca.key`, the CA's private key, exists only on the node that ran `init`.
- The join token carries the CA fingerprint and a join secret: the joining node checks the fingerprint to make sure it talks to the real cluster, and the cluster checks the secret. Only nodes in the list given to `init` can join.

> [!WARNING]
> A join token stays valid, for any number of joins, until `pinion cluster token` replaces it. Once every node has joined, run `pinion cluster token` to invalidate the old token. `ca.key` can issue node certificates: back it up and keep it unreadable for others.

## Cluster metadata (Raft)

Small settings that must be identical across the cluster are replicated with Pinion's own Raft implementation (a consensus protocol in which a majority agrees on one log).

- In Raft: IAM data, cluster members, KMS key names, replication targets and approval requests of AI agents.
- Not in Raft: object data and bucket settings, which live on the erasure-coded drives.
- At most 5 nodes vote (voters); further nodes are learners that only receive the log. Nodes added with `pinion cluster join` start as learners and are promoted automatically once they have caught up, until there are 5 voters.
- Changes to IAM and the other metadata need a majority of the voters to be up.

## Locks

Two nodes writing the same key at once could leave different results behind. Before a write, Pinion takes a lock (a lease) from a majority of the nodes, so writes to the same key happen one after another. A lease lasts 30 seconds and is refreshed while it is held; if the holder dies, the lease expires and another node can take it.

## Healing

Pinion rebuilds data from the remaining drives in these cases:

- A write lost a drive midway, or a read found a corrupt block: the key is queued and healed right away. Keys that cannot be healed yet are retried every 30 seconds.
- Periodic full check: every `PINION_HEAL_INTERVAL` (a Go duration, default `24h`) every object is checked. `0` turns the periodic check off (queued healing continues). On a cluster, the first node runs it.
- A drive was replaced with an empty one: a full heal of its set starts at startup.

To heal by hand, use `pinion admin heal`:

```sh
pinion admin heal local --dry-run          # report damage without repairing
pinion admin heal local --deep             # read and verify every block, then repair
pinion admin heal local/photos/2026/       # limit to a bucket or prefix
pinion admin heal local --status           # the running or last job
```

```text
heal finished: 7 objects checked (healed=7)
  healed   ci-artifacts/builds/b1.bin
  healed   www/index.html
```

| Flag | Meaning |
|---|---|
| `--dry-run` | report only, repair nothing |
| `--deep` | read every block and check its hash; without it, only the presence and size of files are checked |
| `--no-wait` | return as soon as the job starts; follow it with `--status` |
| `--status` | show the running or last job |

Result states are `ok` (nothing to do), `healed` (repaired), `damaged` (damage found, not repaired), `failed` (not enough healthy drives to repair) and `removed` (leftovers of an interrupted write were removed). With any `failed` item the exit code is 1. Only one job runs at a time.

### Read-only scrub (pinion verify)

`pinion verify` reads every block and reports bitrot and missing fragments. It changes nothing.

```sh
pinion verify local
```

```text
verify finished: 7 objects checked (ok=7)
All checked data is intact.
```

- Damaged objects are listed and the command exits with code 1. Repair them with `pinion admin heal`.
- `--no-deep` checks only the presence and size of files, without reading the blocks.
- On a single drive, `pinion verify` detects corruption with MD5 but cannot repair it.

## Replace a drive

1. Find the failed drive in `driveStatus` of `pinion admin info local`, or with the `pinion_drive_online` metric.
2. Stop `pinion server` on the node with that drive.
3. Replace the disk and mount the new, empty disk at the same path.
4. Start `pinion server` with the same arguments as before. The empty drive is formatted as a replacement and listed at startup:

   ```text
     New drive  : /mnt/disk3 (empty; formatted as a replacement, needs healing)
   ```

5. A full heal of that set starts automatically. When it is done, check with `pinion verify local`. You can also run `pinion admin heal local` by hand.

## Check the state

| Tool | Shows |
|---|---|
| `pinion admin info ALIAS` | set layout, online state and free space of each drive, healing counters, nodes |
| `pinion cluster status ALIAS` | node state and Raft role (leader, voter, learner) |
| `pinion status ALIAS` | the protection level (0 to 4) and the next steps |
| the console's "Protection" page | protection level and drive state |
| metrics | `pinion_drive_online`, `pinion_drive_free_bytes`, `pinion_drive_total_bytes` ([Running in production](/operations/)) |

The protection level is 0 for a single drive, 1 for erasure coding in one server and 2 across nodes. With the trash and replication on every bucket it becomes 3, and 4 with Object Lock as well. See [Protect data](/data-protection/).

## Rehearse failures (chaos)

Try out drive failures locally before production. `pinion dev` runs a multi-node cluster inside one process: every node has its own port and the nodes talk over the same internal RPC as real ones.

1. Start a cluster of 4 nodes × 4 drives.

   ```sh
   pinion dev --nodes 4 --drives 4
   ```

   ```text
   Pinion {{version}} dev cluster: 4 node(s) x 4 drive(s), 1 set(s) of 16, EC:4
     node1      : http://127.0.0.1:9000
     node2      : http://127.0.0.1:52754
     node3      : http://127.0.0.1:52755
     node4      : http://127.0.0.1:52756
     Console    : http://127.0.0.1:9001
     Data       : /tmp/pinion-dev-cluster-1227983062 (deleted on exit)
     Root user  : pinionadmin / pinionadmin
     Try        : pinion mb local/demo && pinion cp FILE local/demo/
                  pinion chaos kill-drive local node2/d1   # then read the file again
                  pinion verify local && pinion admin heal local
   ```

2. Write data, stop a drive, and check that it is still readable.

   ```sh
   pinion mb local/demo
   pinion cp ./photo.jpg local/demo/
   pinion chaos kill-drive local node2/d1
   pinion cat local/demo/photo.jpg > /dev/null && echo "still readable"
   ```

3. Corrupt a drive and try the scrub and the repair.

   ```sh
   pinion chaos revive local node2/d1
   pinion chaos corrupt local node3/d2
   pinion verify local          # finds damaged objects, exit code 1
   pinion admin heal local --deep
   pinion verify local          # All checked data is intact.
   ```

| `pinion dev` flag | Default | Meaning |
|---|---|---|
| `--nodes N` | 4 | number of nodes (1 to 32) |
| `--drives N` | 4 | drives per node (1 to 16); at least 2 drives in total |
| `--address ADDR` | `127.0.0.1:9000` | node1's listen address; the other nodes use free ports |
| `--console-address ADDR` | `127.0.0.1:9001` | the console's listen address; `off` disables it |
| `--data DIR` | a temporary directory | where data is stored; a given directory is kept on exit |
| `--no-alias` | off | do not register the alias `local` |

| `pinion chaos` subcommand | What it does |
|---|---|
| `kill-drive ALIAS DRIVE` | takes the drive offline (reads and writes fail) |
| `slow-drive ALIAS DRIVE [--delay 500ms]` | slows down the drive's operations (default 500ms) |
| `corrupt ALIAS DRIVE [--count 10]` | corrupts fragment files on the drive (default 10) |
| `revive ALIAS DRIVE` | restores the drive |
| `status ALIAS` | shows the state of every drive |

`DRIVE` is `d3` (the third drive of a single node), `node2/d1` (node2's first drive), or the endpoint itself.

Fault injection works only on servers started with `--dev` or with `PINION_CHAOS=1`. `pinion server --dev /tmp/d{1...4}` is a one-node way to practice.

> [!CAUTION]
> Never set `PINION_CHAOS=1` in production. Anyone with `admin:Chaos` could then take drives offline and corrupt data.

## Single-drive format and its limits

A server with one drive (`pinion server /data`) uses a format of its own (format v3), separate from erasure coding.

```text
<data>/
  .pinion.sys/format.json      format and version
  .pinion.sys/tmp/             files of writes in progress (removed at startup)
  .pinion.sys/multipart/       parts of multipart uploads in progress
  .pinion.sys/config/          IAM, KMS, replication, approvals and other settings
  buckets/bkt-<name>/bucket.json                          bucket settings
  buckets/bkt-<name>/objects/<h2>/<sha256(key)>/meta.json  every version of a key
  buckets/bkt-<name>/objects/<h2>/<sha256(key)>/d-<id>     data (objects of up to 32 KiB are inside meta.json)
  buckets/bkt-<name>/index/                               key index
```

- `meta.json` is the source of truth. The key index in `index/` is a sorted copy that can be rebuilt from it; thanks to it, startup does not reread every `meta.json` and memory does not grow with the number of keys.
- A format v2 drive is upgraded to v3 once, when it is opened. The upgrade cannot be undone, and older Pinion builds that only know v2 refuse to open a v3 drive.

Limits:

- No redundancy: a disk failure loses data (protection level 0).
- `pinion verify` finds corruption but cannot repair it; restore from a copy kept elsewhere.
- A single-drive deployment cannot be turned into an erasure-coded one by adding drives. Listing its data directory among several drives stops the server with "the drive belongs to a single-drive deployment". Build a new deployment and copy the data over the S3 API with `pinion migrate run`.

The full format is described in [docs/disk-format.md](https://github.com/paps-jp/pinion/blob/main/docs/disk-format.md).

## Troubleshooting

| Message | Cause and fix |
|---|---|
| `N drives cannot be divided into erasure sets of 2 to 16 drives` | no number from 2 to 16 divides the drive count (17, for example); use a count such as 4, 6, 8, 12 or 16 |
| `parity EC:N is invalid for sets of M drives (1 to K)` | `PINION_STORAGE_CLASS_STANDARD` is out of range |
| `none of the endpoints is this node` | this node's host name and port are not in the list; check the `--address` port and name resolution |
| `endpoints A and B both resolve to this node` | two hosts of the list point at this node |
| `only N of M drives agree on the pool layout` | the drive list or its order differs from when the pool was formatted |
| `the drive belongs to a single-drive deployment` | a single-drive directory is used among several drives; move the data with `pinion migrate run` |
| `waiting for the other nodes` at startup does not stop | other nodes are not started or not reachable; check the port, the firewall and that the root credentials are identical everywhere |
| S3 returns `ServiceUnavailable` (quorum lost) | not enough drives are online; find the failed drives with `pinion admin info` and bring them back |
| `join refused ... invalid join secret` | the token was replaced; run `pinion cluster token` on the node with the CA and use the new token |

## Related

- [Protect data](/data-protection/): the trash, point-in-time restore, protection levels
- [Replication](/replication/): copies at another site
- [Running in production](/operations/): TLS, metrics, health checks
- [Identity and access](/iam/)
- [Migrating from MinIO](/migration/)
- [CLI reference](/reference/cli/), [Environment variables](/reference/environment/)
