# Pinion: an S3-compatible object store by PAPS — design study

Created: 2026-11-28 / Revised: 2026-11-28 (decisions incorporated) / Status: draft for discussion v2

## 0. Decisions (v4)

| Item | Decision |
|---|---|
| Goal | **Both**. First replace our internal infrastructure, then release it as a product and as OSS |
| Target users | Usable without confusion, even by **beginners** |
| Scale | Start with one machine and **be able to move to a distributed deployment** (design for distribution from the start) |
| Main use | **Pipelines**: both CI/CD and data pipelines. In particular, solve the problems of **backup and redundancy** in the product (§7.4) |
| Implementation | A new clean-room implementation (no reference to MinIO code), in Go (keeping the recommendation from v1) |
| Design principles | **Friendly to AI too** (operation by AI agents, AI workloads, development together with AI), **extensibility with the future in mind** (§8, §9), **easy to write plugins for** (§10) |
| Product name | **Pinion** (read *pi-ni-on* in Japanese). The English word for a small gear. The CLI is `pinion`, environment variables are `PINION_*`, the configuration file is `pinion.yaml` (§17) |
| License | **Decided: dual license `MIT OR Apache-2.0`** (anyone can use it freely and fork it). The same for the server, the SDKs and all surrounding components (§12) |

## 1. Background

| When | What MinIO did |
|---|---|
| 2025-05 | Removed the admin features from the Web Console of the Community edition |
| 2025-10 | Stopped distributing binaries and Docker images of the Community edition (source only) |
| 2025-12 | Declared maintenance mode on GitHub |
| 2026-02 / 04 | Archived the repository (re-archived on 4/25 and read-only) |
| 2026 | CVEs have been published for the final release, but the fixes only go into the commercial AIStor |

The niche MinIO filled, "**an S3 you can use easily as a single binary**", is now empty. Ceph is a large, general-purpose platform and is not a tool that fills this niche (§3).

## 2. Product positioning

> **"An S3 that runs on one machine in one minute and grows as-is into a distributed deployment. The same binary in CI and in production."**

- Carry over MinIO's ease of use and compatibility (environment variables, CLI, `mc`).
- Turn MinIO's weaknesses into selling points of the product.
  - The distributed layout, including the number of machines, has to be fixed from the start → nodes can be added later
  - Operational information exists only in English → a Japanese UI and documentation
  - Few features for CI → pipeline features built in
- Do not compete with Ceph. Leave PB-scale platforms and uses that need block or file storage to Ceph.

## 3. Reference: how MinIO and Ceph differ (summary)

| Aspect | MinIO | Ceph |
|---|---|---|
| What it provides | Object storage (S3) only | Block, file and object storage on one platform |
| Architecture | A single Go binary; every node has the same role | Several daemons: MON, MGR, OSD, MDS, RGW and more |
| Expansion | Add capacity in server pools | Add OSDs one at a time, with automatic rebalancing |
| Operational difficulty | Low | High (needs dedicated staff) |
| Minimum layout | 1 node, 1 disk | 3 or more nodes for practical use |
| Current state | Community edition archived | Actively developed under the Ceph Foundation |

**Pinion stands on MinIO's side (ease of use) while adopting what is good about Ceph's ease of expansion.**

## 4. Scope of "MinIO compatible"

| Layer | Contents | Support |
|---|---|---|
| L1 S3 API | SigV4, basic Object and Bucket operations, ListObjectsV2, Multipart, Presigned, Versioning, Lifecycle, CORS, Policy, Object Lock, SSE | Required |
| L2 Operational interface | Environment variables such as `MINIO_ROOT_USER`, arguments in the form `server /data{1...4}`, health and metrics URLs, ports 9000/9001 | Required. `MINIO_*` is accepted as an alias of `PINION_*` |
| L3 Admin API | The main parts of `mc admin` (`/minio/admin/v3/*`) | Supported step by step |
| L4 On-disk format | `xl.meta` and so on | Not supported. Migration goes through `pinion migrate` (a wrapper around mirror) |

## 5. Design for beginners

### 5.1 The first minute

```console
$ pinion server
✔ Data directory: ~/.pinion/data
✔ Generated an admin user: admin / <random> (saved in ~/.pinion/credentials)
✔ S3 API   : http://localhost:9000
✔ Console  : http://localhost:9001  ← open this in your browser
Next step: pinion mb local/my-bucket
```

- **Starts with no arguments**. It uses safe defaults and generates credentials automatically. There is no fixed default password (except in dev mode for CI).
- **Server and client in one binary**: `pinion server` / `pinion mb` / `pinion cp` / `pinion ls` / `pinion admin` and so on. All the basic operations work without installing another tool.
- **Runs natively on Windows, macOS and Linux**. Install from winget, Homebrew, apt or Docker.

### 5.2 Clear guidance

