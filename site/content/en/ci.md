---
title: CI and tests
description: Run a throwaway S3 server in CI jobs and tests with dev mode, startup buckets, pinion wait, the GitHub Action and Testcontainers.
---

Pinion is built to be started fresh for every CI job or test run. In dev mode it runs with fixed credentials and keeps its data in a temporary directory. It can create buckets and load local files at startup, and `pinion wait` blocks until it is ready. This page shows how to use it from shell scripts, GitHub Actions, GitLab CI, docker compose and Go tests (Testcontainers).

## Start in dev mode

`--dev` starts the server with settings meant for tests.

```sh
pinion server --dev
```

```text
Pinion {{version}}  (S3 compatible, MinIO compatible)
  DEV MODE   : data is temporary and deleted on exit; fsync disabled
  S3 API     : http://127.0.0.1:9000
  Console    : http://127.0.0.1:9001
  Data       : /tmp/pinion-dev-2507229360
  Root user  : pinionadmin
  Password   : pinionadmin
  Credentials: dev-default
  Health     : http://127.0.0.1:9000/minio/health/ready
  Protection : level 0 - single drive, no redundancy: a disk failure loses data
  Next step  : pinion mb local/my-bucket   (alias "local" points to this server)
```

Dev mode differs from a normal start in these ways:

| Setting | Dev mode | Normal start |
|---|---|---|
| Root credentials | `pinionadmin` / `pinionadmin`; `PINION_ROOT_USER` and `PINION_ROOT_PASSWORD` take precedence when set | The environment, else `~/.pinion/credentials.json` (generated when missing) |
| Data location | Without a directory argument, a temporary directory that is deleted on exit | `~/.pinion/data` |
| fsync (flushing writes to disk) | Off; `PINION_FSYNC=1` turns it on | On |
| Fault injection (`pinion chaos`) | Allowed | Only with `PINION_CHAOS=1` |
| SSE-C over plain HTTP | Accepted | Only with `PINION_SSEC_INSECURE=1` |
| `pinion mcp --no-approval` | Allowed | Refused |

- The environment variable `PINION_DEV=1` has the same effect as `--dev`.
- When you pass a directory (`pinion server --dev /data`), dev mode uses it and does not delete it on exit.
- The temporary directory is removed on a clean shutdown (Ctrl+C or SIGTERM). If the process is killed, the directory can stay behind.
- Like a normal start, dev mode registers the alias `local`. Add `--no-alias` when the CI job must not touch the CLI configuration.

> [!WARNING]
> Dev mode uses publicly known credentials and does not fsync. Never use it in production or on a network others can reach.

## Prepare buckets and test data

### Create buckets at startup

Pass a comma-separated list to `--buckets` (or `PINION_BUCKETS`). Buckets that already exist are kept as they are.

```sh
pinion server --dev --buckets artifacts,cache
```

### Load a directory

With `--seed DIR` (or `PINION_SEED`), every directory directly under `DIR` becomes a bucket and the files inside it become objects.

```text
fixtures/
├── images/            → bucket images
│   └── cat.jpg        → images/cat.jpg
└── docs/              → bucket docs
    └── 2026/a.json    → docs/2026/a.json
```

```sh
pinion server --dev --seed ./fixtures
```

- Plain files directly under `DIR` are ignored.
- The Content-Type comes from the file extension.
- `--seed` can be combined with `--buckets`.

### Server settings used in CI

| Flag | Environment variable | Default | Meaning |
|---|---|---|---|
| `--dev` | `PINION_DEV=1` | off | Start in dev mode |
| `--buckets a,b` | `PINION_BUCKETS` | none | Buckets to create at startup |
| `--seed DIR` | `PINION_SEED` | none | Directory to load at startup (`DIR/<bucket>/<key>`) |
| `--address` | `PINION_ADDRESS` (`MINIO_ADDRESS`) | `:9000` | S3 API listen address; `127.0.0.1:0` picks a free port |
| `--console-address` | `PINION_CONSOLE_ADDRESS` (`MINIO_CONSOLE_ADDRESS`) | `:9001` | Web Console listen address; `off` disables it. When the default port is busy, the server starts without the console and logs a warning |
| `--no-alias` | none | off | Do not register the alias `local` |
| `--trash-default 7d` | `PINION_TRASH_DEFAULT` | none | Enable the trash on every new bucket |
| none | `PINION_FSYNC` | `0` in dev mode | `1` turns fsync on |

