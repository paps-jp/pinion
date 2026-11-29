---
title: CI とテスト
description: dev モード、起動時のバケット作成、pinion wait、GitHub Action、Testcontainers を使って、CI とテストで使い捨ての S3 サーバーを動かします。
---

Pinion は、CI のジョブやテストのたびに使い捨ての S3 サーバーを立てる使い方を最初から想定しています。dev モードで起動すると、決まった鍵で、一時的なディレクトリにデータを置いて動きます。起動時にバケットを作り、手元のファイルを読み込み、準備ができるまで待つ機能もそろっています。このページでは、ローカルのスクリプト、GitHub Actions、GitLab CI、docker compose、Go のテスト（Testcontainers）での使い方を説明します。

## dev モードで起動する

`--dev` を付けると、テスト向けの設定でサーバーが起動します。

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

dev モードでは、次の点が通常の起動と変わります。

| 項目 | dev モード | 通常の起動 |
|---|---|---|
| root の鍵 | `pinionadmin` / `pinionadmin`。`PINION_ROOT_USER` と `PINION_ROOT_PASSWORD` を設定すれば、そちらを使います | 環境変数、なければ `~/.pinion/credentials.json`（なければ自動で生成） |
| データの置き場所 | ディレクトリを指定しないと、一時ディレクトリを作り、終了時に削除します | `~/.pinion/data` |
| fsync（ディスクへの書き込みの確定） | しません。`PINION_FSYNC=1` で有効にできます | します |
| 障害の注入（`pinion chaos`） | 使えます | `PINION_CHAOS=1` のときだけ |
| HTTP での SSE-C | 受け付けます | `PINION_SSEC_INSECURE=1` のときだけ |
| `pinion mcp --no-approval` | 使えます | 使えません |

- `--dev` の代わりに、環境変数 `PINION_DEV=1` でも dev モードになります。
- ディレクトリを指定した場合（`pinion server --dev /data`）は、そのディレクトリを使います。終了しても削除しません。
- 終了時の削除は、Ctrl+C や SIGTERM で正しく止めたときに行います。プロセスを強制終了すると、一時ディレクトリが残ることがあります。
- 起動すると、通常と同じく接続先の別名 `local` を登録します。CI でほかの設定を書き換えたくないときは `--no-alias` を付けます。

> [!WARNING]
> dev モードは、鍵が公開されている固定の値で、fsync もしません。本番や、外から届くネットワークでは使わないでください。

## バケットとテストデータを用意する

### 起動時にバケットを作る

`--buckets`（または `PINION_BUCKETS`）に、カンマ区切りでバケット名を渡します。すでにあるバケットはそのまま使います。

```sh
pinion server --dev --buckets artifacts,cache
```

### ディレクトリからデータを読み込む

`--seed DIR`（または `PINION_SEED`）を指定すると、`DIR` の直下のディレクトリをバケットとして作り、その中のファイルをオブジェクトとして読み込みます。

```text
fixtures/
├── images/            → バケット images
│   └── cat.jpg        → images/cat.jpg
└── docs/              → バケット docs
    └── 2026/a.json    → docs/2026/a.json
```

```sh
pinion server --dev --seed ./fixtures
```

- `DIR` の直下にあるファイル（ディレクトリでないもの）は読み込みません。
- Content-Type は、ファイルの拡張子から決めます。
- `--buckets` と一緒に使えます。

### サーバーの設定（CI でよく使うもの）

| フラグ | 環境変数 | 既定値 | 意味 |
|---|---|---|---|
| `--dev` | `PINION_DEV=1` | オフ | dev モードで起動します |
| `--buckets a,b` | `PINION_BUCKETS` | なし | 起動時に作るバケット |
| `--seed DIR` | `PINION_SEED` | なし | 起動時に読み込むディレクトリ（`DIR/<バケット>/<キー>`） |
| `--address` | `PINION_ADDRESS`（`MINIO_ADDRESS`） | `:9000` | S3 API の待ち受け先。`127.0.0.1:0` にすると空いているポートを使います |
| `--console-address` | `PINION_CONSOLE_ADDRESS`（`MINIO_CONSOLE_ADDRESS`） | `:9001` | Web Console の待ち受け先。`off` で無効。既定のポートが使用中なら、警告を出して Console なしで起動します |
| `--no-alias` | なし | オフ | 別名 `local` を登録しません |
| `--trash-default 7d` | `PINION_TRASH_DEFAULT` | なし | 新しいバケットすべてでゴミ箱を有効にします |
| なし | `PINION_FSYNC` | dev モードでは `0` | `1` で fsync を有効にします |

## 起動を待つ

サーバーをバックグラウンドで起動したら、`pinion wait` で準備ができるまで待ちます。`/minio/health/ready` が 200 を返すまで問い合わせを繰り返します。

```sh
pinion server --dev --buckets artifacts &
pinion wait http://127.0.0.1:9000
```

```text
http://127.0.0.1:9000 is ready (waited 255ms)
```