- **Errors come with hints**. For example, `SignatureDoesNotMatch` returns likely causes such as "the client's clock is off by 5 minutes or more" or "check the path-style setting" (in a response header and in the log).
- **`pinion doctor`**: diagnoses disks, time synchronization, ports, TLS, permissions and communication between nodes in one go.
- **Console**:
  - Japanese and English, with a setup wizard on first use
  - Shows in a diagram "how many more machines or disks can fail without losing data"
  - When creating a bucket, a purpose template can be chosen: CI artifacts (deleted automatically after 30 days), backups (versioning and lock), static website, data lake
- **Write the Japanese documentation first**. Provide plenty of diagrams for the concepts (buckets, policies, erasure coding).

## 6. Designed for distribution

### 6.1 Principle: a single node is "a one-node cluster"

Single-machine and distributed deployments use **the same code and the same data format**. That way, an environment a beginner started on one machine can grow into a cluster as it is, without migrating data.

```console
# First machine (the existing single node)
$ pinion cluster init                # prints a join token
# Second and later machines
$ pinion server --join https://node1:9000 --token <TOKEN>
# The MinIO-style all-at-once form is also accepted for compatibility
$ pinion server http://node{1...4}/data{1...4}
```

### 6.2 Components

```
Cluster
 ├ Cluster metadata (small, strongly consistent): embedded Raft
 │    node membership, bucket settings, IAM, policies, configuration
 │    * a single node runs a one-member Raft. 3 to 5 voting members; the rest are learners
 └ Pool (unit of expansion)
     └ Erasure Set (a group of drives; no EC with a single drive)
         ├ Object data and metadata (kept in the same Set; no central metadata DB)
         └ Per-drive listing index (Pebble; can be rebuilt from the data)
```

| Design decision | Reason |
|---|---|
| Only the cluster metadata is managed with Raft | IAM and bucket settings need strong consistency but are small. Putting object metadata in Raft as well would cap performance |
| The Set is chosen by `hash(bucket/key)` | No central metadata server is needed, so there is nothing to become a bottleneck or a single point of failure |
| After a Pool is added, placement is weighted and data is rebalanced in the background | Fixes MinIO's problem that "existing data does not move when you add capacity" |
| Nodes talk over an internal RPC (gRPC), and mTLS certificates are issued automatically on join | Beginners do not have to distribute certificates by hand |
| Listings merge the per-Set indexes | ListObjectsV2 is faster and more stable than with a directory walk |

### 6.3 Learning and trying out distribution

- **`pinion dev --nodes 4 --drives 4`**: starts a virtual cluster of 4 nodes × 4 drives inside one process.
- **`pinion chaos kill-drive node2/d3`**: injects a failure so you can watch healing (automatic repair) in the Console.
- Useful both for fault-tolerance tests in CI and for beginners who are learning.

## 7. Design for pipelines

### 7.1 CI/CD (storage for tests, artifact store)

| Feature | Details |
|---|---|
| **Dev mode** | `pinion server --dev`. Uses memory or a temporary directory and discards it on exit. Target: start in under 100 ms |
| **Initialization at startup** | `PINION_BUCKETS=artifacts,cache` creates buckets automatically and `--seed ./fixtures` loads test data |
| **Waiting for startup** | `pinion wait --ready http://localhost:9000`. An endpoint compatible with `/minio/health/ready` is also provided |
| **Small image** | Distroless base, target under 30 MB. Multi-architecture (amd64/arm64) |
| **CI integration** | A `setup-pinion` action for GitHub Actions, a service container example, a GitLab CI template |
| **Testcontainers** | Official modules for Go, Java, Python and Node |
| **Artifact retention** | Lifecycle templates (for example, delete everything under `ci/` after 14 days), automatic cleanup of aborted multipart uploads |
| **Use as a cache** | Conditional writes (`If-None-Match: *`) avoid duplicate uploads, and presigned URLs hand data from one job to the next |

### 7.2 Data pipelines (ETL, ingestion)

| Feature | Details |
|---|---|
| **Bucket notifications** | Event JSON compatible with both S3 and MinIO, sent to Webhook, NATS, Kafka, Redis and AMQP. A retry queue and a DLQ ensure delivery |
| **Event replay** | `pinion events replay --since 1h`. Lets you rerun failed downstream processing |
| **Consistency** | Strong read-after-write consistency, checksums (CRC32C/SHA256), guaranteed ETags |
| **Large files** | Parallel multipart, Range GET, `pinion cp --parallel` |
| **Integrations** | Verifying DuckDB, Spark, Trino, Iceberg, Airflow, dbt and others through their S3 clients is part of the compatibility tests |

### 7.3 Declarative configuration (GitOps)

```yaml
# pinion.yaml
buckets:
  - name: artifacts
    lifecycle: { expire_days: 14, prefix: "ci/" }
  - name: datalake
    versioning: true
    notify: [{ target: kafka-main, events: ["s3:ObjectCreated:*"] }]
users:
  - name: ci-bot
    policy: readwrite:artifacts
```

- `pinion apply -f pinion.yaml` is idempotent, and `pinion diff` shows the changes beforehand.
- The same configuration file reproduces the setup in CI and in production. It also serves beginners as "the correct example configuration".
- A Terraform provider and a Helm chart will follow later.

### 7.4 Pipeline problems: backup and redundancy

#### Premise: redundancy is not a substitute for backup