## Wait for the server

Start the server in the background, then let `pinion wait` block until it is ready. It polls `/minio/health/ready` until the server answers 200.

```sh
pinion server --dev --buckets artifacts &
pinion wait http://127.0.0.1:9000
```

```text
http://127.0.0.1:9000 is ready (waited 255ms)
```

| Flag | Default | Meaning |
|---|---|---|
| `--timeout` | `60s` | Give up with exit code 1 when the server is not ready by then |
| `--interval` | `250ms` | Time between polls |
| `--ca FILE` | none | CA certificate of a server with a self-signed certificate |
| `--ready` | none | Accepted for readability only (`pinion wait --ready URL`) |

You can pass an alias instead of a URL (`pinion wait local`).

### Use a free port

Parallel jobs on one machine can collide on the port. `--address 127.0.0.1:0` lets the system pick a free port. With `--output json` the startup banner is a JSON document, so you can read the `endpoint` from it.

```sh
pinion --output json server --dev --no-alias --address 127.0.0.1:0 --console-address off > pinion.json &
```

```json
{"credentials":"dev-default","dataDir":"/tmp/pinion-dev-1890108841","dev":true,"drives":["/tmp/pinion-dev-1890108841"],"endpoint":"http://127.0.0.1:51611","health":"http://127.0.0.1:51611/minio/health/ready","protectionLevel":0,"rootPassword":"pinionadmin","rootUser":"pinionadmin","status":"ready","version":"{{version}}"}
```

## GitHub Actions

The repository's `action.yml` starts a Pinion container in dev mode, waits until it is ready and exports environment variables for the following steps. It needs a runner with Docker, such as `ubuntu-latest`.

### Example workflow

```yaml
name: test
on: [push, pull_request]

jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4

      - id: pinion
        uses: paps-jp/pinion@{{version}}
        with:
          buckets: artifacts,cache

      # AWS_ENDPOINT_URL and the keys are set, so the aws CLI and SDKs work as is
      - run: aws s3 cp build.zip s3://artifacts/

      - run: go test ./...
        env:
          S3_ENDPOINT: ${{ steps.pinion.outputs.endpoint }}
```

### Inputs

| Input | Default | Meaning |
|---|---|---|
| `image` | `ghcr.io/paps-jp/pinion` | Container image to run |
| `version` | `{{version}}` | Image tag |
| `port` | `9000` | Host port for the S3 API |
| `root-user` | `pinionadmin` | Access key (at least 3 characters) |
| `root-password` | `pinionadmin` | Secret key (at least 8 characters) |
| `buckets` | empty | Buckets to create at startup (comma-separated) |
| `export-aws-env` | `true` | Export environment variables for later steps |

### Outputs

| Output | Example | Meaning |
|---|---|---|
| `endpoint` | `http://127.0.0.1:9000` | S3 API URL |

### Exported environment variables

When `export-aws-env` is `true`, later steps see these variables:

| Variable | Value |
|---|---|
| `AWS_ACCESS_KEY_ID` | The `root-user` input |
| `AWS_SECRET_ACCESS_KEY` | The `root-password` input |
| `AWS_REGION` | `us-east-1` |
| `AWS_ENDPOINT_URL` | `http://127.0.0.1:<port>` |
| `MC_HOST_pinion` | `http://<root-user>:<root-password>@127.0.0.1:<port>` (the alias `pinion` for the `pinion` CLI and `mc`) |

### Use the pinion CLI

