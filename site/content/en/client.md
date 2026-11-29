---
title: Use from clients
description: Connect to Pinion from the built-in pinion CLI, the aws CLI, rclone and the S3 SDKs, with the endpoint, region, addressing style and presigned URLs explained.
---

Pinion speaks the same API as Amazon S3. Besides the built-in `pinion` command, the aws CLI, rclone, the AWS SDKs, minio-go and other S3 clients work once you point them at Pinion. This page lists what a client needs to connect, explains the `pinion` CLI, and gives configuration examples for the common tools and SDKs.

## What a client needs

Every client needs these five settings:

| Setting | Value | Notes |
|---|---|---|
| Endpoint | `http://<host>:9000` | The S3 API URL; `https://` when TLS is configured. Change the port with `--address` (`PINION_ADDRESS`) |
| Access key | The access key of root or an IAM user | Give applications their own IAM users (see [Users and permissions](/iam/)) |
| Secret key | The secret key that belongs to the access key | |
| Region | `us-east-1` | Change it with the server's `--region` (`PINION_REGION`) |
| Addressing style | Path-style | URLs of the form `http://host:9000/bucket/key`. Virtual-host style [needs a setting](#use-virtual-host-style) |

> [!NOTE]
> Requests are signed with AWS Signature Version 4 (SigV4). Signature Version 2 and SigV4a are not supported (only the policy of HTML form uploads, POST Object, may also be signed with V2).

## The pinion CLI

`pinion` is one binary that is both the server and the client; see [Install](/install/). Targets are written as `alias/bucket/key`, where an alias is a short name for a server URL and its keys.

### Register an alias

`pinion server` registers the alias `local` for the CLI on the same machine (`--no-alias` turns this off). Register other servers with `pinion alias set`.

1. Register an alias.

   ```sh
   pinion alias set prod https://s3.example.com:9000 ACCESS_KEY SECRET_KEY
   ```

   ```text
   Added alias "prod" -> https://s3.example.com:9000
   ```

2. List the aliases.

   ```sh
   pinion alias ls
   ```

   ```text
   local        http://127.0.0.1:9000  (access key admin)
   prod         https://s3.example.com:9000  (access key ACCESS_KEY)
   ```

3. Remove an alias you no longer need.

   ```sh
   pinion alias rm prod
   ```

| Subcommand | Meaning |
|---|---|
| `alias set NAME URL ACCESS_KEY SECRET_KEY [--ca FILE] [--region REGION]` | Register an alias (overwrites the same name); `--ca` adds a CA certificate to trust, `--region` sets the region requests are signed for |
| `alias ls` | List the aliases (also `alias list`) |
| `alias rm NAME` | Remove an alias (also `alias remove`) |

Aliases are saved in `~/.pinion/config.json` (moved with `PINION_CONFIG_DIR`) with mode 0600. Alias names cannot contain `/`, `\` or `:`. The CLI signs requests for `us-east-1`; for a server in another region, register the alias with `--region`, such as `--region ap-northeast-1`.

### Pass a server in the environment

Instead of saving an alias in a file, you can pass it in an environment variable, which is handy in CI and containers. The format is `http(s)://ACCESS_KEY:SECRET_KEY@host:port`, and the `MC_HOST_<alias>` variables of the MinIO Client (mc) work as well.

```sh
export PINION_HOST_ci=http://pinionadmin:pinionadmin@127.0.0.1:9000
pinion ls ci
```

An alias is looked up in `PINION_HOST_<alias>`, then `MC_HOST_<alias>`, then `config.json`; the environment wins when the same name exists in both. Percent-encode special characters of a secret key in the URL (`@` becomes `%40`).

### Paths

| Path | Meaning |
|---|---|
| `local` | The server of alias `local` (lists its buckets) |
| `local/photos` | Bucket `photos` |
| `local/photos/2026/` | Keys in `photos` that start with `2026/` |
| `local/photos/2026/cat.jpg` | Object `2026/cat.jpg` |
| `./cat.jpg`, `/home/you/cat.jpg`, `C:\cat.jpg` | Local files |

When the part before the first `/` is a registered alias, the path is remote. Paths starting with `.` or `/`, and Windows paths with a drive letter, are always local. To name a local file that has the same name as an alias, prefix it with `./`.

### Create and remove buckets

```sh
pinion mb local/photos                     # create
pinion mb --ignore-existing local/photos   # no error if it already exists (also -p)
pinion mb --trash 7d local/docs            # keep deleted and overwritten data for 7 days
pinion mb --lock governance:30d local/backups   # create with Object Lock
pinion rb local/photos                     # remove an empty bucket
pinion rb --force local/photos             # remove the objects, then the bucket
pinion rb --force --dry-run local/photos   # only show what would be removed
```

```text
Bucket created successfully `local/photos`.
```

`--trash` is covered in [Protect data](/data-protection/) and `--lock` in [Object Lock](/object-lock/).

### List

```sh
pinion ls local                    # buckets
pinion ls local/photos             # one level (folders are shown as PRE)
pinion ls --recursive local/photos # every key (also -r)
pinion ls --versions local/photos  # every version and delete marker
```

```text
[                       ]       PRE docs/
[2026-11-30 10:00:00 JST]        6B hello.txt
```

### Copy

`pinion cp SOURCE... TARGET` copies from local to server, server to local, or server to server.

```sh
pinion cp ./cat.jpg local/photos/                  # upload (key cat.jpg)
pinion cp ./cat.jpg local/photos/pets/tama.jpg     # upload with a given key
pinion cp a.jpg b.jpg local/photos/2026/           # several files at once
pinion cp local/photos/cat.jpg ./                  # download
pinion cp local/photos/cat.jpg local/backup/       # copy within the server
pinion cp local/photos/cat.jpg prod/photos/        # copy to another server
```

```text
`./cat.jpg` -> `local/photos/cat.jpg` (182KiB)
```

To copy a directory or a set of keys, add `--recursive` (`-r`).

```sh
pinion cp --recursive ./site/ local/www/            # contents of site under www/
pinion cp --recursive local/www/ ./site-copy/       # everything under www/ into site-copy
pinion cp --recursive local/photos/2026/ prod/archive/2026/
```

- An upload puts the contents of the directory under the target key; the directory name itself is not included.
- A download or a server-to-server copy drops the source key up to its last `/`. `local/www/` copies the contents of `www/`; `local/www` (no slash) copies them including `www/`.
- Files larger than 64 MiB are sent as multipart uploads (16 MiB parts) automatically. Copies within one server of up to 64 MiB use a server-side copy (CopyObject).
- Downloads are written to a temporary file and then renamed, so a failed download leaves no broken file. Keys that would land outside the target directory (such as `../`) are skipped.

### Remove

```sh
pinion rm local/photos/cat.jpg                        # remove one object
pinion rm --recursive --dry-run local/photos/2025/    # show what would be removed
pinion rm --recursive --force local/photos/2025/      # remove everything under the prefix
```

```text
Removed `local/photos/cat.jpg`.
```

`--recursive` refuses to run without `--force` (previewing with `--dry-run` is allowed). This guard keeps a mistyped command from emptying a bucket. In a bucket with the trash enabled, removed data can be recovered (see [Protect data](/data-protection/)).

### Read objects

```sh
pinion cat local/photos/notes.txt          # write to stdout (several keys are written one after another)
pinion cat local/photos/cat.jpg > copy.jpg
pinion stat local/photos/hello.txt         # show the metadata
```

```text
Name      : local/photos/hello.txt
Date      : 2026-11-30 10:00:00 JST
Size      : 6B (6 bytes)
ETag      : b1946ac92492d2347c6235b4d2611184
Type      : text/plain; charset=utf-8
```

### JSON output

Every command accepts `--output json` (also `-o json` or `--json`). It prints one JSON document per line, ready for `jq` or a script. Global flags may appear anywhere on the command line.

```sh
pinion ls --recursive local/photos --output json
```

```json
{"etag":"b1946ac92492d2347c6235b4d2611184","key":"hello.txt","lastModified":"2026-11-29T19:50:55.791Z","size":6,"type":"object"}
```

Errors go to stderr in this form; `hint` is present only when there is advice:

```json
{"status":"error","error":{"code":"NoSuchKey","message":"The specified key does not exist."}}
```

The JSON field names are a stable contract: fields may be added, but are never renamed or removed.

### Exit codes

| Code | Meaning |
|---|---|
| `0` | Success |
| `1` | Error (a server error, a failed connection and so on) |
| `2` | Usage error (wrong flags or arguments, an unknown alias and so on) |

In text mode, errors are printed as `pinion: <code>: <message>`, sometimes followed by a `hint:` line.

```text
pinion: BucketNotEmpty: The bucket you tried to delete is not empty.
  hint: Delete all objects first, e.g. `pinion rb --force local/<bucket>`.
```

### Self-signed certificates

When a TLS server uses a self-signed certificate, do one of the following:

- Register the CA certificate with the alias (recommended): `pinion alias set dev https://127.0.0.1:9000 KEY SECRET --ca ./public.crt`
- Skip certificate verification (development only): `pinion --insecure ls dev`

The certificate created by `pinion server --dev --tls` is registered with the alias `local` automatically, so neither is needed there.

### Other commands

| Command | Purpose | Details |
|---|---|---|
| `pinion version enable\|suspend\|info ALIAS/BUCKET` | Bucket versioning | [Protect data](/data-protection/) |
| `pinion trash`, `pinion restore` | Trash, point-in-time restore | [Protect data](/data-protection/) |
| `pinion search ALIAS[/BUCKET] QUERY` | Search by tags, size, time and more | [AI agents](/ai-agents/) |
| `pinion wait URL\|ALIAS` | Wait until a server is ready | [CI](/ci/) |
| `pinion admin ...` | Users, groups, policies | [Users and permissions](/iam/) |
| `pinion doctor`, `pinion status` | Diagnostics, protection level | [Operations](/operations/) |

Every command and flag is listed in the [CLI reference](/reference/cli/). Typing `pinion foo` runs `pinion-foo` from your PATH (see [Plugins](/plugins/)).

## aws CLI

1. Pass the endpoint and keys in the environment. `AWS_ENDPOINT_URL` works with aws CLI v2 (2.13 or later).

   ```sh
   export AWS_ACCESS_KEY_ID=admin
   export AWS_SECRET_ACCESS_KEY=YOUR-SECRET-KEY
   export AWS_REGION=us-east-1
   export AWS_ENDPOINT_URL=http://127.0.0.1:9000
   ```

   To keep it in a profile, write `~/.aws/config` (and put the keys under `[pinion]` in `~/.aws/credentials`):

   ```ini
   [profile pinion]
   region = us-east-1
   endpoint_url = http://127.0.0.1:9000
   s3 =
     addressing_style = path
   ```

2. Run commands. With the profile, add `--profile pinion`.

   ```sh
   aws s3 mb s3://photos
   aws s3 cp ./cat.jpg s3://photos/
   aws s3 ls s3://photos/
   aws s3 sync ./site s3://www/
   aws s3api list-object-versions --bucket photos
   aws s3 presign s3://photos/cat.jpg --expires-in 3600
   ```

With older aws CLI versions, add `--endpoint-url http://127.0.0.1:9000` to every command.

## rclone

1. Add a remote to `~/.config/rclone/rclone.conf` (`%APPDATA%\rclone\rclone.conf` on Windows), or create it interactively with `rclone config`.

   ```ini
   [pinion]
   type = s3
   provider = Other
   access_key_id = admin
   secret_access_key = YOUR-SECRET-KEY
   endpoint = http://127.0.0.1:9000
   region = us-east-1
   force_path_style = true
   ```

2. Run commands.

   ```sh
   rclone lsd pinion:
   rclone copy ./photos pinion:photos/2026
   rclone sync ./site pinion:www --dry-run
   rclone check ./site pinion:www
   ```

## MinIO Client (mc)

The `pinion` CLI accepts commands shaped like mc's (`alias`, `mb`, `ls`, `cp`, `rm`, `cat`, `stat` and others) and the same `MC_HOST_<alias>` variables. When moving from mc, many scripts only need `mc` replaced with `pinion`. Not every subcommand and flag is the same, though; check the [CLI reference](/reference/cli/).

mc itself should work for S3 operations (`mc alias set`, `mc ls`, `mc cp`, `mc mirror` and so on). Pinion is tested with minio-go, the library mc uses, but not yet with mc itself. The `mc admin` commands are not supported; use `pinion admin` for administration.

```sh
mc alias set pinion http://127.0.0.1:9000 admin YOUR-SECRET-KEY
mc ls pinion
mc mirror ./site pinion/www
```

## SDKs

With every SDK, set four things: the endpoint, the keys, the region `us-east-1` and path-style addressing. The examples read the keys from the environment variables `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`.

> [!TIP]
> Recent AWS SDKs and the aws CLI add checksums (such as CRC32 or CRC64NVME) to uploads by default. Pinion supports them, so there is no need to turn checksums off.

### Python (boto3)

```python
import os
import boto3
from botocore.config import Config

s3 = boto3.client(
    "s3",
    endpoint_url="http://127.0.0.1:9000",
    aws_access_key_id=os.environ["AWS_ACCESS_KEY_ID"],
    aws_secret_access_key=os.environ["AWS_SECRET_ACCESS_KEY"],
    region_name="us-east-1",
    config=Config(signature_version="s3v4", s3={"addressing_style": "path"}),
)

s3.create_bucket(Bucket="py-bucket")
s3.put_object(Bucket="py-bucket", Key="hello.txt", Body=b"hello from boto3")
s3.upload_file("report.pdf", "py-bucket", "reports/report.pdf")  # multipart for large files

for o in s3.list_objects_v2(Bucket="py-bucket").get("Contents", []):
    print(o["Key"], o["Size"])

print(s3.get_object(Bucket="py-bucket", Key="hello.txt")["Body"].read())
```

> [!WARNING]
> Always set `signature_version="s3v4"` with boto3. Without it, `generate_presigned_url` creates Signature Version 2 URLs, which Pinion answers with `400 Bad Request`.

### Go (AWS SDK for Go v2)

```go
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func main() {
	ctx := context.Background()
	client := s3.New(s3.Options{
		BaseEndpoint: aws.String("http://127.0.0.1:9000"),
		Region:       "us-east-1",
		Credentials: credentials.NewStaticCredentialsProvider(
			os.Getenv("AWS_ACCESS_KEY_ID"), os.Getenv("AWS_SECRET_ACCESS_KEY"), ""),
		UsePathStyle: true,
	})

	if _, err := client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String("go-bucket")}); err != nil {
		log.Fatal(err)
	}
	if _, err := client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String("go-bucket"),
		Key:    aws.String("hello.txt"),
		Body:   strings.NewReader("hello from Go"),
	}); err != nil {
		log.Fatal(err)
	}
	out, err := client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String("go-bucket")})
	if err != nil {
		log.Fatal(err)
	}
	for _, o := range out.Contents {
		fmt.Println(aws.ToString(o.Key), aws.ToInt64(o.Size))
	}
}
```

When you load the shared configuration with `config.LoadDefaultConfig`, set the endpoint and path-style addressing in the same way: `s3.NewFromConfig(cfg, func(o *s3.Options) { o.BaseEndpoint = aws.String("http://127.0.0.1:9000"); o.UsePathStyle = true })`.

### Go (minio-go)

```go
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

func main() {
	ctx := context.Background()
	mc, err := minio.New("127.0.0.1:9000", &minio.Options{
		Creds:        credentials.NewStaticV4(os.Getenv("AWS_ACCESS_KEY_ID"), os.Getenv("AWS_SECRET_ACCESS_KEY"), ""),
		Secure:       false, // true for a server with TLS
		Region:       "us-east-1",
		BucketLookup: minio.BucketLookupPath,
	})
	if err != nil {
		log.Fatal(err)
	}
	if err := mc.MakeBucket(ctx, "minio-go-bucket", minio.MakeBucketOptions{}); err != nil {
		log.Fatal(err)
	}
	body := strings.NewReader("hello from minio-go")
	if _, err := mc.PutObject(ctx, "minio-go-bucket", "hello.txt", body, body.Size(),
		minio.PutObjectOptions{ContentType: "text/plain"}); err != nil {
		log.Fatal(err)
	}
	for o := range mc.ListObjects(ctx, "minio-go-bucket", minio.ListObjectsOptions{Recursive: true}) {
		if o.Err != nil {
			log.Fatal(o.Err)
		}
		fmt.Println(o.Key, o.Size)
	}
}
```

minio-go takes the endpoint as `host:port` without `http://`.

### JavaScript (AWS SDK for JavaScript v3)

Install it with `npm install @aws-sdk/client-s3 @aws-sdk/s3-request-presigner`. The example is a Node.js ES module.

```js
import { S3Client, CreateBucketCommand, PutObjectCommand, GetObjectCommand, ListObjectsV2Command } from "@aws-sdk/client-s3";

const s3 = new S3Client({
  endpoint: "http://127.0.0.1:9000",
  region: "us-east-1",
  forcePathStyle: true,
  credentials: {
    accessKeyId: process.env.AWS_ACCESS_KEY_ID,
    secretAccessKey: process.env.AWS_SECRET_ACCESS_KEY,
  },
});

await s3.send(new CreateBucketCommand({ Bucket: "js-bucket" }));
await s3.send(new PutObjectCommand({ Bucket: "js-bucket", Key: "hello.txt", Body: "hello from JavaScript" }));

const list = await s3.send(new ListObjectsV2Command({ Bucket: "js-bucket" }));
for (const o of list.Contents ?? []) console.log(o.Key, o.Size);

const obj = await s3.send(new GetObjectCommand({ Bucket: "js-bucket", Key: "hello.txt" }));
console.log(await obj.Body.transformToString());
```

To call Pinion directly from a browser, set CORS rules on the bucket (PutBucketCors).

### Java (AWS SDK for Java 2.x)

```text
import java.net.URI;
import software.amazon.awssdk.auth.credentials.AwsBasicCredentials;
import software.amazon.awssdk.auth.credentials.StaticCredentialsProvider;
import software.amazon.awssdk.core.sync.RequestBody;
import software.amazon.awssdk.regions.Region;
import software.amazon.awssdk.services.s3.S3Client;

S3Client s3 = S3Client.builder()
    .endpointOverride(URI.create("http://127.0.0.1:9000"))
    .region(Region.US_EAST_1)
    .forcePathStyle(true)
    .credentialsProvider(StaticCredentialsProvider.create(AwsBasicCredentials.create(
        System.getenv("AWS_ACCESS_KEY_ID"), System.getenv("AWS_SECRET_ACCESS_KEY"))))
    .build();

s3.createBucket(b -> b.bucket("java-bucket"));
s3.putObject(b -> b.bucket("java-bucket").key("hello.txt"), RequestBody.fromString("hello from Java"));
s3.listObjectsV2(b -> b.bucket("java-bucket")).contents()
    .forEach(o -> System.out.println(o.key() + " " + o.size()));
```

### .NET (AWS SDK for .NET)

Use the `AWSSDK.S3` NuGet package.

```text
using Amazon.S3;
using Amazon.S3.Model;

var config = new AmazonS3Config
{
    ServiceURL = "http://127.0.0.1:9000",
    ForcePathStyle = true,
    AuthenticationRegion = "us-east-1",
};
using var s3 = new AmazonS3Client(
    Environment.GetEnvironmentVariable("AWS_ACCESS_KEY_ID"),
    Environment.GetEnvironmentVariable("AWS_SECRET_ACCESS_KEY"),
    config);

await s3.PutBucketAsync("dotnet-bucket");
await s3.PutObjectAsync(new PutObjectRequest { BucketName = "dotnet-bucket", Key = "hello.txt", ContentBody = "hello from .NET" });
var list = await s3.ListObjectsV2Async(new ListObjectsV2Request { BucketName = "dotnet-bucket" });
foreach (var o in list.S3Objects) Console.WriteLine($"{o.Key} {o.Size}");
```

## Region

Pinion's region is `us-east-1` by default. Start the server with `--region` (`PINION_REGION`, or MinIO's `MINIO_REGION`) to change it, and configure clients with the same region. Some SDKs refuse to start without a region, or build the endpoint from it, so set the region even when you give an explicit endpoint.