| What happens | Does redundancy (EC, multiple nodes) protect? | Does a backup (another place, another generation) protect? |
|---|---|---|
| Disk or node failure | ○ | ○ |
| Accidental deletion, overwrite by a pipeline bug | × (the broken state spreads to every copy) | ○ |
| Ransomware, leaked credentials | × | ○ (if an immutable copy exists) |
| Site outage (fire, power loss) | × | ○ (if there is a copy at another site) |

Beginners easily confuse the two. **Pinion shows the difference in the product and guides users to the protections they are missing**.

#### Problems and remedies

| # | Problem | Pinion's remedy |
|---|---|---|
| 1 | Users do not notice that **a single node has no redundancy** | `pinion status` and the Console always show the **protection level** (table below). At level 0 they warn and guide the user to the next step |
| 2 | **Data broken by an accidental delete or a failed ETL run stays broken** | **Trash**: a preset combining versioning with a lifecycle rule that removes old versions after N days. Enabled by default when a bucket is created. `pinion restore <bucket> --at 2026-11-01T09:00` **rewinds to the state at the given time** (useful for redoing one pipeline run) |
| 3 | **Backups to another site are tedious** | `pinion replicate add <bucket> --to s3://...`: one-way asynchronous replication to any S3 (another Pinion, R2, AWS S3, MinIO). Lag and failure counts are monitored with metrics and alerts |
| 4 | **Ransomware or leaked credentials wipe out the backups too** | Presets for Object Lock (Governance/Compliance). A **write-only policy** (no delete permission) for backup jobs is provided as a template |
| 5 | **Losing Pinion's own configuration (IAM, policies, bucket settings)** | The cluster metadata is exported automatically on a schedule (`pinion admin backup-config`; encrypted and stored in another bucket or an external S3). `pinion.yaml` can also reproduce the configuration itself |
| 6 | **Nobody has checked that the backups can be restored** | `pinion verify`: a scrub that detects bitrot, and replica consistency checks. `pinion restore --dry-run` allows restore rehearsals |
| 7 | **A pipeline fails halfway and half-written data gets mixed in** | Document the recommended pattern: write to a temporary prefix, then commit by writing a manifest last. With Iceberg or Delta, leave it to them. Conditional writes prevent double runs, and aborted multipart uploads are cleaned up automatically |
| 8 | **Compatibility with tools that use it as a backup target** | restic, Velero, pgBackRest, WAL-G, Kopia, rclone and Veeam (S3 compatible) are part of the compatibility tests |

#### Protection level display

| Level | Layout | Protects against | Display |
|---|---|---|---|
| 0 | 1 node, 1 drive | Nothing | ⚠ Red |
| 1 | 1 node, EC over several drives | Disk failure | Yellow |
| 2 | EC over several nodes | Disk and node failure | Green |
| 3 | Level 1–2 + trash + replication to another site | The above + accidental deletion + site outage | Green ✔ |
| 4 | Level 3 + immutable copy (Object Lock) | The above + ransomware | Green ✔✔ (meets the 3-2-1 rule) |

The Console guides the user from "the current level → the steps to reach the next level" on one screen. This is meant to be a headline feature for beginners.

## 8. Friendly to AI too

"Friendly to AI" has three directions: **(A) AI agents can operate it safely**, **(B) it handles AI workloads well**, and **(C) the codebase is easy to develop together with AI**.

### 8.1 (A) AI agents can operate it safely

It is becoming normal for AI agents to operate storage. **Make it easy for both people and machines to use**.

| Feature | Details |
|---|---|
| **Built-in MCP server** | `pinion mcp` (stdio) and `/mcp` (Streamable HTTP). Example tools: list buckets, get object information, metadata search, issue presigned URLs, check the protection level, `doctor`. **Read-only by default**; write tools are available only when an administrator explicitly enables them |
| **Machine-readable output** | Every CLI command has `--output json`. The JSON shape stays compatible and the exit codes are documented |
| **Structured errors** | Error codes are fixed and carry a `hint` (likely causes) and a `docs_url`. Returned in the S3 XML error and also in the `x-pinion-hint` header. Both AI and people can fix problems on their own more easily |
| **Check before running** | Destructive operations always have `--dry-run` and `--plan`. `pinion apply` is two-step: review the plan, then apply (the same idea as Terraform) |
| **Credentials for agents** | Short-lived tokens (STS). Policy templates are provided: `agent-readonly`, `agent-sandbox` (can write only to a specific prefix, cannot delete). Rate limits as well |
| **Undoable operations** | The trash and `pinion restore --at` (§7.4) can undo an AI's mistakes |
| **Audit** | Records which session of which agent did what (identified by User-Agent and `x-pinion-agent-session`). Exported with OpenTelemetry |
| **Documentation that AI can read easily** | Publish `llms.txt` and serve all documentation as Markdown. The Admin API is defined in OpenAPI 3.1 and `pinion.yaml` in JSON Schema (this also helps completion in editors and AI) |

### 8.2 (B) Strong for AI workloads

