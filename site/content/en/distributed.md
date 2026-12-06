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
- A distributed deployment adds pools too, while it runs (see [Add nodes to a distributed deployment](#add-nodes-to-a-distributed-deployment)). Adding a pool to a single-drive server or to a MinIO takeover is not supported yet. Capacity is not rebalanced between pools.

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
- **In a distributed deployment**, whichever node gets the request, the cluster metadata (Raft) leader runs the decommission, and a new leader continues it. When it ends:
  - the lock service moves to the nodes of the remaining pools (once every node took the new group);
  - the nodes that held only this pool leave the metadata group and can be turned off;
  - the other nodes remove the pool from `cluster.json` and start without it from then on. Nodes started with a hand-written list need the pool removed from that list.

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
   NODE                               ONLINE   METADATA  VERSION
   https://node1:9000                 true     voter     v1.0.0          (answering)
   https://node2:9000                 true     leader    v1.0.0
   https://node3:9000                 true     voter     v1.0.0
   https://node4:9000                 true     voter     v1.0.0

   metadata log: leader https://node2:9000, term 1, commit 1
   ```

| Command | What it does |
|---|---|
| `pinion cluster init --advertise https://HOST:PORT ENDPOINT...` | creates the CA and this node's certificate and prints a join token; `--advertise` must be `https://` and one of the listed nodes |
| `pinion cluster init --advertise https://HOST:PORT DIR...` | makes a server that runs alone node 1 of a cluster, with its drives and data ([Turn a single server into a cluster](#turn-a-single-server-into-a-cluster)) |
| `pinion cluster join TOKEN --advertise https://HOST:PORT` | checks the CA named in the token, joins and receives a node certificate |
| `pinion cluster token` | issues a new join token (only on the node with the CA); the previous token stops working |
| `pinion cluster status ALIAS` | shows the nodes, their role in the metadata (Raft) group and the version they run |
| `pinion cluster remove ALIAS NODE_URL` | removes a node from the metadata membership |
| `pinion cluster add ALIAS --nodes N [--drives PATH...]` | opens a request for new machines and prints `pinion join TOKEN` ([Add nodes to a distributed deployment](#add-nodes-to-a-distributed-deployment)); `--status` shows its progress, `--cancel` closes it |
| `pinion cluster add ALIAS --witness` | opens a request for a witness, a machine with no drive that votes and holds locks ([A witness for two machines](#a-witness-for-two-machines)) |
| `pinion cluster relayout ALIAS [--dry-run] [--rate 100MB] [--clean-trash]` | lays the pools out again as one pool over every machine ([Protect data across machines](#protect-data-across-machines)); `--status`, `--cancel` |
| `pinion join TOKEN [--drives PATH...] [--advertise https://HOST:PORT] [--address :PORT]` | makes this machine a node of a new pool and runs the server |

- Every subcommand accepts `--cluster-dir DIR` (`PINION_CLUSTER_DIR`, default `~/.pinion/cluster`); so does `pinion server --cluster-dir DIR`.
- The directory holds `cluster.json`, `ca.crt`, `node.crt` and `node.key`. `ca.key`, the CA's private key, exists only on the node that ran `init`.
- The join token carries the CA fingerprint and a join secret: the joining node checks the fingerprint to make sure it talks to the real cluster, and the cluster checks the secret. Only nodes in the list given to `init` can join.

> [!WARNING]
> A join token stays valid, for any number of joins, until `pinion cluster token` replaces it. Once every node has joined, run `pinion cluster token` to invalidate the old token. `ca.key` can issue node certificates: back it up and keep it unreadable for others.

## Add nodes to a distributed deployment

New machines can be added to a running cluster as a group: their drives become a new pool. Existing data stays where it is, and new objects are spread by free space. S3 keeps serving throughout.

### From the Console: new servers on the network (simplest)

1. On the new server, run `pinion join` with no token. With Docker:

   ```sh
   docker run -d --name pinion --restart unless-stopped --network host \
     -v pinion:/home/nonroot/.pinion -v /data1:/data1 -v /data2:/data2 \
     ghcr.io/paps-jp/pinion:{{version}} join
   ```

   ```text
   Waiting to be added to a cluster (2 drive(s): /data1 /data2).
   In the cluster's Console, open Cluster → New servers, choose "new-box" and enter the code:  482 913
   ```

2. In the cluster's Console, open Cluster → New servers. The server shows there within seconds. Tick it, enter the code it shows, and choose Add as a pool (or Add as a witness). It then joins as with `pinion join TOKEN` below, and the pool is added once every chosen server runs.

- The drives are the ones given with `--drives` (or `PINION_JOIN_DRIVES`), else the empty directories `/data`, `/data1`... or `/mnt/disk1`... A server without drives can only be a witness. The servers of one pool use the same drive paths.
- Servers announce themselves on port 9078 from every network interface (Ethernet, Wi-Fi, ...), by UDP multicast (group 239.255.80.73) and by broadcast, so that they are found from a Windows machine with virtual adapters (Hyper-V, WSL, VPN) and on networks that filter multicast.
- In the firewall, let the cluster's nodes receive UDP 9078 and the new server TCP 9000; when Windows asks, allow private networks. A container needs `--network host`.
- A server the Console does not list (another network) is found with Find by address; the new server prints its addresses.
- The code is derived from the new server's own certificate and the cluster checks it before it sends anything: another machine claiming to be that server shows another code. The join token goes to the server only over that certificate. After five wrong codes, the server pauses for a minute.
- In a container that runs `pinion server`, `PINION_JOIN=discover` waits the same way.
- The servers must run the same version as the cluster.
- Without the Console: `pinion cluster discover local` lists the waiting servers (`--address HOST` finds one by address) and `pinion cluster adopt local ID:CODE...` adds them (`--witness` for a witness).

### Clusters created with pinion cluster (recommended)

Each new machine needs one command.

1. On the cluster, say how many machines you add. The Console does the same under Cluster → Add nodes, and also shows how much space the pool adds and whether it survives a machine stopping.

   ```sh
   pinion cluster add local --nodes 2
   ```

   ```text
   New pool: 2 nodes with 4 drives each (/data1 /data2 /data3 /data4).

   On each new machine, run:

     pinion join pinion-join-eyJ1Ijoi...

   or with Docker:

     docker run -d --name pinion --restart unless-stopped --network host --user 0:0 -v pinion:/home/nonroot/.pinion -v /data1:/data1 ... ghcr.io/paps-jp/pinion:{{version}} join pinion-join-eyJ1Ijoi...

   Joined: 0 of 2
   ```

2. Install Pinion on each new machine and run the line it printed:

   ```sh
   pinion join pinion-join-eyJ1Ijoi...
   ```

   - It asks any node of the cluster to join, then runs the server, which waits.
   - The drives are the paths the existing nodes use; give others with `--drives /mnt/disk{1...4}` (as many as the existing nodes have). They must be empty.
   - The machine's address is the one its request comes from; behind NAT or on another interface, give `--advertise https://HOST:9000`. `--address :9000` changes the port.
   - On a Docker network other than `--network host` (Docker Compose, for example), give the container's name: `... join pinion-join-... --advertise https://node5:9000`. A container's address may change when it restarts; its name does not.
   - From then on, `pinion server` alone starts it. The Docker line keeps the same membership when the container is recreated.

3. Once all the machines joined, the cluster adds them as a pool by itself:
   - every node first opens the pool, without placing new data on it;
   - once all of them have it, new objects go to it;
   - the request then closes. `pinion cluster add local --status` shows the progress.

```sh
pinion cluster add local --status   # the machines that joined and whether they answer
pinion cluster add local --cancel   # close the request (the machines that joined leave the cluster)
```

> [!WARNING]
> With the token, a new machine receives the root credentials (and the KMS master key). Keep it as secret as the root password. It stops working once the pool is added or the request canceled.

- The new machines' drives are interleaved over them (machine 1's first drive, machine 2's first drive, ...), so an erasure set spreads over the machines and survives the loss of one whenever its parity allows. A pool of one machine cannot be read while that machine is down.
- Any node accepts a join: the node that ran `pinion cluster init` puts the cluster CA, encrypted with the root password, in the cluster metadata.
- New machines enter the metadata group (Raft) as learners and become voters while fewer than five vote.
- Every node records the new pool in `cluster.json`, so `pinion server` alone restarts any of them; a node that was down opens the pool from `pools.json` when it starts.
- In a container that runs `pinion server` instead of `pinion join`, set `PINION_JOIN` to the token (and `PINION_JOIN_DRIVES`, `PINION_ADVERTISE` as needed).

### Turn a single server into a cluster

A server that runs alone with two drives or more becomes the first node of a cluster, with its data, users and settings. Machines are then added as above. The Console shows the same steps under Cluster → Add machines, with this server's drives filled in.

1. On the server, run `pinion cluster init` with the address the other machines reach it at and the drives it runs with, in the same order. The server may keep running: the drives are only read.

   ```sh
   pinion cluster init --advertise https://node1:9000 /data{1...4}
   ```

   ```text
   This server (4 drives, 1 pool(s), 12 bucket(s)) is now node 1 of cluster 3f0c..., as https://node1:9000.
   Its data stays on its drives. Its users, KMS keys and replication targets move into the cluster metadata when it starts.
   ```

2. Restart the server. `pinion server` alone works, and so does the command it ran with (`pinion server /data{1...4}`), so a service file or a container needs no change.
3. Add machines: `pinion cluster add local --nodes 2`, then the printed line on each new machine.

> [!IMPORTANT]
> After the restart, S3 is served over HTTPS with the cluster certificate on the same port. Point the applications to `https://node1:9000` and have them trust `ca.crt` of the cluster directory (`~/.pinion/cluster/ca.crt`). A server started with its own certificate (`~/.pinion/certs`) keeps it.

- The drives keep their format: the objects, the bucket settings (versioning, lifecycle, Object Lock, policies, quotas, ...) and the pools stay as they are, without copying.
- On its first start as a cluster node, the server moves its users, groups, policies, access keys, KMS key names, replication targets and pending approvals into the cluster metadata. `pinion cluster add` waits until that is done, so new machines receive them.
- Keep the root password and `PINION_KMS_SECRET_KEY`: the moved configuration is encrypted with them.
- The first pool stays on this server: while it is down, the objects of that pool cannot be read. To spread them over the new machines, decommission the first pool once the new pool is added ([Decommission a pool](#decommission-a-pool)); its objects move to the other pools while S3 keeps serving.
- In Docker, run the command inside the container (`docker exec pinion pinion cluster init --advertise https://HOST:9000 /data1 /data2 ...`), then recreate it with `--network host` (or publish the port and give the host's address) so that the other machines reach it.

A server with one drive (`pinion server` without arguments, or the default `docker run ... server /data`) keeps every object as a whole file, which a cluster cannot use as a pool, so `pinion cluster init` refuses it. Create a cluster on the new machines instead, copy the data with [`pinion migrate`](/migration/), then point the applications to the cluster.

### Clusters started with a hand-written node list

1. Start the new nodes with the current list followed by their own drives. They wait until the pool is added.

   ```sh
   pinion server http://node{1...4}:9000/data{1...4} http://node{5...8}:9000/data{1...4}
   ```

2. On a running node, add the pool. It is formatted, opened on every node and put to use while the deployment runs.

   ```sh
   pinion admin pool add local http://node{5...8}:9000/data{1...4}
   ```

3. Start the existing nodes with the longer list the next time they restart; with the old list they open the new pool from `pools.json` anyway.

Restarting every node with the longer list works too: the first node formats the new pool and the others wait for it. The admin API is `POST /pinion/admin/v1/pools` with `{"endpoints": [...]}`.

### How it works

- **`pools.json`** records the drives (endpoints) and the state of every pool, on every drive of every pool. In a distributed deployment only the metadata leader writes it; the other nodes read it again when the leader announces a revision (Raft) or a peer reports a newer one at the next ping.
- **Two steps**: a new pool is first `adding` (every node opens it, no new key goes to it), then `active` once every node has it, so no key is written to two pools while the nodes switch over.
- **Locks**: the writers of a key are serialized across pools by the lock service of the first pool's nodes, so adding a pool does not pause writes.

## Protect data across machines

A pool added with new machines lives on those machines only: when one of them stops, the data of its pool cannot be read, and when it breaks, that data is lost. A re-layout turns the pools into one pool over every machine, so that any one machine can be lost. It works like a RAID over machines: with two machines, one machine's worth of space holds data; with three, two; with N, N−1.

```sh
pinion cluster relayout local --dry-run     # what it would do
pinion cluster relayout local --rate 100MB  # start it, at most 100 MB/s
pinion cluster relayout local --status      # progress (--cancel stops it)
```

```text
Data on one machine only (lost with it): 1.2TiB

New pool: 8 drives over 2 machines, 1 set(s) of 8, EC:4 (50% of the space holds data)
  A machine that stops: no data is lost and reads go on; writes wait until it is back.
  Data: 1.2TiB, taking 2.4TiB now and 2.4TiB after (pools [0 1] move).

MACHINE                             DRIVES         FREE        NEEDS       WRITES
https://node1:9000                       4       3.1TiB       1.2TiB       1.2TiB (300.0GiB per drive)
https://node2:9000                       4       3.6TiB       1.2TiB       1.2TiB (300.0GiB per drive)
```

The Console shows the same under Cluster → Protect across machines, with the speed limit and a Start button.

- The new pool's drives are directories on the disks the machines use already (`/data1/.pinion-pool2`, ...), the machines interleaved; its parity is the most drives one machine holds in a set.
- The old pools then drain into it, all at once, so that no object moves twice; S3 keeps serving. When they are empty they are decommissioned. Do not delete the old drive directories (`/data1`): the new pool is inside them.
- **Writes to the SSDs**: each machine writes its share of the data once (the WRITES column); removing the old shards writes nothing. A consumer SSD rated for a few hundred TBW spends well under 1% of it on a re-layout. `--rate` bounds the speed (the total written stays the same) to keep the drives cool and responsive; `--clean-trash` empties the expired trash first, so that less moves.
- It refuses when a machine lacks room, or when the data already sits in one pool over every machine (nothing would change but the drives would be rewritten), and leaves cold pools out ([SSDs and HDDs](#ssds-and-hdds-the-cold-tier)).
- `--cancel` stops it: the data moved so far stays in the new pool and stays readable.

What a machine that stops leaves:

| Machines | Reads | Writes | Settings (users, pools) |
|---|---|---|---|
| 2 | go on | wait until it is back | wait, unless a [witness](#a-witness-for-two-machines) runs |
| 3 or more | go on | go on | go on |

With two machines, a set has as many shards on each machine as it has parity; a write needs one more than half of them, so it waits for the machine to return. Nothing is lost either way.

### A witness for two machines

A witness is a third machine that holds no data: a small VM or a Raspberry Pi. It votes in the cluster metadata and holds locks, so that the machine left still has a majority: users, settings and pool operations go on while the other machine is down. It never becomes the metadata leader.

```sh
pinion cluster add local --witness   # prints `pinion join TOKEN`
pinion join pinion-join-...          # on the witness machine
```

`pinion cluster status local` lists it, and the lock service takes it in. The token gives the witness the root credentials: keep it secret.

## SSDs and HDDs: the cold tier

Pools of slower drives (HDDs) can hold the data that is rarely read, while new objects stay on the fast pools.

1. Put the HDD pool in the cold tier. New objects then go to the other pools.

   ```sh
   pinion admin pool tier local 1 cold      # pinion admin pool tier local 1 standard undoes it
   ```

2. Move old objects there with a lifecycle rule that transitions them to `COLD`:

   ```xml
   <LifecycleConfiguration>
     <Rule><ID>to-hdd</ID><Status>Enabled</Status><Filter><Prefix>logs/</Prefix></Filter>
       <Transition><Days>30</Days><StorageClass>COLD</StorageClass></Transition></Rule>
   </LifecycleConfiguration>
   ```

- A key moves with all its versions once its current version is old enough; reads find it where it is, and GET and HEAD answer `x-amz-storage-class: COLD`.
- A key written again stays in the pool it is in.
- The last standard pool cannot go cold; when every standard pool is full or draining, new objects go to the cold tier rather than nowhere.
- Typical layouts: two SSD machines laid out as one pool plus an HDD machine as the witness and the cold tier; or an SSD and HDD machine plus an SSD machine, the SSDs laid out together and the HDDs as a cold pool (a cold pool on one machine is unreadable while that machine is down).

## Cluster metadata (Raft)

Small settings that must be identical across the cluster are replicated with Pinion's own Raft implementation (a consensus protocol in which a majority agrees on one log).

- In Raft: IAM data, cluster members, KMS key names, replication targets and approval requests of AI agents.
- Not in Raft: object data and bucket settings, which live on the erasure-coded drives.
- At most 5 nodes vote (voters); further nodes are learners that only receive the log. Nodes added with `pinion cluster join` start as learners and are promoted automatically once they have caught up, until there are 5 voters.
- Changes to IAM and the other metadata need a majority of the voters to be up.

## Locks

Two nodes writing the same key at once could leave different results behind. Before a write, Pinion takes a lock (a lease) from a majority of the nodes, so writes to the same key happen one after another. A lease lasts 30 seconds and is refreshed while it is held; if the holder dies, the lease expires and another node can take it.

The lock service is the nodes of the first pool; adding pools does not change it. When the first pool is decommissioned (also by a re-layout), it moves to the nodes of the remaining pools and the witnesses (at most five): first a lock needs a majority of both the old and the new nodes, and once every node took that step, a majority of the new ones. A key is never locked in two places. `pinion cluster status ALIAS` shows the lock service.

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

## Upgrade the nodes one at a time

A distributed deployment keeps serving while its nodes are upgraded one after another, as long as it survives one machine stopping: three machines or more (or two with a [witness](#a-witness-for-two-machines)), with the pools laid out over the machines ([Protect data across machines](#protect-data-across-machines)).

1. Check that a node can stop now:

   ```sh
   pinion cluster upgrade-check local
   ```

   ```text
   ok    nodes     all 4 nodes answer
   ok    versions  every node runs the same version
   ok    metadata  4 voters; leader https://node2:9000 (it hands its role over when it stops)
   ok    locks     the lock service keeps a majority with one node stopped
   ok    pools     pools 0 stay readable and writable with any one machine stopped
   ok    heal      nothing waits to be healed on this node

   https://node1:9000                 v1.0.0
   https://node2:9000                 v1.0.0
   https://node3:9000                 v1.0.0
   https://node4:9000                 v1.0.0

   Ready: stop, upgrade and start the nodes one at a time; run this check again before each one.
   ```

   It fails (exit status 1) when a node is down, when the metadata or the lock service would lose its majority, when a pool would become unreadable or stop taking writes, or while a decommission or a re-layout runs. Fix those first. A `WARN` lets you go on: wait until a heal queue is empty, for example. The same check is `GET /pinion/admin/v1/cluster/upgrade-check`.

2. On one node, stop the server, install the new version ([Upgrade](/install/#upgrade)) and start it with the same arguments. If it is the metadata leader, it hands its role to another node as it stops, so cluster changes and IAM writes go on without waiting for an election.
3. Wait until the node is back: `pinion cluster status local` shows it online with the new version. Run `pinion cluster upgrade-check local` again: what was written while the node was away is healed onto it in the background.
4. Go on with the next node.

While the nodes run different versions:

- A node writes new objects only in formats every node reads. Nodes that do not report their version (v1.0.0-rc.18 and older) count as old: until every node runs the new version, new objects are written without inline data and with SHA-256 block hashes, and `upgrade-check` warns.
- Start no cluster change (adding a pool or a machine, a re-layout, a decommission) until every node runs the new version.
- To go back, downgrade the nodes one at a time the same way, to the version they ran before.

## Check the state

| Tool | Shows |
|---|---|
| `pinion admin info ALIAS` | set layout, online state and free space of each drive, healing counters, nodes |
| `pinion cluster status ALIAS` | node state and Raft role (leader, voter, learner) |
| `pinion cluster upgrade-check ALIAS` | whether a node can stop now (to upgrade it) |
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