## Use virtual-host style

By default Pinion accepts only path-style requests (`http://s3.example.com:9000/photos/cat.jpg`). For virtual-host style, where the bucket name is part of the host name (`http://photos.s3.example.com:9000/cat.jpg`), give the server its domain.

1. Start the server with the domain. Separate several domains with commas.

   ```sh
   PINION_DOMAIN=s3.example.com pinion server /data
   # or
   pinion server --domain s3.example.com /data
   ```

2. In DNS, point `*.s3.example.com` and `s3.example.com` at the Pinion server. For TLS, use a certificate that covers `*.s3.example.com`.

3. Switch the client to virtual-host style (`addressing_style="virtual"` in boto3, `UsePathStyle: false` in the AWS SDK for Go v2).

For a host name that ends with a configured domain, the first part is taken as the bucket name. Requests to any other host name (the domain itself or an IP address) are handled as path-style, as before.

## Presigned URLs

A presigned URL lets someone download or upload one object for a limited time without having the keys. Pinion supports SigV4 query-string signatures. The `pinion` CLI has no command to create them, so use an SDK or the aws CLI.

```python
url = s3.generate_presigned_url(
    "get_object", Params={"Bucket": "py-bucket", "Key": "hello.txt"}, ExpiresIn=3600)
put_url = s3.generate_presigned_url(
    "put_object", Params={"Bucket": "py-bucket", "Key": "upload.bin"}, ExpiresIn=600)
```

