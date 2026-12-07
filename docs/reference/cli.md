# CLI reference

Generated from `internal/cli/cli.go`. Every command accepts `--output json` (one JSON document per line) and `--insecure`. Exit codes: 0 success, 1 error, 2 usage error. Unknown commands run `pinion-<name>` from PATH (CLI plugins).

## pinion server

Start the S3 server (default data dir ~/.pinion/data).

```
pinion server [flags] [DIR]
```

## pinion mb

Make buckets (optionally with the trash or Object Lock enabled).

```
pinion mb [--ignore-existing] [--trash 7d] [--lock governance:30d] ALIAS/BUCKET...
```

## pinion rb

Remove buckets.

```
pinion rb [--force] [--dry-run] ALIAS/BUCKET...
```

## pinion ls

List buckets, objects or object versions.

```
pinion ls [--recursive] [--versions] ALIAS[/BUCKET[/PREFIX]]
```

## pinion cp

Copy files and objects (local <-> remote, remote -> remote).

```
pinion cp [--recursive] SOURCE... TARGET
```

## pinion rm

Remove objects.

```
pinion rm [--recursive --force] [--dry-run] ALIAS/BUCKET/KEY...
```

## pinion cat

Write objects to stdout.

```
pinion cat ALIAS/BUCKET/KEY...
```

## pinion stat

Show object metadata.

```
pinion stat ALIAS/BUCKET/KEY...
```

## pinion alias

Manage server aliases.

```
pinion alias set NAME URL ACCESS_KEY SECRET_KEY [--ca FILE] [--region REGION] | alias ls | alias rm NAME
```

## pinion admin

Manage users, groups, policies, service accounts and configuration backups.

```
pinion admin info ALIAS
       pinion admin user    add ALIAS ACCESS_KEY [SECRET_KEY] [--policy p1,p2] | ls ALIAS | info ALIAS AK | rm ALIAS AK
                            | enable ALIAS AK | disable ALIAS AK | set-policy ALIAS AK p1,p2
       pinion admin group   add ALIAS NAME [--members a,b] [--policy p1,p2] | ls ALIAS | info ALIAS NAME | rm ALIAS NAME
                            | set-members ALIAS NAME a,b | set-policy ALIAS NAME p1,p2 | enable|disable ALIAS NAME
       pinion admin policy  ls ALIAS | info ALIAS NAME | create ALIAS NAME FILE | rm ALIAS NAME
                            | attach ALIAS NAME --user U | --group G | detach ALIAS NAME --user U | --group G
       pinion admin svcacct add ALIAS [--parent USER] [--name N] [--policy FILE] [--expiry 24h] | ls ALIAS [--parent USER]
                            | info ALIAS AK | rm ALIAS AK | enable|disable ALIAS AK
       pinion admin backup-config  ALIAS --out FILE --passphrase-env VAR
       pinion admin restore-config ALIAS FILE --passphrase-env VAR
       pinion admin heal ALIAS[/BUCKET[/PREFIX]] [--dry-run] [--deep] [--no-wait] | heal ALIAS --status
       pinion admin kms status ALIAS | kms key create ALIAS NAME | kms key ls ALIAS
       pinion admin convert status|start|pause ALIAS [--rate KEYS_PER_SECOND] [--workers N]   (MinIO takeover)
       pinion admin pool ls ALIAS | pool decommission|cancel ALIAS INDEX   (several pools)
       pinion admin pool add ALIAS http(s)://NODE{5...8}:9000/data{1...4}   (a running distributed deployment)
```

## pinion minio

Check the drives of a MinIO deployment before an import or takeover (read-only).

```
pinion minio check DRIVE... [--buckets a,b] [--prefix P] [--sample 10000] [--all] [--no-read]

Reads the drives of a MinIO deployment (format "xl" or "xl-single"; DRIVE may
use ellipses such as /data{1...4}) and reports what an import or a takeover
would meet: the xl.meta versions, objects that cannot be read (encrypted or
compressed), keys stored below another key (MinIO does not list them), and
every object whose data does not match its ETag. Only reads: MinIO may keep
running (objects written during the check may then show up as failures).

--sample N checks N keys per bucket spread over its top-level prefixes
(default 10000); --all checks every key; --no-read reads only the metadata.
The IAM section counts the users, policies and other entries MinIO keeps,
without reading their names or contents.
```

## pinion migrate

Migrate buckets and objects from MinIO or any S3 server (plan, run, sync, import).