Install `pinion` on the runner and the alias `pinion` works right away through `MC_HOST_pinion`. This is also the place to load test data, since the action has no input for `--seed`.

```yaml
      - run: |
          curl -sSL https://github.com/paps-jp/pinion/releases/download/{{version}}/pinion_{{version}}_linux_amd64.tar.gz | tar -xz
          sudo install pinion_{{version}}_linux_amd64/pinion /usr/local/bin/
          pinion cp --recursive ./fixtures/ pinion/artifacts/
          pinion ls --recursive pinion/artifacts
```

> [!NOTE]
> The action names its container `pinion`, so it can run only once per job. It does not publish the Web Console port. When the server is not ready within 30 seconds, the step prints `docker logs pinion` and fails.

## GitLab CI

In GitLab CI, run the Pinion image as a service. Job variables are passed to services too, so `PINION_BUCKETS` creates the buckets. The Pinion image has no shell, so the job itself runs in another image.

```yaml
test:
  image: golang:1.24
  services:
    - name: ghcr.io/paps-jp/pinion:{{version}}
      alias: pinion
      command: ["server", "--dev", "/data"]
  variables:
    PINION_BUCKETS: artifacts,cache
    AWS_ACCESS_KEY_ID: pinionadmin
    AWS_SECRET_ACCESS_KEY: pinionadmin
    AWS_REGION: us-east-1
    AWS_ENDPOINT_URL: http://pinion:9000
  script:
    - curl -sSL https://github.com/paps-jp/pinion/releases/download/{{version}}/pinion_{{version}}_linux_amd64.tar.gz | tar -xz
    - ./pinion_{{version}}_linux_amd64/pinion wait --timeout 60s http://pinion:9000
    - go test ./...
```

## docker compose

The image has a health check built on `pinion wait`. With `condition: service_healthy` in `depends_on`, the application starts only after Pinion is ready.

```yaml
services:
  pinion:
    image: ghcr.io/paps-jp/pinion:{{version}}
    command: ["server", "--dev", "--buckets", "artifacts,cache", "--seed", "/fixtures", "/data"]
    ports:
      - "9000:9000"
      - "9001:9001"     # Web Console (only when you need it)
    volumes:
      - ./fixtures:/fixtures:ro

  app:
    build: .
    depends_on:
      pinion:
        condition: service_healthy
    environment:
      AWS_ENDPOINT_URL: http://pinion:9000
      AWS_ACCESS_KEY_ID: pinionadmin
      AWS_SECRET_ACCESS_KEY: pinionadmin
      AWS_REGION: us-east-1
```

With plain docker:

```sh
docker run --rm -d --name pinion -p 9000:9000 ghcr.io/paps-jp/pinion:{{version}} server --dev --buckets artifacts /data
pinion wait http://127.0.0.1:9000
```

> [!NOTE]
> The image runs as a non-root user (UID 65532). Files you mount for `--seed` must be readable by that user.

## Go tests (Testcontainers)

