---
title: クライアントからの利用
description: 組み込みの pinion CLI、aws CLI、rclone、各言語の S3 SDK から Pinion につなぐ方法と、エンドポイント・リージョン・アドレス形式・署名付き URL の扱いです。
---

Pinion は Amazon S3 と同じ API を話します。そのため、組み込みの `pinion` コマンドのほか、aws CLI、rclone、AWS SDK や minio-go などの S3 クライアントを、接続先を変えるだけで使えます。このページでは、接続に必要な情報、`pinion` CLI の使い方、主なツールと SDK の設定例を説明します。

## 接続に必要な情報

どのクライアントでも、設定するのは次の 5 つです。

| 項目 | 値 | 補足 |
|---|---|---|
| エンドポイント | `http://<ホスト>:9000` | S3 API の URL。TLS を設定したときは `https://`。ポートは `--address`（`PINION_ADDRESS`）で変えられます |
| アクセスキー | root か IAM ユーザーのアクセスキー | アプリには、用途ごとの IAM ユーザーを作って渡します（[ユーザーと権限](/iam/)） |
| シークレットキー | アクセスキーと組のシークレットキー | |
| リージョン | `us-east-1` | サーバーの `--region`（`PINION_REGION`）で変えられます |
| アドレス形式 | パス形式（path-style） | `http://host:9000/バケット/キー` の形。仮想ホスト形式を使うには[設定が必要](#仮想ホスト形式を使う)です |

> [!NOTE]
> 署名は AWS Signature Version 4（SigV4）を使います。Signature Version 2 と SigV4a には対応していません（HTML フォームからのアップロード（POST Object）のポリシーだけは V2 の署名も受け付けます）。

## pinion CLI

`pinion` は、サーバーとクライアントを兼ねた 1 つのバイナリです。入れ方は[インストール](/install/)を見てください。操作する対象は `別名/バケット/キー` の形で指定します。別名（alias）は、接続先の URL と鍵に付けた短い名前です。

### 別名を登録する

`pinion server` を起動すると、この PC の CLI 用に別名 `local` が自動で登録されます（`--no-alias` で止められます）。ほかのサーバーには、`pinion alias set` で別名を登録します。

1. 別名を登録します。

   ```sh
   pinion alias set prod https://s3.example.com:9000 ACCESS_KEY SECRET_KEY
   ```

   ```text
   Added alias "prod" -> https://s3.example.com:9000
   ```

2. 登録した別名を確かめます。

   ```sh
   pinion alias ls
   ```

   ```text
   local        http://127.0.0.1:9000  (access key admin)
   prod         https://s3.example.com:9000  (access key ACCESS_KEY)
   ```

3. いらなくなった別名を消します。

   ```sh
   pinion alias rm prod
   ```

| サブコマンド | 意味 |
|---|---|
| `alias set NAME URL ACCESS_KEY SECRET_KEY [--ca FILE] [--region REGION]` | 別名を登録する（同じ名前は上書き）。`--ca` で、信頼する CA の証明書を加える。`--region` で、署名に使うリージョンを指定する |
| `alias ls` | 別名の一覧（`alias list` でも可） |
| `alias rm NAME` | 別名を消す（`alias remove` でも可） |

別名は `~/.pinion/config.json`（`PINION_CONFIG_DIR` で場所を変更可）に、権限 0600 で保存します。別名に `/`、`\`、`:` は使えません。CLI は既定で `us-east-1` として署名します。別のリージョンのサーバーにつなぐときは、`--region ap-northeast-1` のように `--region` を付けて別名を登録します。

### 環境変数で接続先を渡す

ファイルに保存せずに、環境変数で接続先を渡すこともできます。CI やコンテナで便利です。形式は `http(s)://ACCESS_KEY:SECRET_KEY@host:port` で、MinIO Client（mc）と同じ `MC_HOST_<別名>` も使えます。

```sh
export PINION_HOST_ci=http://pinionadmin:pinionadmin@127.0.0.1:9000
pinion ls ci
```

別名は、`PINION_HOST_<別名>`、`MC_HOST_<別名>`、`config.json` の順に探します。同じ名前があれば、環境変数が優先されます。シークレットキーに `@` や `:` などの記号が入るときは、URL のパーセントエンコード（`@` は `%40`）で書きます。

### パスの書き方

| 書き方 | 意味 |
|---|---|
| `local` | 別名 `local` のサーバー（バケットの一覧） |
| `local/photos` | バケット `photos` |
| `local/photos/2026/` | バケット `photos` の、`2026/` で始まるキー |
| `local/photos/2026/cat.jpg` | オブジェクト `2026/cat.jpg` |
| `./cat.jpg`、`/home/you/cat.jpg`、`C:\cat.jpg` | ローカルのファイル |

先頭の `/` までが登録済みの別名なら、リモートとして扱います。`.` や `/` で始まるパス、Windows のドライブ名付きのパスは、常にローカルとして扱います。別名と同じ名前のファイルを指定するときは、`./` を付けてください。

### バケットを作る・消す

```sh
pinion mb local/photos                     # 作る
pinion mb --ignore-existing local/photos   # すでにあってもエラーにしない（-p でも可）
pinion mb --trash 7d local/docs            # 削除・上書きしたデータを 7 日間残す
pinion mb --lock governance:30d local/backups   # Object Lock を有効にして作る
pinion rb local/photos                     # 空のバケットを消す
pinion rb --force local/photos             # 中のオブジェクトを消してからバケットを消す
pinion rb --force --dry-run local/photos   # 何が消えるかを表示するだけ
```

```text
Bucket created successfully `local/photos`.
```

`--trash` は[データを守る](/data-protection/)、`--lock` は [Object Lock](/object-lock/) で説明しています。

### 一覧を見る

```sh
pinion ls local                    # バケットの一覧
pinion ls local/photos             # 1 階層分（フォルダーは PRE と表示）
pinion ls --recursive local/photos # すべてのキー（-r でも可）
pinion ls --versions local/photos  # すべてのバージョンと削除マーカー
```

```text
[                       ]       PRE docs/
[2026-11-30 10:00:00 JST]        6B hello.txt
```

### コピーする

`pinion cp コピー元... コピー先` で、ローカルからサーバー、サーバーからローカル、サーバーからサーバーへコピーします。

```sh
pinion cp ./cat.jpg local/photos/                  # アップロード（キーは cat.jpg）
pinion cp ./cat.jpg local/photos/pets/tama.jpg     # キーを指定してアップロード
pinion cp a.jpg b.jpg local/photos/2026/           # 複数のファイルをまとめて
pinion cp local/photos/cat.jpg ./                  # ダウンロード
pinion cp local/photos/cat.jpg local/backup/       # サーバーの中でコピー
pinion cp local/photos/cat.jpg prod/photos/        # 別のサーバーへコピー
```

```text
`./cat.jpg` -> `local/photos/cat.jpg` (182KiB)
```

ディレクトリやキーの集まりをコピーするときは、`--recursive`（`-r`）を付けます。

```sh
pinion cp --recursive ./site/ local/www/            # site の中身を www/ の下へ
pinion cp --recursive local/www/ ./site-copy/       # www/ の下を site-copy の中へ
pinion cp --recursive local/photos/2026/ prod/archive/2026/
```

- アップロードでは、ディレクトリの中身を、コピー先のキーの下に置きます。ディレクトリ名そのものは含めません。
- ダウンロードとサーバー間のコピーでは、コピー元のキーの最後の `/` までを取り除きます。`local/www/` は `www/` の中身を、`local/www`（`/` なし）は `www/` を含めてコピーします。
- 64 MiB を超えるファイルは、自動でマルチパートアップロード（16 MiB ずつ）にします。同じサーバーの中のコピーで 64 MiB 以下なら、サーバー側のコピー（CopyObject）を使います。
- ダウンロードは一時ファイルに書いてから名前を変えるので、途中で失敗しても壊れたファイルは残りません。キーにバケットの外を指すパス（`../` など）があるものは、書き込まずに飛ばします。

### 消す

```sh
pinion rm local/photos/cat.jpg                        # 1 つ消す
pinion rm --recursive --dry-run local/photos/2025/    # 消える予定のものを表示する
pinion rm --recursive --force local/photos/2025/      # prefix の下をすべて消す
```

```text
Removed `local/photos/cat.jpg`.
```

`--recursive` は、`--force` を付けないと実行しません（`--dry-run` での確認はできます）。うっかりバケットを空にしないための安全装置です。ゴミ箱を有効にしたバケットでは、消したデータを戻せます（[データを守る](/data-protection/)）。

### 中身を見る

```sh
pinion cat local/photos/notes.txt          # 標準出力に書き出す（複数指定すると続けて出力）
pinion cat local/photos/cat.jpg > copy.jpg
pinion stat local/photos/hello.txt         # メタデータを表示する
```

```text
Name      : local/photos/hello.txt
Date      : 2026-11-30 10:00:00 JST
Size      : 6B (6 bytes)
ETag      : b1946ac92492d2347c6235b4d2611184
Type      : text/plain; charset=utf-8
```

### JSON で出力する

すべてのコマンドで `--output json`（`-o json`、`--json` でも可）が使えます。1 行に 1 つの JSON を出すので、`jq` やスクリプトで扱えます。グローバルなフラグは、コマンドのどこに書いてもかまいません。

```sh
pinion ls --recursive local/photos --output json
```

```json
{"etag":"b1946ac92492d2347c6235b4d2611184","key":"hello.txt","lastModified":"2026-11-29T19:50:55.791Z","size":6,"type":"object"}
```

エラーは標準エラー出力に、次の形で出します。`hint` は、対処方法があるときだけ付きます。

```json
{"status":"error","error":{"code":"NoSuchKey","message":"The specified key does not exist."}}
```

JSON のフィールド名は互換性を保つ約束の一部です。フィールドが増えることはありますが、名前を変えたり消したりはしません。

### 終了コード

| コード | 意味 |
|---|---|
| `0` | 成功 |
| `1` | エラー（サーバーのエラー、通信の失敗など） |
| `2` | 使い方の誤り（フラグや引数の間違い、知らない別名など） |

テキストの出力では、エラーは `pinion: <コード>: <メッセージ>` の形で、続けて `hint:` の行が出ることがあります。

```text
pinion: BucketNotEmpty: The bucket you tried to delete is not empty.
  hint: Delete all objects first, e.g. `pinion rb --force local/<bucket>`.
```

### 自己署名の証明書

TLS のサーバーが自己署名の証明書を使っているときは、次のどちらかにします。

- 信頼する CA の証明書を別名に登録します（勧める方法）：`pinion alias set dev https://127.0.0.1:9000 KEY SECRET --ca ./public.crt`
- 証明書の検証を省きます（開発のときだけ）：`pinion --insecure ls dev`

`pinion server --dev --tls` で作った証明書は、別名 `local` に自動で登録されるので、どちらも不要です。

### そのほかのコマンド

| コマンド | 内容 | 詳しい説明 |
|---|---|---|
| `pinion version enable\|suspend\|info ALIAS/BUCKET` | バケットのバージョニング | [データを守る](/data-protection/) |
| `pinion trash`、`pinion restore` | ゴミ箱、時刻を指定した復元 | [データを守る](/data-protection/) |
| `pinion search ALIAS[/BUCKET] QUERY` | タグ・サイズ・日時などでの検索 | [AI エージェント](/ai-agents/) |
| `pinion wait URL\|ALIAS` | サーバーの準備ができるまで待つ | [CI での利用](/ci/) |
| `pinion admin ...` | ユーザー・グループ・ポリシー | [ユーザーと権限](/iam/) |
| `pinion doctor`、`pinion status` | 診断、保護レベル | [本番での運用](/operations/) |

すべてのコマンドとフラグは [CLI リファレンス](/reference/cli/)にあります。`pinion foo` と打つと、PATH にある `pinion-foo` を実行します（[プラグイン](/plugins/)）。

## aws CLI

1. 接続先と鍵を環境変数で渡します。`AWS_ENDPOINT_URL` は aws CLI v2（2.13 以降）で使えます。

   ```sh
   export AWS_ACCESS_KEY_ID=admin
   export AWS_SECRET_ACCESS_KEY=YOUR-SECRET-KEY
   export AWS_REGION=us-east-1
   export AWS_ENDPOINT_URL=http://127.0.0.1:9000
   ```

   プロファイルにまとめるときは、`~/.aws/config` に書きます（鍵は `~/.aws/credentials` の `[pinion]` に書きます）。

   ```ini
   [profile pinion]
   region = us-east-1
   endpoint_url = http://127.0.0.1:9000
   s3 =
     addressing_style = path
   ```

2. 操作します。プロファイルを使うときは `--profile pinion` を付けます。

   ```sh
   aws s3 mb s3://photos
   aws s3 cp ./cat.jpg s3://photos/
   aws s3 ls s3://photos/
   aws s3 sync ./site s3://www/
   aws s3api list-object-versions --bucket photos
   aws s3 presign s3://photos/cat.jpg --expires-in 3600
   ```

古い aws CLI では、`--endpoint-url http://127.0.0.1:9000` をコマンドごとに付けます。

## rclone

1. `~/.config/rclone/rclone.conf`（Windows では `%APPDATA%\rclone\rclone.conf`）に、接続先を加えます。`rclone config` の対話形式でも作れます。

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

2. 操作します。

   ```sh
   rclone lsd pinion:
   rclone copy ./photos pinion:photos/2026
   rclone sync ./site pinion:www --dry-run
   rclone check ./site pinion:www
   ```

## MinIO Client（mc）

Pinion の `pinion` CLI は、mc と同じ形のコマンド（`alias`、`mb`、`ls`、`cp`、`rm`、`cat`、`stat` など）と、同じ `MC_HOST_<別名>` 環境変数を受け付けます。mc から移るときは、多くのスクリプトで `mc` を `pinion` に置き換えるだけで済みます。ただし、すべてのサブコマンドとフラグが同じではありません。使えるものは [CLI リファレンス](/reference/cli/)で確かめてください。

mc そのものも、S3 の操作（`mc alias set`、`mc ls`、`mc cp`、`mc mirror` など）であれば使えるはずです。mc が使う minio-go では動作を確かめていますが、mc 自体での確認はまだです。`mc admin` の管理コマンドには対応していません。管理には `pinion admin` を使います。

```sh
mc alias set pinion http://127.0.0.1:9000 admin YOUR-SECRET-KEY
mc ls pinion
mc mirror ./site pinion/www
```

## SDK

どの SDK でも、エンドポイント、鍵、リージョン `us-east-1`、パス形式の 4 つを設定します。例では、鍵を環境変数 `AWS_ACCESS_KEY_ID` と `AWS_SECRET_ACCESS_KEY` から読みます。

> [!TIP]
> 最近の AWS SDK と aws CLI は、既定でアップロードにチェックサム（CRC32 や CRC64NVME など）を付けます。Pinion はこれらに対応しているので、チェックサムを止める設定はいりません。

### Python（boto3）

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
s3.upload_file("report.pdf", "py-bucket", "reports/report.pdf")  # 大きなファイルは自動でマルチパート

for o in s3.list_objects_v2(Bucket="py-bucket").get("Contents", []):
    print(o["Key"], o["Size"])

print(s3.get_object(Bucket="py-bucket", Key="hello.txt")["Body"].read())
```

> [!WARNING]
> boto3 では `signature_version="s3v4"` を必ず指定してください。指定しないと、`generate_presigned_url` が Signature Version 2 の URL を作り、Pinion は `400 Bad Request` を返します。

### Go（AWS SDK for Go v2）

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

`config.LoadDefaultConfig` で共有の設定を読む場合も、`s3.NewFromConfig(cfg, func(o *s3.Options) { o.BaseEndpoint = aws.String("http://127.0.0.1:9000"); o.UsePathStyle = true })` のように、エンドポイントとパス形式を指定します。

### Go（minio-go）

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
		Secure:       false, // TLS を設定したサーバーでは true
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

minio-go では、エンドポイントに `http://` を付けず、`ホスト:ポート` だけを渡します。

### JavaScript（AWS SDK for JavaScript v3）

`npm install @aws-sdk/client-s3 @aws-sdk/s3-request-presigner` で入れます。例は Node.js の ES モジュールです。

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

ブラウザから直接 Pinion を呼ぶときは、バケットに CORS のルール（PutBucketCors）を設定します。

### Java（AWS SDK for Java 2.x）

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

### .NET（AWS SDK for .NET）

NuGet の `AWSSDK.S3` を使います。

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

## リージョン

Pinion のリージョンは、既定で `us-east-1` です。サーバーを `--region`（`PINION_REGION`、MinIO の `MINIO_REGION` も可）で起動すると変えられます。クライアントにも同じリージョンを設定してください。SDK の中には、リージョンの設定がないと起動しないものや、リージョンからエンドポイントを組み立てようとするものがあるため、エンドポイントを指定するときもリージョンは省かずに書きます。

## 仮想ホスト形式を使う

既定では、パス形式（`http://s3.example.com:9000/photos/cat.jpg`）だけを受け付けます。バケット名をホスト名に入れる仮想ホスト形式（`http://photos.s3.example.com:9000/cat.jpg`）を使うには、サーバーにドメインを設定します。

1. ドメインを指定してサーバーを起動します。複数あるときはカンマで区切ります。

   ```sh
   PINION_DOMAIN=s3.example.com pinion server /data
   # または
   pinion server --domain s3.example.com /data
   ```

2. DNS で、`*.s3.example.com` と `s3.example.com` を Pinion のサーバーに向けます。TLS を使うときは、`*.s3.example.com` を含む証明書を用意します。

3. クライアントを仮想ホスト形式にします（boto3 なら `addressing_style="virtual"`、AWS SDK for Go v2 なら `UsePathStyle: false`）。

設定したドメインで終わるホスト名へのリクエストは、先頭の部分をバケット名として扱います。それ以外のホスト名（ドメインそのものや IP アドレス）へのリクエストは、これまでどおりパス形式で扱います。

## 署名付き URL

署名付き URL（presigned URL）を使うと、鍵を渡さずに、期限付きで特定のオブジェクトのダウンロードやアップロードを許せます。Pinion は SigV4 のクエリ文字列による署名に対応しています。`pinion` CLI には署名付き URL を作るコマンドがないので、SDK か aws CLI で作ります。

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
// req.URL を相手に渡す
```

```sh
aws s3 presign s3://photos/cat.jpg --expires-in 3600
```

- 有効期限は 1 秒から 7 日（604,800 秒）までです。
- URL は、作るときに使ったエンドポイントのホスト名で署名されます。相手がアクセスするホスト名（プロキシの外側の名前など）で作ってください。
- URL を作る PC の時計が進んでいると、「Request is not valid yet.」で拒否されます。NTP で時刻を合わせてください。
- 鍵の権限は URL にも及びます。URL を作ったユーザーを無効にすると、その URL も使えなくなります。

## トラブルシューティング

| エラー | 原因と対処 |
|---|---|
| `SignatureDoesNotMatch` | シークレットキーが違うか、クライアントが仮想ホスト形式でアクセスしています。パス形式にするか、`PINION_DOMAIN` を設定します。プロキシが Host ヘッダーやパスを書き換えていないかも確かめます |
| `InvalidAccessKeyId` | アクセスキーがサーバーにありません。サーバーの `PINION_ROOT_USER` と、クライアントの設定を確かめます |
| `RequestTimeTooSkewed` | クライアントとサーバーの時計が 15 分以上ずれています。両方で NTP を有効にします |
| `AccessDenied` | そのユーザーに権限がありません。ヒント（XML の `<Hint>`、`X-Pinion-Hint` ヘッダー）に必要な権限が書かれています |
| 署名付き URL が `400 Bad Request` | Signature Version 2 の URL です。boto3 なら `signature_version="s3v4"` を指定します |
| `EntityTooLarge` | 1 回の PUT は 5 GiB までです。マルチパートアップロードを使います（CLI と主な SDK は自動で切り替えます） |
| `x509: certificate signed by unknown authority` | 自己署名の証明書です。CA の証明書を信頼させるか、開発のときだけ検証を省きます（`pinion --insecure`） |

エラーコードの一覧は[エラーコードリファレンス](/reference/errors/)にあります。

## 関連

- [クイックスタート](/quickstart/)
- [インストール](/install/)
- [ユーザーと権限](/iam/)
- [CI での利用](/ci/)
- [MinIO からの移行](/migration/)
- [S3 互換性](/compat/)
- [CLI リファレンス](/reference/cli/)
- [エラーコードリファレンス](/reference/errors/)