| Use | Support |
|---|---|
| Training data, checkpoints | Make reads and writes of large objects fast (parallel multipart, Range reads). Withstand bursts of writes such as checkpoints. Old generations are cleaned up automatically by lifecycle rules |
| Model artifacts | Later, add a mechanism that does not store blocks with the same content twice (content addressing). Many derived versions of a model with the same weights then do not eat up capacity |
| RAG, data preparation | Event notifications start embedding pipelines (§7.2). Rich object tags and metadata |
| **Metadata search** | Search like `pinion search 'tag.project=x AND size>1GB AND modified>7d'`. Built by extending the per-Set listing index |
| Vectors | Later, support an **API compatible with AWS S3 Vectors**. Design the index part to be replaceable |
| Tables | Later, support the **Iceberg REST Catalog** (equivalent to S3 Tables) |
| Analytics | Do not implement S3 Select, which AWS closed to new customers. Instead, integration with DuckDB, Trino and Spark is part of the compatibility tests |

### 8.3 (C) A codebase that is easy to develop together with AI

- Keep `AGENTS.md` and `CLAUDE.md` in the repository, describing the design principles, the module boundaries and how to run the tests.
- Put a specification per API in `docs/spec/*.md` (based on the public AWS documentation). Run s3-tests in CI as an executable specification.
- Keep the unit tests under one minute. Golden tests check that XML responses and the error format have not changed.
- **The clean-room principle applies to AI too**: AI coding agents must not read the MinIO source (AGPL). Block access in the configuration and check in review.

## 9. Designed with the future in mind

| Area | Approach |
|---|---|
| **Versioned data formats** | Every on-disk format carries a version number. Older versions stay readable, and rolling upgrades (updates without downtime) are guaranteed. The format specifications are public (no lock-in) |
| **Separate API layers** | Pinion's own admin API is `/pinion/admin/v1`. MinIO compatibility (`/minio/admin/v3`) is implemented as a **separate compatibility layer**, maintained apart from the core |
| **Extension points** | Design the main features as replaceable extension points so that plugins can add features (details in §10) |
| **Keeping up with S3** | Follow the AWS change history regularly (conditional writes, default checksums, Vectors, Tables and so on). Publish a compatibility table with every release |
| **Hardware** | Official arm64 support. Besides NVMe and HDD tiering, allow an external S3 as a cold tier (a place for rarely used data). Consider RDMA and GPUDirect Storage later |
| **Security** | TLS 1.3, post-quantum hybrid key exchange (X25519MLKEM768 from the Go standard library). SBOM, releases signed with Sigstore (cosign), SLSA provenance, reproducible builds |
| **Observability** | OpenTelemetry (traces, metrics, logs) as the standard. Prometheus-compatible output stays |
| **Configuration** | `pinion.yaml` carries a version number and is defined in JSON Schema. `pinion migrate-config` converts it to a new version automatically |
| **Governance** | A permissive license, with a written commitment not to change the license. Moving to a foundation later is an option (§12) |

## 10. Easy to write plugins for

### 10.1 Principles

1. **Keep the core small and build the standard features on the plugin mechanism too**. Notifications to Webhook or Kafka, OIDC, storage on disk and so on are implemented on the same extension API that outside developers use (using it ourselves checks the quality of the API).
2. **Four ways to build a plugin**. Beginners can build one with nothing but HTTP; advanced users can choose a faster way.
3. **Define the contracts (interfaces) first**. Each extension point has a versioned contract in Protocol Buffers (WIT for WASM), and every way of building a plugin follows the same contract.
4. **Safe by default**. Permissions are declared, plugins run in a sandbox with timeouts, and signatures are verified.

### 10.2 Extension points

| Extension point | Examples | Main ways to build |
|---|---|---|
| **Hooks** (before and after a request) | Input validation, quotas, naming rule checks, custom auditing | WASM / Webhook |
| **Object transforms** (equivalent to S3 Object Lambda) | Image thumbnails, masking personal information, compression, format conversion, virus scanning | WASM / Webhook |
| **Event targets** | Slack, Teams, custom queues, SaaS | WASM / gRPC / Webhook |
| **Metadata extraction and indexing** | EXIF, PDF text, embedding generation for RAG → made searchable with `pinion search` | WASM / gRPC |
| **Authentication and authorization** | Custom IdPs, external policy decisions such as OPA | gRPC / Webhook |
| **KMS** | Vault, cloud KMS, HSM | gRPC |
| **Storage targets (backends)** | External S3, NAS, tape, custom hardware | gRPC / built into Go |
| **CLI subcommands** | `pinion foo` (runs `pinion-foo` from PATH, the same way as git and kubectl) | Any executable |
| **MCP tools** | Custom tools for AI agents (§8.1) | WASM / gRPC |
| **Console extensions** | Custom pages and panels | Web Components |
| **Scheduled jobs** | Report generation, custom lifecycle processing | WASM / gRPC |

### 10.3 Four ways to build a plugin

