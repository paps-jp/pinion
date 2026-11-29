---
title: プラグイン
description: CLI プラグインと、WASM・gRPC のサーバープラグイン（書き込みの検査、ダウンロード時の変換、イベントの受け取り、外部の鍵管理）の作り方と入れ方を説明します。
---

Pinion は、本体を書き換えずに機能を足せるように、2 種類のプラグインに対応しています。**CLI プラグイン**は、`pinion` コマンドに自分のサブコマンドを足すものです。**サーバープラグイン**は、サーバーの中で動き、書き込みの検査、ダウンロード時の変換、イベントの受け取り、外部の鍵管理を担当します。サーバープラグインは、WebAssembly（WASM）のモジュールか、gRPC で話す子プロセスとして動きます。Go・TypeScript・Rust の SDK と、ひな形を作るコマンド、テストのコマンド、開発用のサーバーを用意しています。契約（プラグインと Pinion の間の取り決め）の正式な説明は [docs/plugins/abi-v1.md](https://github.com/paps-jp/pinion/blob/main/docs/plugins/abi-v1.md) にあります。

## CLI プラグイン

`pinion foo` と打つと、Pinion は組み込みのコマンドに `foo` がなければ、PATH から `pinion-foo` という名前の実行ファイルを探して実行します（git や kubectl と同じ方式です）。残りの引数、標準入出力、終了コードはそのまま引き継ぎます。

1. 実行ファイルを作ります。

   ```sh
   cat > ~/bin/pinion-hello <<'EOF'
   #!/bin/sh
   echo "hello from a plugin (output: $PINION_OUTPUT, args: $*)"
   EOF
   chmod +x ~/bin/pinion-hello
   ```

2. 呼び出します。

   ```sh
   pinion hello world
   ```

   ```text
   hello from a plugin (output: text, args: world)
   ```

3. 見つかった CLI プラグインの一覧を見ます。

   ```sh
   pinion plugin list
   ```

   ```text
   cli      pinion hello            /home/you/bin/pinion-hello
   ```

プラグインには、ふだんの環境変数に加えて次の変数が渡ります。

| 環境変数 | 値 |
|---|---|
| `PINION_PLUGIN_API` | `cli/v1` |
| `PINION_CONFIG_DIR` | CLI の設定ディレクトリ（別名の設定がある場所） |
| `PINION_OUTPUT` | `text`、または `--output json` が付いていれば `json` |

Windows では `pinion-foo.exe` や `pinion-foo.cmd` も見つけます。

## サーバープラグインの種類

| 種類（api） | すること | WASM | gRPC |
|---|---|---|---|
| `hook/v1` | 書き込み（PutObject、CopyObject、CreateMultipartUpload）を許可するか拒否するかを決めます | ○ | ○ |
| `transform/v1` | ダウンロードのときにオブジェクトを変換して返します（`GET ...?x-pinion-transform=名前`） | ○ | ○ |
| `event-target/v1` | バケットのイベント通知を受け取ります（`arn:pinion:sqs::名前:plugin`） | ○ | ○ |
| `kms/v1` | 暗号化したオブジェクトの鍵を発行し、開きます（`PINION_KMS_PLUGIN=名前`） | × | ○ |

`pinion plugin apis` は、マニフェストに書ける名前をすべて表示します。このリリースのサーバーが動かせるのは、上の 4 種類だけです。

### hook/v1：書き込みの検査

書き込みの内容（バケット、キー、サイズ、Content-Type、メタデータ、タグ、書き込むユーザー）を受け取り、許可か拒否を返します。拒否すると、クライアントには理由付きの `AccessDenied` が返ります。

```text
pinion: AccessDenied: The write was rejected by the policy hook plugins: guard: executables are not allowed
  hint: guard: executables are not allowed
```

環境変数だけで設定できる HTTP のフック（`PINION_HOOK_PUT_*`）もあります。[イベント通知とフック](/events/)を見てください。

### transform/v1：ダウンロード時の変換

署名付きの GET に `x-pinion-transform=名前` を付けると（ヘッダー `X-Pinion-Transform: 名前` でもかまいません）、保存したデータの代わりに、プラグインが変換した結果を返します。`x-pinion-param-<名前>=<値>` のクエリーは、プラグインに引数として渡ります。

```sh
curl --aws-sigv4 "aws:amz:us-east-1:s3" --user "$AK:$SK" \
  "http://127.0.0.1:9000/docs/contact.txt?x-pinion-transform=pii-mask"
```

```text
Contact: ****e@example.com, ***-****-**78
```

- GET の権限（`s3:GetObject`）は、ふだんどおり確認します。
- Range や `partNumber` とは一緒に使えません。
- `limits.max_body`（既定 32 MiB）より大きいオブジェクトは変換しません。
- 応答には `X-Pinion-Transform: 名前` が付き、`ETag` は付きません。
- プラグインが失敗すると、GET は `TransformFailed` になります。

### event-target/v1：イベントの受け取り

イベントを受け取るプラグインは、ARN `arn:pinion:sqs::<プラグイン名>:plugin` の通知先になります。ほかの通知先と同じく、ディスク上のキュー、再送、DLQ、送り直しが使えます。

```sh
pinion events add local/uploads arn:pinion:sqs::slack-notify:plugin --event put
```

> [!NOTE]
> 通知先として登録されるのは、サーバーの起動時に読み込まれていた `event-target/v1` のプラグインです。新しく足したときは、サーバーを再起動してください。すでにあるプラグインを `pinion plugin reload` で入れ替えた場合は、再起動は要りません。

### kms/v1：外部の鍵管理

オブジェクトごとの鍵を外部の鍵管理システム（KMS）に発行させ、封をした形だけを保存します。gRPC だけで動きます。`PINION_KMS_PLUGIN` にプラグインの名前を設定すると、新しく SSE-S3・SSE-KMS で暗号化するオブジェクトの鍵を、そのプラグインが発行します。`PINION_PLUGINS_DIR` がないと、サーバーは起動しません。詳しくは[暗号化](/encryption/)を見てください。

```sh
PINION_PLUGINS_DIR=/etc/pinion/plugins PINION_KMS_PLUGIN=kms-file pinion server /data
```

## プラグインを入れる

サーバープラグインは、1 つのプラグインにつき 1 つのディレクトリに置きます。ディレクトリには、マニフェスト `pinion-plugin.yaml` と、WASM のモジュールか実行ファイルを入れます。

```text
/etc/pinion/plugins/
├── guard/
│   ├── pinion-plugin.yaml
│   └── plugin.wasm
└── pii-mask/
    ├── pinion-plugin.yaml
    └── plugin.wasm
```

1. 親のディレクトリを指定してサーバーを起動します。`--plugins-dir` でも指定できます。

   ```sh
   PINION_PLUGINS_DIR=/etc/pinion/plugins pinion server /data
   ```

2. 読み込まれたプラグインを確認します。

   ```sh
   pinion plugin status local
   ```

   ```text
   NAME      VERSION  API           RUNTIME  STATE  CALLS  FAILURES  LAST ERROR
   guard     0.1.0    hook/v1       wasm     ready  0      0
   pii-mask  1.0.0    transform/v1  wasm     ready  0      0
   ```

3. ファイルを入れ替えたら、読み込み直します。名前を付けるとそのプラグインだけ、付けないとディレクトリ全体を読み込み直します。新しく足したディレクトリは、名前を付けずに読み込み直してください。

   ```sh
   pinion plugin reload local guard
   pinion plugin reload local
   ```

読み込めなかったプラグインは、`STATE` が `error` になり、`LAST ERROR` に理由が出ます。ほかのプラグインとサーバーは動き続けます。`STATE` は、`ready`（使える）、`starting`（起動中）、`restarting`（再起動中）、`failing`（起動に失敗している）、`circuit-open`（失敗が続いたので一時的に呼ぶのをやめている）、`stopped`（止めた）のどれかです。

## マニフェスト

```yaml
name: guard
version: 1.0.0
api: hook/v1
runtime: wasm            # または grpc
entry: plugin.wasm       # grpc では実行ファイル
args: []                 # grpc で実行ファイルに渡す引数
description: Denies executables.
on_error: fail-closed    # fail-open にすると、プラグインが失敗したとき書き込みを通す
config:                  # 呼び出しのたびにプラグインに渡す値（文字列だけ）
  max_size: "10485760"
permissions:
  buckets: ["uploads", "media/incoming/*"]   # 対象のバケット（書かなければすべて）
  secrets: ["VAULT_TOKEN"]                   # grpc：見せてよい環境変数
limits:
  memory: 64MiB
  fuel: 2000000000
  timeout: 5s
  max_body: 32MiB
build:                   # pinion plugin test と dev がビルドに使う（サーバーは使わない）
  command: [go, build, -buildmode=c-shared, -o, plugin.wasm, .]
  env: {GOOS: wasip1, GOARCH: wasm, CGO_ENABLED: "0"}
```

| 項目 | 必須 | 意味 |
|---|---|---|
| `name` | ○ | 小文字の英字・数字・`-` で 2〜63 文字 |
| `version` | ○ | セマンティックバージョン（`1.0.0` など） |
| `api` | ○ | `hook/v1`、`transform/v1`、`event-target/v1`、`kms/v1` |
| `runtime` | ○ | `wasm` か `grpc`。`kms/v1` は `grpc` だけ |
| `entry` | ○ | `wasm` では `.wasm` のファイル。`grpc` では実行ファイル。マニフェストからの相対パスで書きます。`node` のように `/` を含まない名前は、プラグインのディレクトリになければ PATH から探します |
| `args` | | `grpc` の実行ファイルに渡す引数 |
| `on_error` | | `fail-closed`（既定）か `fail-open` |
| `config` | | プラグインに渡す設定（キーも値も文字列） |
| `permissions.buckets` | | `BUCKET` か `BUCKET/PREFIX*` の形のパターン。`*` が使えます。書かなければすべてのバケット |
| `permissions.secrets` | | `grpc` のプラグインに見せる環境変数の名前 |
| `limits` | | 下の「制限」を見てください |
| `build` | | `pinion plugin test` と `pinion plugin dev` が使うビルドのコマンドと環境変数 |

マニフェストの JSON Schema は [docs/schema/pinion-plugin.schema.json](https://github.com/paps-jp/pinion/blob/main/docs/schema/pinion-plugin.schema.json) です。サーバーに入れる前に、`pinion plugin validate` で検査できます。

```sh
pinion plugin validate guard/pinion-plugin.yaml
```

```text
guard 0.1.0 (hook/v1, wasm) is valid.
```

> [!NOTE]
> Schema には `permissions.network` もありますが、このリリースでは書き方を検査するだけで、通信を制限しません。WASM のプラグインは、もともとネットワークに触れません。

## 制限と隔離

### WASM

WASM のプラグインは、Pinion に組み込みのインタプリタで動きます（WebAssembly 2.0 の公式テストに合格しています。SIMD とスレッドには対応していません）。ファイルにもネットワークにも触れられません。使える WASI（WASM からの OS の機能の呼び出し）は、引数、環境変数（`PINION_PLUGIN=<名前>`）、時計、乱数、標準出力と標準エラー出力（サーバーのログに入ります）、スリープだけです。

| `limits` の項目 | 既定値 | 意味 |
|---|---|---|
| `memory` | `64MiB` | 使えるメモリの上限 |
| `fuel` | `2000000000` | 1 回の呼び出しで実行できる命令の数 |
| `timeout` | `5s` | 1 回の呼び出しの制限時間 |
| `max_body` | `32MiB` | `transform/v1` が読むオブジェクトの大きさの上限 |

インスタンス（モジュールを動かす実体）は呼び出しの間で使い回し、エラーで止まったら捨てて作り直します。メモリにキャッシュを持ってもかまいませんが、残っている前提で作らないでください。

### gRPC

gRPC のプラグインは、Pinion が起動して見張る子プロセスです。

- 渡す環境変数は、`PATH`、`HOME`、一時ディレクトリなどの無害なものと、`permissions.secrets` に書いた名前だけです。サーバー自身の鍵は渡しません。
- 起動すると、`PINION_PLUGIN_TOKEN`、`PINION_PLUGIN_PROTOCOL=1`、`PINION_PLUGIN_NAME` を受け取ります。プラグインはループバックの TCP ポートで待ち受け、最初の行に `pinion-plugin|1|tcp|127.0.0.1:PORT` を出力し、TLS なしの HTTP/2 で `pinion.plugin.v1.Plugin` に答えます。`authorization: Bearer <PINION_PLUGIN_TOKEN>` のない呼び出しは拒否します。SDK がこの手順をすべて引き受けます。
- 2 行目以降の標準出力と標準エラー出力は、サーバーのログに入ります。
- 制限時間は `limits.timeout`（既定 5 秒）です。

| できごと | Pinion の動き |
|---|---|
| 15 秒以内に最初の行を出力しない | 起動に失敗したとみなします |
| プロセスが終了した | 1 秒待って再起動します。続けて失敗すると、待ち時間を倍々に延ばします（最大 30 秒） |
| 15 秒ごとのヘルスチェック（`grpc.health.v1.Health/Check`）に 3 回続けて失敗した | プロセスを止めて再起動します |
| 呼び出しが 5 回続けて失敗した | 30 秒間、そのプラグインを呼ぶのをやめます（サーキットブレーカー） |

### 失敗したときの動き

| 種類 | プラグインが失敗した・時間切れになった |
|---|---|
| `hook/v1` | `fail-closed`：書き込みを `AccessDenied` で拒否します。`fail-open`：許可します |
| `transform/v1` | GET が `TransformFailed` になります |
| `event-target/v1` | 送り直し、それでも失敗すれば DLQ に移します（`pinion events retry` で送り直せます） |
| `kms/v1` | そのプラグインで暗号化したオブジェクトの読み書きが失敗します |

## SDK

SDK は [sdk/](https://github.com/paps-jp/pinion/tree/main/sdk) にあり、どれもその言語の標準ライブラリだけを使います。

| SDK | WASM | gRPC | そのほか |
|---|---|---|---|
| Go（`github.com/paps-jp/pinion/sdk/go`、Go 1.24 以降） | ○（`GOOS=wasip1`） | ○（同じプログラムを普通にビルド） | 管理 API のクライアント（`admin`） |
| TypeScript・Node.js（`pinion-sdk`、Node.js 20 以降） | ○（AssemblyScript、`pinion-sdk/assembly`） | ○ | 管理 API のクライアント（`AdminClient`）、HTTP のフック（`webhookHook`） |
| Rust（`pinion-plugin`） | ○（`wasm32-wasip1`） | × | |

| 種類 | Go | TypeScript（gRPC） | AssemblyScript | Rust |
|---|---|---|---|---|
| `hook/v1` | `plugin.HandleWrite` | `plugin.handleWrite` | `onWrite` | `hook!` |
| `transform/v1` | `plugin.HandleTransform` | `plugin.handleTransform` | `onTransform` | `transform!` |
| `event-target/v1` | `plugin.HandleEvents` | `plugin.handleEvents` | `onEvents` | `events!` |
| `kms/v1` | `plugin.HandleKMS` | `plugin.handleKMS` | × | × |

ハンドラーの中で panic や例外が起きても、プラグインは落ちず、拒否（フック）かエラー（変換・イベント）として返ります。Rust では、panic はその呼び出しの失敗になり、インスタンスが作り直されます。

## プラグインを作る（Go の例）

書き込みを検査する `hook/v1` のプラグインを Go で作り、テストして、サーバーに入れるまでの流れです。Go 1.24 以降が必要です。

1. SDK を使えるように、リポジトリを手元に置きます。

   ```sh
   git clone https://github.com/paps-jp/pinion ~/src/pinion
   ```

2. ひな形を作ります。`--sdk` で、手元の SDK を使うように設定します。

   ```sh
   pinion plugin new guard --type hook --lang go --sdk ~/src/pinion/sdk
   cd guard
   ```

   ```text
   Created guard (hook/v1, wasm runtime, go).
   Next: cd guard && pinion plugin test
   ```

   `pinion-plugin.yaml`（マニフェスト）、`pinion-plugin.test.yaml`（テストの例）、`main.go`、`go.mod`、`README.md`、`AGENTS.md`（AI のコーディングエージェント向けの指示）ができます。

3. `main.go` に処理を書きます。ひな形は、`.exe` を拒否するところまでできています。ここでは、マニフェストの `config` で上限を決めるサイズの検査を足します。

   ```go
   package main

   import (
   	"strconv"
   	"strings"

   	"github.com/paps-jp/pinion/sdk/go/plugin"
   )

   func init() {
   	plugin.SetInfo("guard", "0.1.0")
   	plugin.HandleWrite(func(r *plugin.WriteRequest) *plugin.WriteResponse {
   		if strings.HasSuffix(strings.ToLower(r.Key), ".exe") {
   			return plugin.Deny("executables are not allowed")
   		}
   		if max, err := strconv.ParseInt(r.Config["max_size"], 10, 64); err == nil && r.Size > max {
   			return plugin.Deny("objects larger than " + r.Config["max_size"] + " bytes are not allowed")
   		}
   		return plugin.Allow()
   	})
   }

   func main() { plugin.Main() }
   ```

   マニフェストの `config` に値を足します。

   ```yaml
   config:
     max_size: "104857600"
   ```

4. テストの例を足します。`pinion-plugin.test.yaml` の `cases` に書いた呼び出しを、`pinion plugin test` が実際に試します。

   ```yaml
   cases:
     - name: allows an ordinary upload
       write: {bucket: uploads, key: docs/report.pdf, size: 1000}
       expect: {allow: true}
     - name: denies executables
       write: {bucket: uploads, key: setup.exe, size: 1000}
       expect: {allow: false, reason_contains: "not allowed"}
     - name: denies large objects
       write: {bucket: uploads, key: big.iso, size: 200000000}
       expect: {allow: false, reason_contains: "larger than"}
   ```

5. ビルドしてテストします。マニフェストの `build` でビルドし、種類ごとの適合テスト（決められた動きをするかの確認）と、`cases` の例を実行します。

   ```sh
   pinion plugin test
   ```

   ```text
   building guard: go build -buildmode=c-shared -o plugin.wasm .
   PASS  loads                                              68ms
   PASS  hook/v1: decides on an ordinary write                0s
   PASS  hook/v1: answers an empty request                    0s
   PASS  hook/v1: handles concurrent calls                  15ms
   PASS  case: allows an ordinary upload                      0s
   PASS  case: denies executables                             0s
   PASS  case: denies large objects                           0s
   guard 0.1.0 (hook/v1, wasm): all 7 checks passed.
   ```

   1 つでも失敗すると、終了コード 1 で終わります。ビルドを飛ばすときは `--no-build` を付けます。

6. 本物のサーバーで試します。`pinion plugin dev` は、プラグインを読み込んだ dev モードのサーバーを起動し、ファイルが変わるたびにビルドして読み込み直します。

   ```sh
   pinion plugin dev --address 127.0.0.1:9010
   ```

   ```text
   Plugin dev server for guard (hook/v1) at http://127.0.0.1:9010
     credentials: pinionadmin / pinionadmin
     try: pinion alias set dev http://127.0.0.1:9010 pinionadmin pinionadmin
     then: pinion mb dev/test && pinion cp FILE dev/test/  (the hook decides)
   Watching for changes (Ctrl+C to stop).
   ```

   別の端末で、表示どおりに試します。

   ```sh
   pinion alias set dev http://127.0.0.1:9010 pinionadmin pinionadmin
   pinion mb dev/test
   pinion cp ./setup.exe dev/test/     # AccessDenied になる
   ```

7. サーバーに入れます。ディレクトリ（ビルドした `plugin.wasm` を含む）を、サーバーの `PINION_PLUGINS_DIR` にコピーして、読み込み直します。

   ```sh
   cp -r ../guard /etc/pinion/plugins/
   pinion plugin reload local
   pinion plugin status local
   ```

| `pinion plugin` のサブコマンド | フラグ | 意味 |
|---|---|---|
| `new NAME` | `--type hook\|transform\|sink\|kms`（既定 `hook`）、`--lang go\|rust\|ts`（既定 `go`）、`--dir DIR`（既定 `.`）、`--sdk DIR` | ひな形を作ります。`sink` は `event-target/v1` です |
| `test [DIR]` | `--no-build` | ビルドして、適合テストと `pinion-plugin.test.yaml` を実行します |
| `dev [DIR]` | `--address`（既定 `127.0.0.1:9000`）、`--no-build` | 変更を見張って読み込み直す開発用サーバーを起動します |
| `validate FILE` | | マニフェストを検査します |
| `status ALIAS` | | サーバーに読み込まれたプラグインの状態を表示します |
| `reload ALIAS [NAME]` | | プラグインを読み込み直します |
| `list` | | PATH にある CLI プラグインを表示します |
| `apis` | | マニフェストに書ける `api` の名前を表示します |

`plugin new` の言語ごとの組み合わせは、次のとおりです。

| `--lang` | 動く形 | 備考 |
|---|---|---|
| `go` | WASM（`kms` だけ gRPC） | `go build` でビルドします |
| `rust` | WASM | `kms` は作れません。`rustup target add wasm32-wasip1` が必要です |
| `ts` | gRPC（`entry: node`、`args: [index.mjs]`） | Node.js 20 以降。AssemblyScript の WASM はひな形がないので、サンプルの `as-key-guard` を参考にします |

> [!WARNING]
> `pinion plugin dev` は、`event-target/v1` のプラグインを通知先として登録しません。表示される `pinion events add dev/BUCKET arn:pinion:sqs::NAME:plugin` を実行すると、ARN が存在しないというエラーになります。イベントを受け取るプラグインは、`pinion plugin test` の `events` の例で確かめるか、`PINION_PLUGINS_DIR` を指定して起動したサーバーで試してください。

### テストの例の書き方

`pinion-plugin.test.yaml` の `cases` には、種類に合わせて次のように書きます。

| 種類 | 入力 | 期待する結果（`expect`） |
|---|---|---|
| `hook/v1` | `write: {operation, bucket, key, size, content_type, metadata, tags, principal}` | `allow`、`reason_contains` |
| `transform/v1` | `transform: {bucket, key, content_type, body または body_file, params, metadata}` | `body`、`body_contains`、`content_type`、`error_contains`、`image_width` |
| `event-target/v1` | `events: [{name, bucket, key, size}]` | `{}`（エラーなし）、`error_contains` |

`kms/v1` は、鍵の発行・復号・別のオブジェクトの鍵として開けないことを、組み込みの適合テストで確かめます。

## WASM の ABI（自分で書くとき）

SDK を使わずに WASM のモジュールを書くときは、次の決まりに従います。

- メモリと、`pinion_alloc(size: i32) -> i32`（`size` バイトの領域を確保して位置を返す関数）を公開します。
- 種類ごとに `pinion_hook`、`pinion_transform`、`pinion_event` のどれかを、`(ptr: i32, len: i32) -> i64` の形で公開します。Pinion は、`pinion_alloc` で確保した領域に protobuf のリクエストを書いて呼び出します。戻り値は、protobuf のレスポンスの位置と長さを `ptr << 32 | len` にまとめたものです。
- `_initialize` を公開しているモジュール（Go の `-buildmode=c-shared` など）は、インスタンスごとに一度だけ初期化します。
- ホスト関数 `pinion.log(level: i32, ptr: i32, len: i32)` でサーバーのログに書けます（0 debug、1 info、2 warn、3 error）。

メッセージの定義は [proto/pinion/plugin/v1/plugin.proto](https://github.com/paps-jp/pinion/blob/main/proto/pinion/plugin/v1/plugin.proto) です。

## サンプル

どのサンプルも、CI で `pinion plugin test` を通しています。

| サンプル | 種類 | 言語・動く形 | すること |
|---|---|---|---|
| [go/examples/hook-guard](https://github.com/paps-jp/pinion/tree/main/sdk/go/examples/hook-guard) | `hook/v1` | Go・WASM | 決めた拡張子と、大きすぎるオブジェクトを拒否します |
| [go/examples/thumbnail](https://github.com/paps-jp/pinion/tree/main/sdk/go/examples/thumbnail) | `transform/v1` | Go・WASM | PNG・JPEG・GIF から PNG のサムネイルを作ります（幅は `x-pinion-param-width`） |
| [go/examples/pii-mask](https://github.com/paps-jp/pinion/tree/main/sdk/go/examples/pii-mask) | `transform/v1` | Go・WASM | テキストの中のメールアドレス・電話番号・カード番号を伏せ字にします |
| [go/examples/kms-file](https://github.com/paps-jp/pinion/tree/main/sdk/go/examples/kms-file) | `kms/v1` | Go・gRPC | マスター鍵（`KMS_FILE_MASTER_KEY`）と AES-256-GCM で鍵に封をします |
| [ts/examples/require-tags](https://github.com/paps-jp/pinion/tree/main/sdk/ts/examples/require-tags) | `hook/v1` | Node.js・gRPC | 決めたタグのないアップロードを拒否します |
| [ts/examples/slack-notify](https://github.com/paps-jp/pinion/tree/main/sdk/ts/examples/slack-notify) | `event-target/v1` | Node.js・gRPC | イベントを Slack に投稿します（`SLACK_WEBHOOK_URL`） |
| [ts/examples/as-key-guard](https://github.com/paps-jp/pinion/tree/main/sdk/ts/examples/as-key-guard) | `hook/v1` | AssemblyScript・WASM | 決めたプレフィックスの下のキーだけを許可します |
| [rust/examples/json-minify](https://github.com/paps-jp/pinion/tree/main/sdk/rust/examples/json-minify) | `transform/v1` | Rust・WASM | ダウンロードのときに JSON を詰めて返します |
| [rust/examples/content-type-guard](https://github.com/paps-jp/pinion/tree/main/sdk/rust/examples/content-type-guard) | `hook/v1` | Rust・WASM | 決めた Content-Type だけを許可します |

## トラブルシューティング

- **`STATE` が `error` になる**：`LAST ERROR` を読みます。マニフェストの誤りなら `pinion plugin validate` で場所がわかります。WASM なら `entry` のファイルがビルドされているかを確認します。
- **gRPC のプラグインが `restarting` を繰り返す**：サーバーのログにプラグインの標準エラー出力が出ています。最初の行に `pinion-plugin|1|tcp|...` を出しているか、必要な環境変数を `permissions.secrets` に書いたかを確認します。
- **書き込みがすべて拒否される**：`fail-closed` のフックが失敗しているか、サーキットブレーカーが開いています（`circuit-open`）。`pinion plugin status` の `LAST ERROR` を確認します。
- **変換で `InvalidRequest` になる**：プラグインの名前が違うか、`permissions.buckets` がそのバケットを含んでいないか、オブジェクトが `max_body` より大きいか、Range を付けています。

## 関連

- [イベント通知とフック](/events/)
- [暗号化](/encryption/)
- [AI エージェント](/ai-agents/)
- [CLI リファレンス](/reference/cli/)
- [環境変数](/reference/environment/)
- [プラグインの契約（abi-v1.md）](https://github.com/paps-jp/pinion/blob/main/docs/plugins/abi-v1.md)