| フラグ | 既定値 | 意味 |
|---|---|---|
| `--timeout` | `60s` | この時間を過ぎても準備ができなければ、終了コード 1 で終わります |
| `--interval` | `250ms` | 問い合わせの間隔 |
| `--ca FILE` | なし | 自己署名の証明書を使うサーバーの CA |
| `--ready` | なし | 読みやすさのためのフラグで、動きは変わりません（`pinion wait --ready URL`） |

URL の代わりに別名（`pinion wait local`）も渡せます。

### 空いているポートを使う

同じマシンで並列にジョブを動かすと、ポートがぶつかることがあります。`--address 127.0.0.1:0` を付けると、空いているポートを自動で選びます。`--output json` を付けると起動表示が JSON になるので、そこから `endpoint` を読み取ります。

```sh
pinion --output json server --dev --no-alias --address 127.0.0.1:0 --console-address off > pinion.json &
```

```json
{"credentials":"dev-default","dataDir":"/tmp/pinion-dev-1890108841","dev":true,"drives":["/tmp/pinion-dev-1890108841"],"endpoint":"http://127.0.0.1:51611","health":"http://127.0.0.1:51611/minio/health/ready","protectionLevel":0,"rootPassword":"pinionadmin","rootUser":"pinionadmin","status":"ready","version":"{{version}}"}
```

## GitHub Actions

このリポジトリの `action.yml` は、Pinion のコンテナを dev モードで起動し、準備ができるまで待ってから、後のステップ向けに環境変数を設定します。Docker が使えるランナー（`ubuntu-latest` など）で動きます。

### ワークフローの例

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

      # AWS_ENDPOINT_URL などが設定済みなので、aws CLI や SDK がそのまま使えます
      - run: aws s3 cp build.zip s3://artifacts/

      - run: go test ./...
        env:
          S3_ENDPOINT: ${{ steps.pinion.outputs.endpoint }}
```

### 入力

| 入力 | 既定値 | 意味 |
|---|---|---|
| `image` | `ghcr.io/paps-jp/pinion` | 起動するコンテナイメージ |
| `version` | `{{version}}` | イメージのタグ |
| `port` | `9000` | S3 API を公開するホスト側のポート |
| `root-user` | `pinionadmin` | アクセスキー（3 文字以上） |
| `root-password` | `pinionadmin` | シークレットキー（8 文字以上） |
| `buckets` | 空 | 起動時に作るバケット（カンマ区切り） |
| `export-aws-env` | `true` | 後のステップ向けに環境変数を設定するかどうか |

### 出力

| 出力 | 例 | 意味 |
|---|---|---|
| `endpoint` | `http://127.0.0.1:9000` | S3 API の URL |

### 設定される環境変数

`export-aws-env` が `true` のとき、次の環境変数が後のステップで使えます。

| 環境変数 | 値 |
|---|---|
| `AWS_ACCESS_KEY_ID` | `root-user` の値 |
| `AWS_SECRET_ACCESS_KEY` | `root-password` の値 |
| `AWS_REGION` | `us-east-1` |
| `AWS_ENDPOINT_URL` | `http://127.0.0.1:<port>` |
| `MC_HOST_pinion` | `http://<root-user>:<root-password>@127.0.0.1:<port>`（`pinion` CLI と `mc` から別名 `pinion` で使えます） |

### pinion CLI を使う

ランナーに `pinion` を入れると、`MC_HOST_pinion` のおかげで別名 `pinion` がそのまま使えます。テストデータもここで入れられます（Action には `--seed` に当たる入力はありません）。

```yaml
      - run: |
          curl -sSL https://github.com/paps-jp/pinion/releases/download/{{version}}/pinion_{{version}}_linux_amd64.tar.gz | tar -xz
          sudo install pinion_{{version}}_linux_amd64/pinion /usr/local/bin/
          pinion cp --recursive ./fixtures/ pinion/artifacts/
          pinion ls --recursive pinion/artifacts
```

> [!NOTE]
> Action はコンテナを `pinion` という名前で起動します。そのため、1 つのジョブで使えるのは 1 回だけです。Web Console のポートは公開しません。起動に失敗したときは、30 秒待ったあとで `docker logs pinion` の内容を表示してエラーで終わります。

## GitLab CI

GitLab CI では、Pinion のイメージを `services` に置きます。ジョブの変数はサービスにも渡るので、`PINION_BUCKETS` でバケットを作れます。Pinion のイメージにはシェルがないので、ジョブ自体は別のイメージで動かします。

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

イメージには、`pinion wait` を使ったヘルスチェックが入っています。`depends_on` の `condition: service_healthy` で、Pinion の準備ができてからアプリを起動できます。