The module `github.com/paps-jp/pinion/testcontainers/go` for [Testcontainers for Go](https://golang.testcontainers.org/) starts a Pinion container inside a test and removes it afterwards. It is a separate Go module, so it adds no dependencies to the Pinion server. It needs Docker.

```sh
go get github.com/paps-jp/pinion/testcontainers/go
```

### Example test

```go
package storage_test

import (
	"bytes"
	"context"
	"testing"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/testcontainers/testcontainers-go"

	pinion "github.com/paps-jp/pinion/testcontainers/go"
)

func TestUpload(t *testing.T) {
	testcontainers.SkipIfProviderIsNotHealthy(t)
	ctx := context.Background()

	ctr, err := pinion.Run(ctx, pinion.DefaultImage, pinion.WithBuckets("artifacts"))
	testcontainers.CleanupContainer(t, ctr)
	if err != nil {
		t.Fatal(err)
	}

	addr, err := ctr.ConnectionString(ctx) // e.g. 127.0.0.1:49153
	if err != nil {
		t.Fatal(err)
	}
	mc, err := minio.New(addr, &minio.Options{Creds: credentials.NewStaticV4(ctr.Username, ctr.Password, "")})
	if err != nil {
		t.Fatal(err)
	}
	body := []byte("hello")
	if _, err := mc.PutObject(ctx, "artifacts", "hello.txt", bytes.NewReader(body), int64(len(body)), minio.PutObjectOptions{}); err != nil {
		t.Fatal(err)
	}
}
```

With an AWS SDK, pass `ctr.S3URL(ctx)` (`http://host:port`) as the endpoint and use path-style addressing.

### Options

| Option | Meaning |
|---|---|
| `pinion.WithUsername(user)` | Root user (at least 3 characters); default `pinionadmin` |
| `pinion.WithPassword(password)` | Root password (at least 8 characters); default `pinionadmin` |
| `pinion.WithBuckets("a", "b")` | Buckets to create at startup |
| `pinion.WithTrashDefault("7d")` | Enable the trash on every new bucket |
| `pinion.WithConsole()` | Also expose the Web Console port (9001) |

The standard testcontainers-go options (`testcontainers.WithEnv` and others) work too. For example, `testcontainers.WithEnv(map[string]string{"PINION_REGION": "eu-west-1"})` sets any other `PINION_*` variable.

### Endpoints and credentials

| Name | Returns |
|---|---|
| `ctr.ConnectionString(ctx)` | `host:port`, ready for minio-go's `minio.New` |
| `ctr.S3URL(ctx)` | `http://host:port`, for `AWS_ENDPOINT_URL` or `pinion alias set` |
| `ctr.ConsoleURL(ctx)` | Web Console URL (only with `WithConsole()`) |
| `ctr.Username` / `ctr.Password` | The root credentials in use |
| `pinion.DefaultImage` | `ghcr.io/paps-jp/pinion:{{version}}` |

The container does not use dev mode: it runs `server /data --no-alias` with `PINION_FSYNC=0`. Data lives inside the container and goes away with it. `Run` returns once `/minio/health/ready` answers.

## Machine-readable results

### --output json

Every command supports `--output json` (also `-o json` or `--json`). Results go to stdout as one JSON document per line; errors go to stderr as JSON. The flag can appear anywhere on the command line.

```sh
pinion --output json ls local
```

```json
{"created":"2026-11-29T19:53:00.404Z","name":"artifacts","type":"bucket"}
{"created":"2026-11-29T19:53:00.407Z","name":"cache","type":"bucket"}
```

Errors can carry a `hint` that says how to fix them.

```json
{"status":"error","error":{"code":"AccessDenied","hint":"executables are not allowed","message":"The write was rejected by the policy hook webhook:put: executables are not allowed"}}
```

### Exit codes

| Exit code | Meaning |
|---|---|
| `0` | Success |
| `1` | Error (a server error, a failed connection, `pinion wait` timing out, ...) |
| `2` | Usage error (unknown command or flag, missing arguments) |

## Troubleshooting

- **`pinion wait` times out**: check the server log (`docker logs pinion` for a container). A busy port stops the server with `listen on ...`.
- **A warning says the console port is in use**: the S3 API still runs. Add `--console-address off` when you do not need the console.
- **`the root password must be at least 8 characters`**: make `PINION_ROOT_PASSWORD` (the action's `root-password`) at least 8 characters long. The user needs at least 3.
- **The SDK puts the bucket name into the host name**: turn on path-style addressing. See [Use from clients](/client/) for each SDK.

## Related

- [Quickstart](/quickstart/)
- [Install](/install/)
- [Use from clients](/client/)
- [Distributed deployments](/distributed/): `pinion dev` runs a multi-node cluster in one process for fault drills.
- [CLI reference](/reference/cli/)
- [Environment variables](/reference/environment/)
- [Error codes](/reference/errors/)
