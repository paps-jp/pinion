---
title: Quickstart
description: Download Pinion, start a server, create a bucket and store a file in five minutes.
---

## 1. Download

Pick the file for your OS and CPU from the [GitHub releases](https://github.com/paps-jp/pinion/releases) and extract it. It contains the command `pinion` (`pinion.exe` on Windows) and, next to it, the text search plugin; keep them together.

```sh
# Linux (amd64)
curl -LO https://github.com/paps-jp/pinion/releases/download/{{version}}/pinion_{{version}}_linux_amd64.tar.gz
tar -xzf pinion_{{version}}_linux_amd64.tar.gz
sudo mkdir -p /usr/local/lib/pinion
sudo cp -R pinion_{{version}}_linux_amd64/. /usr/local/lib/pinion/
sudo ln -sf /usr/local/lib/pinion/pinion /usr/local/bin/pinion
pinion version
```

On Windows, run this in PowerShell instead:

```powershell
irm https://paps-jp.github.io/pinion/install.ps1 | iex
```

For Docker, macOS and more on Windows, see [Install](/install/).

## 2. Start the server

```sh
pinion server
```

Without arguments, the server:

- stores data in `~/.pinion/data`;
- generates root keys (an access key and a secret key) and saves them in `~/.pinion/credentials.json`;
- registers the alias `local` so that the CLI on this machine can reach it.

It prints where to connect and what to do next:

```text
Pinion {{version}}  (S3 compatible, MinIO compatible)
  S3 API     : http://127.0.0.1:9000
  Console    : http://127.0.0.1:9001
  Data       : /home/you/.pinion/data
  Root user  : admin
  Password   : MgUEttPNstYCW6yzR7mR8XBXh5BmT2a6
  Credentials: /home/you/.pinion/credentials.json (generated)
  Health     : http://127.0.0.1:9000/minio/health/ready
  Protection : level 0 - single drive, no redundancy: a disk failure loses data
  Next step  : pinion mb local/my-bucket   (alias "local" points to this server)
```

> [!TIP]
> To choose the keys yourself, set `PINION_ROOT_USER` and `PINION_ROOT_PASSWORD` (or MinIO's `MINIO_ROOT_USER` and `MINIO_ROOT_PASSWORD`) before starting the server. The password needs at least 8 characters.

## 3. Create a bucket and store a file

Open another terminal and use the `pinion` command. Paths that start with `local/` refer to the server registered in step 2.

```sh
pinion mb --trash 7d local/photos       # create a bucket (keep deleted or overwritten data for 7 days)
pinion cp ./cat.jpg local/photos/       # upload a file
pinion ls local/photos                  # list
pinion cat local/photos/cat.jpg > copy.jpg   # download
pinion rm local/photos/cat.jpg          # delete (recoverable from the trash)
```

```text
Bucket created successfully `local/photos`. Trash enabled (7 days).
`./cat.jpg` -> `local/photos/cat.jpg` (182KiB)
[2026-11-30 10:00:00 JST]   182KiB cat.jpg
```

Add `--recursive` to copy a whole folder.

```sh
pinion cp --recursive ./site/ local/www/
```

## 4. Open the console

Open [http://localhost:9001](http://localhost:9001) in a browser and sign in with the `Root user` and `Password` printed in step 2. You can manage buckets and objects, add users and check the protection level. See [Web Console](/console/).

## 5. Connect other S3 clients

Pinion speaks the S3 API, so the aws CLI and the SDKs of every language work as they are. Use `http://127.0.0.1:9000` as the endpoint and path-style addressing.

```sh
export AWS_ACCESS_KEY_ID=admin
export AWS_SECRET_ACCESS_KEY=MgUEttPNstYCW6yzR7mR8XBXh5BmT2a6
export AWS_REGION=us-east-1
aws --endpoint-url http://127.0.0.1:9000 s3 ls s3://photos
```

Examples for Python (boto3), Go, JavaScript and more are in [Clients](/client/).

## Next steps

- [Protect data](/data-protection/): the trash, point-in-time restore and protection levels.
- [Users and access](/iam/): create users for each purpose instead of handing out the root keys.
- [Distributed setups](/distributed/): spread data over 4 or more drives so that a failed disk does not lose data.
- [Operations](/operations/): TLS, metrics, diagnostics and configuration files.