```
pinion migrate plan SOURCE TARGET [--buckets a,b] [--sample 50] [--max-objects N]
       pinion migrate run  SOURCE TARGET [--buckets a,b] [--workers 4] [--parallel 1] [--versions latest|all] [--retry-until-done] [--dry-run] [--verbose]
       pinion migrate sync SOURCE TARGET [--buckets a,b] [--workers 4] [--parallel 1] [--remove] [--retry-until-done] [--dry-run] [--verbose]
       pinion migrate import DRIVE... TARGET [--plan] [--buckets a,b] [--workers 4] [--parallel 1] [--versions latest|all] [--retry-until-done] [--dry-run] [--verbose]

SOURCE and TARGET are aliases (e.g. "minio" and "local"); ALIAS/BUCKET limits
the migration to one bucket. Objects are copied over the S3 API, so any S3
compatible source works. The source and target listings are compared as
sorted streams, so memory does not grow with the number of objects.

--workers is the number of copies in flight per stream; --parallel N splits
every bucket by its top-level prefixes and runs up to N of them at the same
time (N x workers copies in flight). Progress is saved (--state FILE, by
default under the config directory; --no-state turns it off): when a run
stops, the same command resumes it after the last completed key of every
prefix; --fresh starts over. A run that finished starts over the next time,
comparing everything again (objects already up to date are skipped).

--retry-until-done reruns a run that stopped with an error (an object that
failed after its retries, a lost connection, a listing that failed) from the
saved state after a pause of 10s, doubling up to 5 minutes, until it
finishes. It gives up after an hour without any object copied, and at once
on errors waiting cannot fix (AccessDenied, InvalidAccessKeyId,
SignatureDoesNotMatch). Ctrl+C stops it.

plan lists every object; --max-objects N stops counting a bucket after N
objects (the counts are then lower bounds), for a quick look at very large
buckets. Its progress goes to stderr.

import reads the drives of a stopped MinIO server directly (format "xl" or
"xl-single"; DRIVE may use ellipses such as /data{1...4}), without the MinIO
process: they are opened read-only, missing drives are rebuilt from parity,
and every object is checked against its ETag. --plan reports what would be
migrated, as migrate plan does. Encrypted and compressed objects are not
read; copy them with migrate run while MinIO is up.
```

## pinion trash

Keep deleted and overwritten data recoverable for N days.

```
pinion trash enable|disable|info ALIAS/BUCKET [--days 7d]
```

## pinion quota

Hard size limit of a bucket (writes above it are refused).

```
pinion quota set ALIAS/BUCKET --size SIZE | quota info|clear ALIAS/BUCKET
```

## pinion encrypt

Default server-side encryption of a bucket (SSE-S3 or SSE-KMS).

```
pinion encrypt info|set|clear ALIAS/BUCKET [s3|kms[:KEY]]
```

## pinion lock

Object Lock default retention of a bucket (WORM, ransomware protection).

```
pinion lock info|set|clear ALIAS/BUCKET [governance:30d|compliance:1y]
```

## pinion retention

Object Lock retention of an object version.

```
pinion retention info|set|clear ALIAS/BUCKET/KEY [governance|compliance] [--until TIME|--days N] [--version-id V] [--bypass]
```

## pinion legalhold

Legal hold of an object version.

```
pinion legalhold info|on|off ALIAS/BUCKET/KEY [--version-id V]
```

## pinion restore

Rewind objects to their state at a point in time.

```
pinion restore ALIAS/BUCKET[/PREFIX] --at TIME | --ago 1h [--dry-run]
```

## pinion lifecycle

Manage lifecycle rules (expiration).

```
pinion lifecycle get|set|rm ALIAS/BUCKET [FILE] | lifecycle run ALIAS [--at TIME]
```

## pinion status

Show the protection level and the next steps to improve it.

```
pinion status ALIAS
```

## pinion apply

Apply a declarative configuration (buckets, policies, users, groups).

```
pinion apply -f pinion.yaml ALIAS [--plan]
```

## pinion diff

Show what `pinion apply` would change.

```
pinion diff -f pinion.yaml ALIAS
```

## pinion verify

Scrub stored data for bitrot and missing shards, or compare with the replicas (read-only).

```
pinion verify ALIAS[/BUCKET[/PREFIX]] [--no-deep] | verify --replica ALIAS/BUCKET
```

## pinion replicate

One-way replication of new versions to another S3 server (Pinion, MinIO, AWS S3, R2).