| Way | Suited for | Strengths | Weaknesses |
|---|---|---|---|
| **① Webhook (HTTP)** | Trying things out first, connecting an existing server | No SDK needed. Any language works. Beginner-friendly | Adds network latency. A separate server must be operated |
| **② WASM (recommended)** | Hooks, transforms, event processing | **Runs safely inside the Pinion process** (uses wazero, so no cgo is needed). The same `.wasm` runs on Windows, Linux and arm64. Can be written in Rust, Go, TypeScript or Python | Heavy native libraries cannot be used |
| **③ gRPC (separate process)** | Storage targets, KMS, IdPs, heavy processing | Any language and library can be used. If the plugin crashes, Pinion itself does not | Distribution and operation are somewhat heavier |
| **④ Built into Go** | Core development, custom distributions | Fastest. `pinion build --with github.com/foo/bar` builds a custom binary (the same approach as Caddy's xcaddy) | Go only, and a build is required |

### 10.4 Developer experience

```console
$ pinion plugin new thumbnail --type transform --lang rust   # generate a scaffold (with AGENTS.md)
$ pinion plugin dev                                          # load into pinion dev and reload on every save
$ pinion plugin test                                         # check with per-extension-point conformance tests and sample data
$ pinion plugin publish ghcr.io/me/thumbnail:1.0.0           # publish signed to an OCI registry
```

- **SDKs**: Go, Rust, TypeScript, Python. Same license as the core (§12).
- **Conformance tests**: one suite per extension point; passing it guarantees that the plugin meets that extension point's contract.
- **Easy to build with AI too**: the scaffold includes `AGENTS.md`, the JSON Schema of the manifest and samples. The goal is that "ask an AI and you get a plugin" (§8.3).
- **Sample collection**: about 10 official examples, such as thumbnails, masking personal information, Slack notifications, virus scanning and embedding generation.

### 10.5 Manifest and permissions

```yaml
# pinion-plugin.yaml
name: thumbnail
version: 1.0.0
api: transform/v1            # extension point and contract version
runtime: wasm
permissions:
  buckets: ["images/*"]      # what the plugin may touch
  network: []                # no outbound network (list hosts to allow it)
  secrets: []
limits: { memory: 64MiB, timeout: 2s }
on_error: fail-open          # on failure: fail-open (carry on) or fail-closed (deny)
```

### 10.6 Distribution and operation

| Item | Approach |
|---|---|
| Distribution | Hosted in an **OCI registry** (ghcr.io and so on) and signed with cosign. `pinion plugin install` verifies the signature before installing |
| Installation | Pin the digest in `pinion.yaml` so that GitOps can reproduce it (§7.3) |
| Distributed deployments | Plugin settings are managed in the cluster metadata (Raft) and **distributed to every node automatically**. Version drift between nodes is detected |
| Observability | Metrics, traces and error rates per plugin. Calls are paused for a while after repeated failures |
| Compatibility | Contracts are versioned with semver. Older versions keep working for at least 2 major versions. New extension points first ship as `experimental` |
| Catalog | Later, an official plugin catalog, searchable and installable from the Console |

## 11. Overall architecture

```
                  ┌────────────────────────── Pinion (single binary) ───────────────────────────┐
 aws-cli / SDK ──►│ S3 API :9000                                                                │
 mc / pinion CLI  │  ├ Router (path-style / virtual-host)                                       │
 DuckDB/Spark     │  ├ Authentication: SigV4 / Presigned / aws-chunked / checksum               │
                  │  ├ Authorization: IAM policy evaluation                                     │
                  │  ├ Admin API (mc admin compatibility layer + Pinion's own v1)               │
                  │  ├ Agent API: MCP server (stdio / HTTP) / OpenAPI                           │
                  │  ├ STS (AssumeRole / WebIdentity), OIDC                                     │
                  │  └ health / metrics (Prometheus, OTLP) / events                             │
                  │ Plugin Host: WASM (in-house interpreter) / gRPC / Webhook / CLI             │
                  │ Cluster layer: Raft (in-house; members, IAM, settings, approvals)           │
                  │ Object layer: Pool → Erasure Set → Drive                                    │
                  │  └ backend: disk (1 drive) / EC (Reed–Solomon)                              │
                  │ Internal RPC: gRPC-compatible (HTTP/2 + in-house protobuf) + automatic mTLS │
                  └──────────────────── Console :9001 (Japanese / English) ─────────────────────┘
```

**The core is built with the standard library only (decided in P2).** The original plan was to use wazero (WASM), hashicorp/raft or etcd/raft, and grpc-go, but to keep the no-dependency rule (AGENTS.md) the following components were written in-house. Each follows the public specifications and has been checked to interoperate with outside implementations.

| Component | Contents | Verification |
|---|---|---|
| Reed–Solomon (`internal/erasure`) | GF(2^8), systematic Vandermonde matrix, SHA-256 per block | Property tests over every combination of missing shards |
| Raft (`internal/raft`) | PreVote, CheckQuorum, membership changes one server at a time, learners, snapshots | Deterministic simulation mixing partitions and restarts, multi-process clusters |
| protobuf and gRPC (`internal/proto`, `internal/rpc`) | Hand-written encoding, gRPC frames and trailers over HTTP/2 (h2c / TLS) | Plugin communication with Node.js `http2` (SDK) |
| WASM (`internal/wasm`) | WebAssembly 2.0 decoder, validator and interpreter, part of WASI preview 1 | The official core test suite, modules from Go (wasip1), Rust and AssemblyScript |
| Kafka, NATS and OTLP clients | RecordBatch v2 and SASL / JetStream acks / OTLP/HTTP protobuf | Real Kafka 3.9, NATS 2.10 and OpenTelemetry Collector in Docker |
| OIDC and STS | JWKS, JWS (RSA, ECDSA, Ed25519), stateless temporary keys | A test IdP, the STS clients of minio-go and the AWS SDK |

## 12. License and release policy

| Option | Strengths | Weaknesses |
|---|---|---|
| **`MIT OR Apache-2.0` (recommended)** | Users pick whichever they prefer. Combines the simplicity of MIT with the patent grant of Apache-2.0. The standard form in the Rust world | Two license files |
| Apache-2.0 | Easy to adopt in corporate CI. Does not get stuck in legal review, so it spreads easily among beginners and small companies | Cloud providers may use it as-is |
| MIT | Shortest and simplest. Can be combined with GPLv2 | No clauses on patent grants or trademarks. Suited to small surrounding components |
| AGPLv3 | Prevents free-riding | Adoption easily gets stuck in corporate legal review. Has the same problem as MinIO |

- **Policy: anyone can use it freely and fork it.** **Decided: `MIT OR Apache-2.0`**. The core and the surrounding components (SDKs, GitHub Action, Testcontainers modules) all use the same form. The repository holds `LICENSE-MIT` and `LICENSE-APACHE`, and every file starts with `SPDX-License-Identifier: MIT OR Apache-2.0`. Contributions are accepted under both licenses (DCO).
- **Every feature is OSS** (no paid-only features). Revenue comes from commercial support, long-term support releases and a managed service. Cloud providers using it as-is is accepted.
- **Forks are welcome, but the name is protected**. The product name and logo are trademarks, and the trademark policy is published. Distributed forks must use another name (Apache-2.0 does not grant trademark use either).
- **Learn from MinIO**: earn trust by stating in the governance document that "the license will not be changed later and features will not be removed". Contributions are accepted under the DCO, not a CLA.
- The implementation does not refer to MinIO's AGPL code. Its only sources are the public AWS specifications and externally observed behaviour.
- The product name does not use "MinIO".

## 13. Phase plan (estimates, assuming 2 to 3 developers)

> **Progress (2026-12-05)**: P0, P1 and P2 are implemented and their tests pass (`v1.0.0-rc.14`). For what is supported, see README.md; for S3 compatibility details, see docs/compat.md.
> - **Implemented in P2**: multi-drive EC (format v3), heal, `verify` and chaos, distributed deployments (internal RPC, distributed locks, Raft, `cluster init/join`, `dev --nodes`), Object Lock, SSE (SSE-S3, SSE-KMS, SSE-C and the built-in KMS), one-way replication to an external S3 and protection levels 3 and 4, notifications to Kafka and NATS and OpenTelemetry, OIDC and STS, metadata search, MCP write operations (with human approval) and MCP over HTTP, WASM and gRPC plugins (including an external KMS), the Go, TypeScript and Rust SDKs and `pinion plugin new/dev/test`, POST Object.
> - **Changed from the plan in P2**: Raft, gRPC, WASM and others were written in-house instead of using outside libraries (§11). `mc admin` compatibility is still waiting for legal review. IAM replication detects concurrent changes across nodes and retries them.
> - **Implemented in P1**: Versioning (metadata v2, `migrate --versions all`), IAM (users, groups, policies, service accounts, encrypted storage) and bucket policies, Pinion's own admin API (`/pinion/admin/v1`, OpenAPI 3.1) and `pinion admin`, `backup-config`, Lifecycle with the trash, `pinion restore --at` and protection levels, CORS, TLS, Prometheus metrics, `pinion doctor`, `pinion apply`/`diff`, Webhook notifications (persistent queue, DLQ, replay), Webhook hooks, CLI plugins and the manifest, the MCP server (read-only by default), llms.txt and the reference, the Web Console (Japanese and English, with a wizard), Testcontainers modules, the release workflow.
> - **Changed from the plan**: `mc admin` compatibility was postponed until after legal review, and Pinion's own admin API was built first. `pinion restore --at` was planned for P2 but was implemented in P1.
> - **Not done yet**: publishing container images and GitHub releases (pushing a tag runs `release.yml`; publishing will be decided together with the repository's visibility), an in-memory backend, Lifecycle Transition.

| Phase | Duration | Scope | Milestone |
|---|---|---|---|
| **P0** | About 2 months | Single node, basic S3 operations, Multipart, Presigned, SigV4 (including chunked and checksums), **dev mode and automatic bucket creation, the basics of the `pinion` CLI, `pinion wait`, Docker image, GitHub Action**. **The Cluster/Pool/Set data model is fixed at this stage**. **`--output json` and structured errors, versioned data formats, AGENTS.md**, **define the extension point interfaces and build the standard features on them too** | **Can replace MinIO in our internal CI** |
| **P1** | +3 months | IAM, main parts of `mc admin`, Versioning, Lifecycle, CORS, Policy, TLS, metrics, **Console (Japanese, wizard), Webhook notifications, `pinion apply`, Testcontainers, `pinion doctor`**, **trash, protection level display, `backup-config`**, **MCP server (read-only), OpenAPI, llms.txt, agent policies**, **Webhook hooks, CLI plugins (`pinion-xxx`), manifest format** | Deployed in internal production (single node), **OSS alpha released** |
| **P2** | +4 to 6 months | Multi-drive EC, Heal, **`cluster init/join` (Raft), `pinion dev --nodes`, chaos features**, Object Lock, SSE, notifications to Kafka and NATS, OIDC, **one-way replication to an external S3, `pinion restore --at`, `pinion verify`**, **metadata search, MCP write operations (with approval), OpenTelemetry**, **WASM runtime, gRPC plugins, SDKs (Go/Rust/TS), `pinion plugin new/dev/test`** | **OSS 1.0**, a distributed deployment running internally, protection level 4 reached |
| P3 | TBD | Adding Pools and rebalancing, two-way bucket replication, site replication, Terraform provider, commercial support, **S3 Vectors compatibility, Iceberg REST Catalog, tiering, deduplication, plugin distribution and signing via OCI, plugin catalog, Console extensions, custom builds (`pinion build --with`)** | Productization |

## 14. Verifying compatibility and quality

- The pass rate of **ceph/s3-tests** is a KPI. **minio/mint** checks client compatibility.
- A differential test in CI sends the same requests to MinIO and Pinion and compares the responses.
- Pipeline scenario tests: GitHub Actions, GitLab CI, Testcontainers, DuckDB, Spark, Airflow, Velero, Loki, Thanos.
- Quality of the distributed system: fault injection with `pinion chaos`, power-loss tests, Jepsen-style consistency checks.
- Performance: compared with `minio/warp`.

## 15. Risks

| Risk | Mitigation |
|---|---|
| The details of S3 compatibility never end | Fix the target clients and uses, and manage the scope by the s3-tests pass rate |
| Distribution is hard to implement (Raft, rebalancing) | Only the distribution-ready data model is fixed in P0; the implementation comes in P2 and later. Because of the no-dependency rule, Raft is written in-house (§11) and guarded by deterministic simulation mixing partitions and restarts, multi-node failure scenarios (CI) and tests of concurrent IAM changes. Rebalancing (adding Pools) is in P3 |
| Bugs in the in-house components (Raft, WASM, the various protocols) | Put the official tests of the public specifications (the WebAssembly core test suite, the AWS SigV4 test vectors) and interoperability tests with real implementations (Kafka, NATS, OpenTelemetry Collector, Node.js http2, minio-go, AWS SDK) into CI and the runbooks |
| Data corruption | Bitrot hashes, an fsync policy, crash tests |
| Users mistake redundancy for backup | Always show the protection level; at levels 0 to 1, warn and guide the user through the steps (§7.4) |
| Enabling the trash by default increases capacity use | Keep the default retention short (for example 7 days), and show a capacity breakdown (current and old versions) in the Console |
| An AI agent makes a mistake or runs out of control | MCP is read-only by default. Agent credentials cannot delete and are rate limited. Dry-run and plan are mandatory, and the trash allows undoing |
| AGPL code gets in through AI coding agents | Block agents' access to the MinIO source. Run license scans on generated code |
| Chasing new AI features (Vectors, Tables) too much | Prioritize the core (S3 compatibility and robustness). Implement AI features behind extension points and start on them once demand is visible |
| The burden of keeping the extension API compatible | Keep the number of extension points small and start new ones as `experimental`. Define the contracts first and guard them with conformance tests |
| Third-party plugins misbehave or bring in vulnerabilities | Verify signatures and require declared permissions. WASM sandbox, memory and time limits, outbound network denied by default |
| Plugins slow things down | Hooks and transforms run only where explicitly enabled per bucket or prefix. Provide a streaming API, and stop calling a plugin after repeated failures |
| Putting beginners first weakens security | Defaults lean to the safe side, with dev mode as the only, explicit exception |
| The burden of running an OSS project | Prepare governance documents, issue templates, and Japanese and English communities |

## 16. Open questions

1. **Formal checks of trademarks and the like**: the product name is decided as Pinion (§17). Before release, formally check and secure the trademark, package names, domains and the GitHub organization name.
2. **Team**: number of developers and when P0 starts.
3. **Current internal usage**: inventory how MinIO is used today (number of machines, capacity, which `mc admin` commands are used, how it is used in CI).

## 17. Product name (decided: Pinion)

### 17.0 Decision

| Item | Details |
|---|---|
| Name | **Pinion** (read *pi-ni-on* in Japanese). The English word for a small gear |
| Origin | Starts with the "P" of paps. It sounds close to MinIO (*mi-ni-o* in Japanese), but as an English word with a meaning of its own it is unlikely to be confused with MinIO |
| Story | **A small gear turns the whole system**. It starts as one small gear, and adding meshing gears (nodes) makes a larger mechanism (the same idea as §6). The logo can be a gear |
| Spelling | The product name is `Pinion`. The CLI is `pinion`, environment variables are `PINION_*` (`MINIO_*` is also accepted as an alias), the configuration file is `pinion.yaml` |
| Existing things with the same name (quick search, 2026-11) | JoinColony/pinion, a pinning service for IPFS (npm `@colony/pinion`, since 2018). Pinion GmbH, a maker of bicycle gearboxes (a different field). **Nothing found in the S3 or object storage field** |
| To do before release | Formal trademark search (J-PlatPat, USPTO, EUIPO; software classes 9 and 42), GitHub organization name, domain, package names (Go, npm, PyPI, crates.io), names on Docker Hub and ghcr |

The candidates considered before the name was decided are kept below for the record.

### 17.0.1 Candidates considered (names starting with the "P" of paps)

### 17.1 Names that sound like MinIO ("P" + "IO")

The name MinIO is made of "Min (minimum) + IO (input/output)". Following the same pattern, we looked for names that start with "P" and end with "IO".

| Candidate | Reading (Japanese) | CLI | Origin and story | Name clashes in the same field (quick search, 2026-11) |
|---|---|---|---|---|
| **PicoIO (recommended)** | *pi-ko-ai-o* | `picoio` | **pico, smaller than mini**. Lighter than MinIO and runs on one machine. Grows from pico (10⁻¹²) to peta (10¹⁵). Tagline idea: *From pico to peta.* | Nothing found in the storage field. A CLI named `pico` would clash with the long-standing pico editor, so use `picoio` |
| **Papio** | *pa-pi-o* | `papio` | **Pa(p)ps + IO**. Ends in "-io" like MinIO. Papio is the scientific name of the baboon, so it can be a mascot | Nothing found in the storage field. There is a reference manager of the same name on GitHub (a different field). Sounds a little like the file sharing product Pydio |
| PetaIO | *pe-ta-ai-o* | `petaio` | peta + IO. Suggests large capacity | Nothing found. But the impression does not fit the "for beginners, start small" approach |
| Pio (former working name) | *pi-o* | `pio` | P + IO. The shortest | **Clashes with `pio`, the CLI command name of PlatformIO** |
| PinIO | *pi-ni-o* | `pinio` | Just MinIO with the M changed to P | **One letter away from MinIO, with a high risk of a trademark confusion claim. Not used** |

Caution: imitating MinIO too closely leads to trademark confusion and to the misunderstanding that it is "an official fork of MinIO". It is safer to **borrow only the "-IO" form and fill the word with our own meaning** (PicoIO, Papio).

### 17.2 Other candidates

| Candidate | Reading (Japanese) | CLI | Origin and story | Name clashes in the same field (quick search, 2026-11) |
|---|---|---|---|---|
| **Puddle (recommended)** | *pa-do-ru* | `puddle` | English for a small pool of water. **A small version of a data lake**. Starts as a puddle on one machine and grows into a lake with a distributed deployment (the same idea as §6). Approachable for beginners, and the mascot can be a water drop. Tagline idea: *Start with a puddle, grow into a lake.* | No prominent product of the same name found |
| Pail | *pe-i-ru* | `pail` | English for a bucket. Another word for the S3 bucket. Short, at 4 letters | **There is a desktop S3 client called "Pail" and a Go library evergreen-ci/pail**. Confusing |
| Petabin | *pe-ta-bi-n* | `petabin` | peta (PB scale) + bin (storage box) | Nothing found. But in English, bin also means "trash can" |
| Pakko | *pak-ko* | `pakko` | pack + the friendly Japanese diminutive suffix *-kko*. Has a Japanese feel | Not checked |
| Pithos | *pi-to-su* | `pithos` | A large storage jar of ancient Greece. A vessel that kept its contents for thousands of years | There should have been a storage service and a music client of the same name in the past (needs checking) |
| PapS3 | *pa-pu-su-rii* | `paps3` | paps + S3. The link to the company name is obvious at a glance | **"S3" may touch on AWS trademarks**. Also awkward for people who fork it and need to rename it |

To check before deciding: trademarks in J-PlatPat, USPTO and EUIPO, the GitHub organization name, domains, package names (Go, npm, PyPI, crates.io), Docker Hub and ghcr, and that the CLI command name does not clash with other well-known tools.

## References

- [MinIO CE in 2026: Retired Upstream, Source-Only, and What to Use](https://glukhov.org/data-infrastructure/object-storage/minio-dead/)
- [MinIO Support After Project Archival | TuxCare](https://tuxcare.com/blog/minio-els/)
- [MinIO Is Dead, Long Live MinIO (pgsty/minio)](https://blog.vonng.com/en/db/minio-resurrect/)
- [InfoQ: MinIO S3 API alternatives](https://www.infoq.com/news/2025/12/minio-s3-api-alternatives)
- [Self-Hosted S3 Alternatives in 2026](https://glukhov.org/data-infrastructure/object-storage/self-hosted-s3-alternatives/)
- [github.com/minio/minio](https://github.com/minio/minio)