```yaml
services:
  pinion:
    image: ghcr.io/paps-jp/pinion:{{version}}
    command: ["server", "--dev", "--buckets", "artifacts,cache", "--seed", "/fixtures", "/data"]
    ports:
      - "9000:9000"
      - "9001:9001"     # Web Console（必要なときだけ）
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

docker だけで起動するときは、次のようにします。

```sh
docker run --rm -d --name pinion -p 9000:9000 ghcr.io/paps-jp/pinion:{{version}} server --dev --buckets artifacts /data
pinion wait http://127.0.0.1:9000
```

> [!NOTE]
> イメージは root 以外のユーザー（UID 65532）で動きます。`--seed` 用にマウントするファイルは、そのユーザーが読めるようにしてください。

## Go のテスト（Testcontainers）

[Testcontainers for Go](https://golang.testcontainers.org/) 用のモジュール `github.com/paps-jp/pinion/testcontainers/go` を使うと、テストの中で Pinion のコンテナを起動して、終わったら片付けられます。Pinion 本体とは別の Go モジュールなので、本体の依存は増えません。Docker が必要です。

```sh
go get github.com/paps-jp/pinion/testcontainers/go
```

### テストの例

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

	addr, err := ctr.ConnectionString(ctx) // 例: 127.0.0.1:49153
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

AWS SDK を使うときは、`ctr.S3URL(ctx)`（`http://host:port`）をエンドポイントに渡し、パス形式（path-style）でアクセスします。

### オプション

| オプション | 意味 |
|---|---|
| `pinion.WithUsername(user)` | root のユーザー（3 文字以上）。既定は `pinionadmin` |
| `pinion.WithPassword(password)` | root のパスワード（8 文字以上）。既定は `pinionadmin` |
| `pinion.WithBuckets("a", "b")` | 起動時に作るバケット |
| `pinion.WithTrashDefault("7d")` | 新しいバケットすべてでゴミ箱を有効にします |
| `pinion.WithConsole()` | Web Console のポート（9001）も公開します |

testcontainers-go の標準のオプション（`testcontainers.WithEnv` など）も渡せます。たとえば `testcontainers.WithEnv(map[string]string{"PINION_REGION": "ap-northeast-1"})` で、ほかの `PINION_*` 環境変数を設定できます。

### 接続先と鍵

| 名前 | 戻り値 |
|---|---|
| `ctr.ConnectionString(ctx)` | `host:port`。minio-go の `minio.New` にそのまま渡せます |
| `ctr.S3URL(ctx)` | `http://host:port`。`AWS_ENDPOINT_URL` や `pinion alias set` に使えます |
| `ctr.ConsoleURL(ctx)` | Web Console の URL（`WithConsole()` を付けたときだけ） |
| `ctr.Username` / `ctr.Password` | 実際に使われている root の鍵 |
| `pinion.DefaultImage` | `ghcr.io/paps-jp/pinion:{{version}}` |

コンテナは dev モードではなく、`server /data --no-alias` を `PINION_FSYNC=0` で動かします。データはコンテナの中に置かれ、コンテナと一緒に消えます。`/minio/health/ready` が答えた時点で `Run` が戻ります。

## 結果を機械で読む

### --output json

すべてのコマンドが `--output json`（`-o json`、`--json` でも同じ）に対応しています。結果は 1 行に 1 つの JSON で標準出力に、エラーは JSON で標準エラー出力に出ます。フラグはコマンドのどこに置いてもかまいません。

```sh
pinion --output json ls local
```

```json
{"created":"2026-11-29T19:53:00.404Z","name":"artifacts","type":"bucket"}
{"created":"2026-11-29T19:53:00.407Z","name":"cache","type":"bucket"}
```

エラーには、対処方法を書いた `hint` が付くことがあります。

```json
{"status":"error","error":{"code":"AccessDenied","hint":"executables are not allowed","message":"The write was rejected by the policy hook webhook:put: executables are not allowed"}}
```

### 終了コード

| 終了コード | 意味 |
|---|---|
| `0` | 成功 |
| `1` | エラー（サーバーのエラー、接続の失敗、`pinion wait` の時間切れなど） |
| `2` | 使い方の誤り（不明なコマンドやフラグ、引数の不足） |

## トラブルシューティング

- **`pinion wait` が時間切れになる**：サーバーのログを確認します。コンテナなら `docker logs pinion` です。ポートが使用中だと `listen on ...` のエラーで起動しません。
- **Console のポートが使用中という警告が出る**：S3 API は動いています。Console が不要なら `--console-address off` を付けます。
- **`the root password must be at least 8 characters`**：`PINION_ROOT_PASSWORD`（Action では `root-password`）を 8 文字以上にします。ユーザー名は 3 文字以上です。
- **SDK がバケット名をホスト名に付けて接続しようとする**：パス形式（path-style）を有効にします。SDK ごとの設定は[クライアントからの利用](/client/)にあります。

## 関連

- [クイックスタート](/quickstart/)
- [インストール](/install/)
- [クライアントからの利用](/client/)
- [分散構成](/distributed/)：`pinion dev` で 1 つのプロセスの中に複数ノードのクラスタを立て、障害を練習できます。
- [CLI リファレンス](/reference/cli/)
- [環境変数](/reference/environment/)
- [エラーコード](/reference/errors/)