```
pinion replicate add ALIAS/BUCKET --to ALIAS2/BUCKET2 [--id NAME] [--prefix P] [--delete-markers]
       pinion replicate ls ALIAS[/BUCKET] | rm ALIAS/BUCKET | status ALIAS
       pinion replicate resync ALIAS/BUCKET [--all] [--prefix P] [--since TIME|DURATION] [--status pending,failed] [--stop]
       pinion replicate target rm ALIAS ID
```

## pinion backup

Back up buckets to another Pinion: ask and compare a number, or use a receiving code (no keys to copy).

```
pinion backup nearby ALIAS   (the Pinion servers on this network)
       pinion backup connect ALIAS ADDRESS [--buckets a,b] [--future] [--deletes]   (ask; the other server approves)
       pinion backup requests ALIAS | approve ALIAS ID | decline ALIAS ID
       pinion backup receive ALIAS   (show a receiving code: valid 15 minutes, once)
       pinion backup pair ALIAS CODE [--address URL] [--buckets a,b] [--future] [--deletes]
       pinion backup status ALIAS | stop ALIAS LINK | stop-receiving ALIAS LINK
```

## pinion dev

Run a multi-node cluster in one process for learning and tests (chaos enabled).

```
pinion dev [--nodes 4] [--drives 4] [--address 127.0.0.1:9000] [--data DIR] [--no-alias]
```

## pinion cluster

Create (init), join and inspect multi-node clusters with automatic mutual TLS.

```
pinion cluster init --advertise https://HOST:PORT ENDPOINT... [--cluster-dir DIR]
       pinion cluster init --advertise https://HOST:PORT DIR...   (this server's drives become node 1)
       pinion cluster join TOKEN --advertise https://HOST:PORT [--cluster-dir DIR]
       pinion cluster token [--cluster-dir DIR] | status ALIAS | upgrade-check ALIAS | remove ALIAS NODE_URL
       pinion cluster add ALIAS --nodes N [--drives /data{1...4}] | add ALIAS --witness | add ALIAS --status | add ALIAS --cancel
       pinion cluster relayout ALIAS [--dry-run] [--rate 100MB] [--clean-trash] | relayout ALIAS --status [--rate R] | --cancel
       pinion cluster discover ALIAS [--address HOST] | adopt ALIAS ID:CODE... [--witness]
```

## pinion join

Add this machine to a running cluster as a node of a new pool, then run the server.

```
pinion join [TOKEN] [--drives /data{1...4}] [--advertise https://HOST:PORT] [--address :PORT] [--cluster-dir DIR]
```

## pinion service

Run the server as a Windows service (install, start, stop, status, uninstall).

```
pinion service install [--name pinion] [--config-dir DIR] [--manual] [SERVER ARGS...] | service start|stop|status|uninstall [--name pinion]
```

## pinion chaos

Inject drive faults into a dev or PINION_CHAOS=1 server (kill, slow, corrupt, revive).

```
pinion chaos kill-drive|slow-drive|corrupt|revive ALIAS DRIVE [--delay 500ms] [--count 10] | chaos status ALIAS
```

## pinion doctor

Diagnose connectivity, clocks, TLS, protection and local disks.

```
pinion doctor [ALIAS] [--data-dir DIR] [--port 9000]
```

## pinion events

Bucket event notifications (webhooks), replay and dead-letter retry.

```
pinion events add|ls|rm ALIAS/BUCKET ... | events targets|replay|retry ALIAS
```

## pinion plugin

Plugins: WASM and gRPC extensions (status, reload), CLI plugins (pinion-<name> on PATH) and manifests.

```
pinion plugin new NAME --type hook|transform|sink|kms --lang go|rust|ts [--sdk DIR] | plugin test|dev [DIR] | plugin status|reload ALIAS [NAME] | plugin list | plugin validate FILE | plugin apis
```

## pinion mcp

Serve the Model Context Protocol for AI agents (read-only by default; writes need a person's approval).

```
pinion mcp ALIAS [--allow-write [--no-approval]] [--session ID] | mcp approvals ALIAS [--status pending] | mcp approve|reject ALIAS ID... | mcp token ALIAS [--policy JSON-FILE] [--expiry 8h] [--allow-write]
```

## pinion search

Find objects by key, size, age, content type, metadata, tags and contents (text:).

```
pinion search ALIAS[/BUCKET] QUERY... [--limit 100] [--all] [--sort relevance|key] [--per-object 10] [--per-group N] [--all-documents]
```

## pinion wait

Wait until a server is ready (for CI pipelines).

```
pinion wait [--timeout 60s] URL|ALIAS
```

## pinion version

Print version information, or manage bucket versioning.

```
pinion version | version enable|suspend|info ALIAS/BUCKET
```