```go
ps := s3.NewPresignClient(client)
req, err := ps.PresignGetObject(ctx, &s3.GetObjectInput{
	Bucket: aws.String("go-bucket"), Key: aws.String("hello.txt"),
}, s3.WithPresignExpires(15*time.Minute))
// hand req.URL to the recipient
```

```sh
aws s3 presign s3://photos/cat.jpg --expires-in 3600
```

- The expiry is 1 second to 7 days (604,800 seconds).
- The URL is signed for the host name of the endpoint used to create it. Create it with the host name the recipient will use (for example the name in front of a proxy).
- If the clock of the machine creating the URL runs ahead, Pinion rejects it with "Request is not valid yet." Keep clocks in sync with NTP.
- The URL carries the permissions of its creator: disabling that user also invalidates the URL.

## Troubleshooting

| Error | Cause and fix |
|---|---|
| `SignatureDoesNotMatch` | The secret key is wrong, or the client uses virtual-host style. Switch to path-style or set `PINION_DOMAIN`. Also check that no proxy rewrites the Host header or the path |
| `InvalidAccessKeyId` | The server does not know the access key. Check the server's `PINION_ROOT_USER` and the client's settings |
| `RequestTimeTooSkewed` | The client and server clocks differ by more than 15 minutes. Enable NTP on both |
| `AccessDenied` | The user lacks the permission. The hint (`<Hint>` in the XML, the `X-Pinion-Hint` header) names it |
| Presigned URL returns `400 Bad Request` | It is a Signature Version 2 URL. In boto3, set `signature_version="s3v4"` |
| `EntityTooLarge` | A single PUT is limited to 5 GiB. Use multipart upload (the CLI and the main SDKs switch automatically) |
| `x509: certificate signed by unknown authority` | The certificate is self-signed. Trust its CA, or skip verification in development only (`pinion --insecure`) |

All error codes are listed in the [error code reference](/reference/errors/).

## Related

- [Quickstart](/quickstart/)
- [Install](/install/)
- [Users and permissions](/iam/)
- [CI](/ci/)
- [Migrate from MinIO](/migration/)
- [S3 compatibility](/compat/)
- [CLI reference](/reference/cli/)
- [Error code reference](/reference/errors/)
