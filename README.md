# Pinion

**[ドキュメント](https://paps-jp.github.io/pinion/)** ・ **[Documentation (English)](https://paps-jp.github.io/pinion/en/)** ・ [リリース](https://github.com/paps-jp/pinion/releases) ・ [Docker イメージ](https://github.com/paps-jp/pinion/pkgs/container/pinion)

> Pinion is S3- and MinIO-compatible object storage in a single Go binary (MIT OR Apache-2.0). The English documentation is at https://paps-jp.github.io/pinion/en/.

**Pinion（ピニオン）** は、Amazon S3 互換・MinIO 互換のオブジェクトストレージです。1 台で 1 分で動き、そのまま分散構成へ育てられる設計を目指しています。開発は[特定非営利活動法人ぱっぷす](https://www.paps.jp)です。

- 単一バイナリです。サーバー（`pinion server`）とクライアント（`pinion mb/ls/cp/rm ...`）が 1 つにまとまっています。本体は Go の標準ライブラリだけで書いており、外部への依存がありません。
- MinIO の環境変数、起動の書き方、ヘルスチェック URL をそのまま使えます。
- CI 向けの機能を最初から入れています（dev モード、起動時のバケット作成、`pinion wait`、GitHub Action、JSON 出力）。
- ライセンスは `MIT OR Apache-2.0` です。誰でも自由に使えて、フォークしてかまいません。

> 状態：**v1.0.0-rc.9（P2：1.0 の候補版。マルチドライブ・分散構成、Object Lock、暗号化、レプリケーション、OIDC/STS、プラグインと SDK）**。S3 互換性の詳細は [docs/compat.md](docs/compat.md)、設計と今後の計画は [docs/design-study.md](docs/design-study.md) にあります。

## クイックスタート

[リリース](https://github.com/paps-jp/pinion/releases)から OS に合うバイナリ（linux・darwin・windows × amd64・arm64）を取ってくるか、ソースからビルドします。詳しい手順は[ドキュメント](https://paps-jp.github.io/pinion/quickstart/)にあります。

```sh
go build -o pinion ./cmd/pinion     # バイナリを作る（Windows / macOS / Linux）
./pinion server                     # ~/.pinion/data にデータを保存。認証情報を自動生成し、接続先の別名 "local" を登録
./pinion mb local/my-bucket
./pinion cp ./photo.jpg local/my-bucket/
./pinion ls local/my-bucket
```

Docker（MinIO のイメージと同じ書き方で起動できます）：

```sh
docker run -p 9000:9000 -p 9001:9001 -e MINIO_ROOT_USER=admin -e MINIO_ROOT_PASSWORD=change-me-please \
  -v pinion-data:/data ghcr.io/paps-jp/pinion:v1.0.0-rc.9 server /data
```

## Web Console

`pinion server` を起動すると、`http://localhost:9001` で Web Console（日本語・英語）が開きます。サーバー起動時に表示された鍵か、IAM ユーザーの鍵でサインインします。

- セットアップウィザード：用途（CI 成果物、バックアップ、静的配信、データレイク）を選ぶと、おすすめの設定でバケットを作ります
- バケットの一覧・作成・削除、オブジェクトの閲覧・アップロード（ドラッグ＆ドロップ）・ダウンロード・削除・バージョン履歴
- バケットごとのゴミ箱の設定と、保護レベル（0〜4）と次にやることの表示
- ユーザーの追加・無効化・削除（admin 権限のあるユーザーだけ）

Console の操作は、サインインしたユーザー自身の鍵で署名した S3・管理 API のリクエストとして処理されます。権限・フック・通知・メトリクスは、ほかのクライアントと同じように効きます。ポートは `--console-address`（`PINION_CONSOLE_ADDRESS`）で変えられ、`off` で無効にできます。

## CI / パイプラインでの使い方

```sh
pinion server --dev --buckets artifacts,cache --seed ./fixtures &   # データは一時的で、終了時に削除
pinion wait http://127.0.0.1:9000                                   # 起動完了まで待つ
```

- dev モードの認証情報は `pinionadmin` / `pinionadmin` です。環境変数で上書きできます。
- `--seed DIR` を指定すると、`DIR/<バケット名>/...` の構造のまま、バケットとオブジェクトとして読み込みます。
- GitHub Actions では、このリポジトリの `action.yml` を使えます。`AWS_ENDPOINT_URL` などの環境変数も自動で設定されます。

```yaml
- uses: paps-jp/pinion@main
  with:
    buckets: artifacts
- run: aws s3 cp build.zip s3://artifacts/
```

Go のテストでは、[Testcontainers](https://golang.testcontainers.org/) 用のモジュール `github.com/paps-jp/pinion/testcontainers/go` を使えます（本体とは別の Go モジュールなので、Pinion 本体の依存は増えません）。

```go
ctr, err := pinion.Run(ctx, pinion.DefaultImage, pinion.WithBuckets("artifacts"))
testcontainers.CleanupContainer(t, ctr)
addr, _ := ctr.ConnectionString(ctx) // minio-go の minio.New(addr, ...) にそのまま渡せる
```

## リリース

`v*` のタグを push すると、[.github/workflows/release.yml](.github/workflows/release.yml) が各 OS 向けのバイナリ（linux・darwin・windows × amd64・arm64、`SHA256SUMS` 付き）を GitHub リリースに置き、マルチアーキテクチャのイメージを `ghcr.io/paps-jp/pinion:<タグ>` に公開します。`-alpha` などが付いたタグはプレリリース扱いで、`latest` は更新しません。

## MinIO との互換性

| MinIO | Pinion | 備考 |
|---|---|---|
| `MINIO_ROOT_USER` / `MINIO_ROOT_PASSWORD` | `PINION_ROOT_USER` / `PINION_ROOT_PASSWORD` | どちらの名前でも受け付けます |
| `MINIO_VOLUMES` / `MINIO_ADDRESS` / `MINIO_DOMAIN` / `MINIO_REGION` | `PINION_*` の同名の変数 | どちらの名前でも受け付けます |
| `minio server /data --console-address :9001` | そのまま動きます | `--console-address` で Web Console の待ち受け先を指定できます（既定は `:9001`） |
| `/minio/health/live`、`/minio/health/ready` | 同じ URL | `/pinion/health/*` でも応答します |
| `MC_HOST_<alias>` | そのまま使えます | `PINION_HOST_<alias>` も使えます |
| `server /data{1...4}`、`server http://node{1...4}/data{1...4}` | そのまま動きます | Reed–Solomon のイレイジャーコーディングで保存します。パリティは `MINIO_STORAGE_CLASS_STANDARD=EC:N`（`PINION_` も可）で変えられます。Pinion 自身のディスク上の形式は MinIO と異なりますが、止めた MinIO のドライブは `pinion migrate import` で直接読み込めます（S3 経由なら `pinion migrate run`） |
| ディスク上のデータ形式（`xl.meta`） | 互換なし（読み込みは可） | Pinion 自身の形式は別です。MinIO のデータは `pinion migrate import` で取り込むか、`pinion server --minio-takeover` でその場で引き継げます（S3 経由のコピーなら `pinion migrate run`、rclone など） |

## MinIO からの移行

```sh
pinion alias set minio http://old-minio:9000 ACCESS_KEY SECRET_KEY
pinion migrate plan minio local      # 事前診断：何が移せて、何が失われるかを確認
pinion migrate run  minio local      # コピー（途中で止まっても再実行で続きから。1件ずつ中身を照合）
pinion migrate sync minio local --remove   # 切り替え直前に差分だけをコピー
pinion migrate import /mnt/minio/data local --versions all   # 止めた MinIO のドライブから直接取り込む
```

引き継げる項目と手順の詳細は [docs/migration-from-minio.md](docs/migration-from-minio.md) にあります。

## 運用（TLS・メトリクス・診断・宣言的な設定）

```sh
pinion server /data --certs-dir /etc/pinion/certs   # public.crt / private.key（MinIO と同じ配置）。PINION_TLS_CERT / PINION_TLS_KEY でも指定できます
pinion server --dev --tls                           # 開発用の自己署名証明書を自動で作り、alias "local" から信頼します
pinion doctor local                                 # 疎通・認証・時刻のずれ・TLS の期限・保護レベル・ディスクの空きを診断
pinion diff  -f pinion.yaml local                   # 宣言した状態との差分を表示
pinion apply -f pinion.yaml local                   # 差分を適用（何度実行しても結果は同じ）
```

- メトリクス：`/pinion/metrics` と、MinIO と同じパスの `/minio/v2/metrics/{cluster,node}` で Prometheus 形式を出力します。認証は、既定では SigV4（root か `admin:Prometheus`）、`PINION_PROMETHEUS_TOKEN` を設定すると Bearer トークン、`PINION_PROMETHEUS_AUTH_TYPE=public` で認証なしになります。主なダッシュボード向けに、MinIO と同じ名前（`minio_s3_requests_total` など）でも出力します。
- `pinion.yaml` の形式は [docs/schema/pinion.schema.json](docs/schema/pinion.schema.json)（JSON Schema）にあります。管理するのは書いてあるものだけで、書いていないものは削除しません。
- CLI は自己署名の証明書向けに `--insecure` と、alias ごとの `caFile` に対応しています。

## イベント通知・フック・プラグイン

```sh
# 通知先はサーバー側で設定します（MinIO と同じ MINIO_NOTIFY_WEBHOOK_* も使えます）
PINION_NOTIFY_WEBHOOK_ENABLE_CI=on PINION_NOTIFY_WEBHOOK_ENDPOINT_CI=https://ci.example.com/hook pinion server /data
pinion events add local/media ci --event put --suffix .jpg    # arn:pinion:sqs::ci:webhook に送る
pinion events targets local                                   # キュー・DLQ・配送数を確認
pinion events replay local --since 1h                         # 失敗した下流処理をやり直す
pinion events retry local                                     # DLQ に入ったイベントを送り直す
```

- Kafka と NATS にも送れます（`MINIO_NOTIFY_KAFKA_*`・`MINIO_NOTIFY_NATS_*` も同じ意味で使えます）。どちらも自前のクライアントで、Kafka は acks=all・TLS・SASL（PLAIN、SCRAM-SHA-256/512）、NATS は TLS・ユーザーとパスワード・トークン・JetStream の受領確認に対応しています。

  ```sh
  PINION_NOTIFY_KAFKA_ENABLE_K1=on PINION_NOTIFY_KAFKA_BROKERS_K1=kafka1:9092,kafka2:9092 PINION_NOTIFY_KAFKA_TOPIC_K1=s3-events \
  PINION_NOTIFY_NATS_ENABLE_N1=on PINION_NOTIFY_NATS_ADDRESS_N1=nats:4222 PINION_NOTIFY_NATS_SUBJECT_N1=s3.events PINION_NOTIFY_NATS_JETSTREAM_N1=on \
  pinion server /data
  pinion events add local/media arn:pinion:sqs::k1:kafka --event put
  ```
- イベントは S3 と同じ `Records[]` の形で送ります（MinIO と同じく、先頭に `EventName` と `Key` も付けます）。ディスク上のキューに積み、再送（間隔を倍々に延ばす）、DLQ、送り直しのための 24 時間分のログを持っています。対応する種類は ObjectCreated、ObjectRemoved、ObjectTagging、LifecycleExpiration です。
- 書き込み前のフック：`PINION_HOOK_PUT_ENDPOINT` を設定すると、PUT・コピー・マルチパートの開始の前に JSON で問い合わせ、`{"allow": false, "reason": "..."}` なら拒否します。`PINION_HOOK_PUT_BUCKETS`、`PINION_HOOK_PUT_PREFIX`、`PINION_HOOK_TIMEOUT`、`PINION_HOOK_FAIL=open|closed`（既定は closed）で動きを調整できます。
- CLI プラグイン：`pinion foo` と打つと、PATH にある `pinion-foo` を実行します（git や kubectl と同じ方式）。
- **WASM・gRPC プラグイン**：書き込みの検査（`hook/v1`）、ダウンロード時の変換（`transform/v1`、`GET ...?x-pinion-transform=名前`）、イベントの受け取り（`event-target/v1`）、外部の鍵管理（`kms/v1`）を足せます。WASM は自前のインタプリタ（WebAssembly 2.0 の公式テストに合格）で、ファイルにもネットワークにも触れない状態で動かし、命令数・メモリ・時間に上限を付けます。gRPC は子プロセスとして起動し、落ちたら再起動し、失敗が続けば一時的に呼ぶのをやめます。
  ```sh
  PINION_PLUGINS_DIR=/etc/pinion/plugins pinion server /data
  pinion plugin status local
  ```
  契約は [docs/plugins/abi-v1.md](docs/plugins/abi-v1.md)、マニフェストの形式は [docs/schema/pinion-plugin.schema.json](docs/schema/pinion-plugin.schema.json)（`pinion plugin validate` で検査できます）です。
- **プラグインの開発**：Go・TypeScript（Node.js と AssemblyScript）・Rust の SDK（[sdk/](sdk/)、どれも標準ライブラリだけ）と、ひな形・開発サーバー・適合テストを用意しています。サンプル（サムネイル、個人情報のマスク、Slack 通知、外部 KMS など 9 個）は CI で適合テストを通しています。
  ```sh
  pinion plugin new guard --type hook --lang go   # --lang rust / ts、--type transform / sink / kms
  cd guard && pinion plugin test                  # ビルド・適合テスト・pinion-plugin.test.yaml の例
  pinion plugin dev                               # 変更するたびに作り直して読み込み直す開発サーバー
  ```

## 観測（OpenTelemetry）

`OTEL_EXPORTER_OTLP_ENDPOINT=http://collector:4318` を設定すると、トレース・メトリクス・監査ログを OTLP/HTTP（protobuf）で送ります（標準の `OTEL_*` 環境変数に従います）。S3 の操作ごとのスパンは、クライアントの `traceparent` を引き継ぎ、ノード間の内部 RPC にも伝わります。監査ログには、操作・バケット・キー・アクセスキー・送信元・User-Agent・`x-pinion-agent-session`（AI エージェントのセッション）を記録します。Prometheus 形式の `/pinion/metrics` も引き続き使えます。

## データ保護（ゴミ箱・時刻を指定した復元・保護レベル）

```sh
pinion mb --trash 7d local/docs              # 削除・上書きしたデータを 7 日間残すバケットを作る（バージョニングと自動削除）
pinion trash enable local/photos --days 30   # 既存のバケットにゴミ箱を付ける
pinion restore local/docs --at 2026-11-28T09:00 --dry-run   # その時刻の状態に戻すと何が変わるかを確認
pinion restore local/docs --ago 1h                          # 1 時間前の状態に巻き戻す（パイプラインのやり直しに）
pinion status local                          # 保護レベルと、次に取るべき手順を表示
```

- **Object Lock（書き換えできないコピー）**：ランサムウェアや認証情報の漏洩で、バックアップまで消されるのを防ぎます。

  ```sh
  pinion mb --lock governance:30d local/backups     # 30 日間は削除・上書きで消せない（管理者は解除の権限で例外にできる）
  pinion mb --lock compliance:1y local/ledger       # 1 年間は root を含めて誰も消せない
  pinion retention info local/ledger/2026.csv       # バージョンごとの保持期限
  pinion legalhold on local/backups/db.dump         # 期限に関係なく、解除するまで消せなくする
  ```

  S3 の Put/GetObjectLockConfiguration、Put/GetObjectRetention、Put/GetObjectLegalHold、`x-amz-object-lock-*` ヘッダー、`x-amz-bypass-governance-retention` に対応しています。ライフサイクルやゴミ箱も、保持期間内のバージョンは消しません。Console のウィザードの「バックアップ」テンプレートは、ゴミ箱に加えて Object Lock（governance・30 日）を有効にします。
- **別拠点へのレプリケーション**：新しく書いたバージョンを、別の S3（別の Pinion、MinIO、AWS S3、R2 など）へ非同期で一方向にコピーします。

  ```sh
  pinion alias set dr https://dr.example.com:9000 ACCESS_KEY SECRET_KEY
  pinion replicate add local/prod --to dr/prod-copy --delete-markers   # 以後の書き込みを複製（バージョニングは自動で有効化）
  pinion replicate resync local/prod                                   # 既存のオブジェクトも複製
  pinion replicate status local                                        # 待ち件数・失敗件数・遅延
  pinion verify --replica local/prod                                   # 複製先と突き合わせる
  ```

  S3 の Put・Get・DeleteBucketReplication（prefix・タグでの絞り込み、削除マーカーの複製）と `x-amz-replication-status`（PENDING・COMPLETED・FAILED・REPLICA）に対応しています。送り先の認証情報は root の秘密で暗号化して保存します。キューはディスクに置くため、再起動しても続きから送ります。送り先が止まっている間は再送を続け、遅延と失敗件数はメトリクス（`pinion_replication_*`）でも確認できます。複数のドライブ（保護レベル 1 以上）で、全バケットのゴミ箱とレプリケーションを有効にすると保護レベル 3、さらに Object Lock も使うと保護レベル 4 になります。
- **サーバー側の暗号化（SSE）**：オブジェクトごとに別の鍵を作り、AES-256-GCM で 64 KiB ずつ暗号化して保存します（範囲を指定した読み出しにも対応します）。

  ```sh
  export PINION_KMS_SECRET_KEY="my-key:$(openssl rand -base64 32)"   # MINIO_KMS_SECRET_KEY も同じ形式で使えます
  pinion server
  pinion encrypt set local/secrets s3                 # バケットの既定を SSE-S3 にする
  pinion admin kms key create local team-a            # SSE-KMS 用の鍵を追加する
  pinion encrypt set local/finance kms:team-a
  ```

  SSE-S3（`AES256`）、SSE-KMS（`aws:kms` と鍵 ID）、SSE-C（利用者が渡す鍵。HTTPS が必須）と、Put・Get・DeleteBucketEncryption に対応しています。鍵の情報は暗号化したままメタデータに保存し、平文の鍵はディスクに書きません。KMS の鍵は、マスター鍵から HKDF で導出します。外部の KMS（Vault など）は、`kms/v1` の gRPC プラグインを `PINION_KMS_PLUGIN=名前` で指定するとつながります（オブジェクトごとの鍵を外部の KMS が発行し、封をした形だけを保存します）。
- `pinion server --trash-default 7d`（または `PINION_TRASH_DEFAULT`）を付けて起動すると、新しく作るバケットすべてでゴミ箱が有効になります。
- ライフサイクル：Expiration（Days / Date / ExpiredObjectDeleteMarker）、NoncurrentVersionExpiration（NoncurrentDays / NewerNoncurrentVersions）、AbortIncompleteMultipartUpload、Prefix・タグ・サイズでの絞り込みに対応しています。走査の間隔は `PINION_SCANNER_INTERVAL`（既定は 1 時間）で変えられ、`pinion lifecycle run local` ですぐに実行することもできます。
- CORS はバケットごとのルール（PutBucketCors）で判定します。開発用に、すべて許可する `PINION_CORS_ALLOW_ALL=1` も用意しています。

## 複数ドライブ（イレイジャーコーディング・自動修復・障害の練習）

```sh
pinion server /data{1...4}                 # 4 台のドライブに分散して保存（既定は EC:2 = 2 台まで壊れても読める）
pinion verify local                        # 全データを読み、ビットロット（静かな破損）や欠けを検査（読むだけ）
pinion admin heal local --deep             # 欠けや破損を、残りのドライブから作り直す
pinion server --dev /tmp/d{1...4}          # 練習用。dev モードでは障害を注入できる
pinion chaos kill-drive local d3           # ドライブ 3 を止める（読み書きは続く）
pinion chaos corrupt local d2              # ドライブ 2 のデータを壊す → verify で検出、heal で修復
pinion chaos revive local d3
```

- ドライブの台数から、2〜16 台ずつのセット（Erasure Set）に分けます。パリティ数は `PINION_STORAGE_CLASS_STANDARD=EC:N`（`MINIO_STORAGE_CLASS_STANDARD` も可）で変えられます。
- データは 1 MiB ごとに Reed–Solomon で符号化し、ブロックごとに SHA-256 を付けて保存します。読み出し時に壊れたブロックを見つけると、残りのドライブから復元して返し、自動修復の待ち行列に入れます。
- 書き込みの途中でドライブが落ちた場合や、ドライブを空のディスクに交換した場合は、自動修復（Heal）で元に戻ります。全体の確認は `PINION_HEAL_INTERVAL`（既定は 24 時間）ごとに行います。
- 複数ノードで動かすときは、全ノードに同じエンドポイントの一覧を同じ順番で渡します（MinIO と同じ書き方です）。

  ```sh
  # 4 台のノード（node1〜node4）で、それぞれ 4 台のドライブを使う
  pinion server http://node{1...4}:9000/data{1...4}
  ```

  ノード間の通信は、S3 と同じポートで HTTP/2 を使います（TLS を設定すると HTTPS になり、`--certs-dir` の証明書と `CAs/` を使って相手を検証します）。リクエストには root の認証情報から作った鍵で署名するため、全ノードで同じ `PINION_ROOT_USER` / `PINION_ROOT_PASSWORD` を使ってください。最初のノードが空のドライブをまとめて初期化し、ほかのノードはそれを待ちます。書き込みは過半数のノードから取るロックで直列化します。ノードが落ちても、残りのドライブで読み書きを続けます。戻ってきたノードは、留守の間に書かれたデータを自動修復で取り込みます。
- 証明書を手作業で配らずにクラスタを作るには、`pinion cluster init` と `pinion cluster join` を使います。最初のノードがクラスタ専用の CA を作り、参加するノードには参加トークン（CA の指紋と参加用の秘密を含む）を渡すだけで、ノード証明書が自動で発行されます。トークンは `pinion cluster token` で作り直すまで何度でも使えるので、全ノードが参加したら作り直して前のトークンを無効にしてください。ノード間の通信は相互 TLS（mTLS）になり、証明書を持たない相手からの内部 RPC は拒否します。

  ```sh
  # node1
  pinion cluster init --advertise https://node1:9000 https://node{1...4}:9000/data{1...4}
  pinion server
  # node2〜node4（node1 が表示したトークンを使う）
  pinion cluster join pinion-join-... --advertise https://node2:9000
  pinion server
  pinion cluster status local                 # ノードとメタデータ（Raft）の状態
  ```

  IAM などのクラスタ全体の設定は、自前実装の Raft で全ノードに複製します（投票するノードは最大 5 台で、それ以外は learner）。オブジェクトのデータとバケットの設定は、イレイジャーコーディングされたドライブに保存します。
- `pinion dev --nodes 4 --drives 4` は、1 つのプロセスの中で 4 ノード × 4 ドライブのクラスタを起動します（ノードごとに別のポートを使い、本物と同じ内部 RPC で通信します）。`pinion chaos kill-drive local node2/d3` で障害を起こし、`pinion verify` と `pinion admin heal` で修復の様子を確かめられます。
- ドライブの状態と修復の進み具合は、`pinion admin info`、Console の「保護レベル」ページ、メトリクス（`pinion_drive_online`）で確認できます。1 ドライブのサーバーでも `pinion verify` で MD5 による破損検査ができます（修復はできないため、別の場所のコピーから戻してください）。

## ユーザーと権限（IAM）

```sh
pinion admin user add local alice --policy readonly          # シークレットは自動で生成され、一度だけ表示されます
pinion admin policy create local home-write ./policy.json   # AWS と同じ形式のポリシー JSON
pinion admin policy attach local home-write --user alice
pinion admin group add local devs --members alice --policy readwrite
pinion admin svcacct add local --parent alice --expiry 24h  # 期限付きの鍵（インラインポリシーでさらに絞れます）
pinion admin backup-config local --out backup.json --passphrase-env BACKUP_PASS
```

- 組み込みポリシー：`readwrite`、`readonly`、`writeonly`、`consoleAdmin`、`diagnostics`（ここまでは MinIO と同じ名前）、AI エージェント向けの `agent-readonly` と `agent-sandbox`（`agents/<ユーザー名>/` の下にだけ書き込めて、削除はできません）。
- バケットポリシー（Principal `"*"` による匿名公開を含む）、明示的な拒否の優先、Condition（IP アドレス、`aws:SecureTransport`、`s3:prefix` など）、`${aws:username}` に対応しています。
- IAM の情報は、root の鍵から作った鍵で暗号化して保存します。root のパスワードを変えたときは、一度だけ `PINION_ROOT_PASSWORD_OLD` に古いパスワードを渡して起動してください。
- 管理 API：`/pinion/admin/v1`（SigV4 で認証）。仕様は [docs/api/admin-v1.json](docs/api/admin-v1.json)（OpenAPI 3.1）にあります。

### 一時的な認証情報（STS）とシングルサインオン（OpenID Connect）

S3 と同じポートで STS の `AssumeRole` と `AssumeRoleWithWebIdentity` に答えます（`POST /`、AWS と同じ形式）。返す鍵は期限付き（15 分〜12 時間、既定 1 時間）で、`X-Amz-Security-Token` と一緒に使います。AWS SDK・minio-go・`aws sts assume-role` がそのまま使えます。

```sh
# OpenID プロバイダー（Keycloak、Entra ID、Google、Okta など）をつなぐ
PINION_IDENTITY_OPENID_CONFIG_URL=https://idp.example.com/.well-known/openid-configuration PINION_IDENTITY_OPENID_CLIENT_ID=pinion PINION_IDENTITY_OPENID_CLIENT_SECRET=... pinion server /data
```

- `AssumeRole`：IAM ユーザー（またはサービスアカウント）の鍵で署名して呼ぶと、その人の権限の一時的な鍵が返ります。`Policy` でさらに絞れます。元のユーザーを無効にすると、一時的な鍵も使えなくなります。
- `AssumeRoleWithWebIdentity`：OpenID の ID トークン（署名 RS256/384/512・PS256/384/512・ES256/384/512・EdDSA）を検証し、`policy` claim（`PINION_IDENTITY_OPENID_CLAIM_NAME` で変更可）に書かれたポリシーの鍵を返します。全員に同じポリシーを与えるなら `PINION_IDENTITY_OPENID_ROLE_POLICY=readonly`。`${aws:username}` は `preferred_username`（なければ `email`、`sub`）になります。
- Console には「シングルサインオンでサインイン」ボタンが出ます（認可コード＋PKCE・state・nonce）。プロバイダーに登録するリダイレクト URI は `https://<console>/api/oidc/callback` です（`PINION_IDENTITY_OPENID_REDIRECT_URI` で固定できます）。
- 一時的な鍵はサーバーに状態を持ちません（root の鍵から作った鍵で封をしたトークン）。クラスタのどのノードでも使え、root のパスワードを変えると全部失効します。
- 環境変数は `MINIO_IDENTITY_OPENID_*` も同じ意味で使えます。

## 対応している S3 API

- **バケット**：ListBuckets、CreateBucket、HeadBucket、DeleteBucket、GetBucketLocation、Get・PutBucketVersioning（有効・一時停止）、GetBucketAcl
- **オブジェクト**：PutObject、POST Object（HTML フォームからのアップロード。ポリシーは SigV4 と V2 の署名に対応）、GetObject（Range 指定、条件付き取得、`response-*` パラメーター、partNumber 指定）、HeadObject、DeleteObject、DeleteObjects、CopyObject（メタデータとタグの COPY / REPLACE 指定）、Get・Put・DeleteObjectTagging
- **一覧**：ListObjects（V1）、ListObjectsV2（prefix、delimiter、継続トークン、`encoding-type=url`）、ListObjectVersions（全バージョンと削除マーカー、ページ分割）
- **バージョニング**：PUT ごとに新しいバージョンを作成。`versionId` を指定した GET・HEAD・DELETE・CopyObject・タグ操作。削除マーカーの作成と削除。CLI では `pinion version enable|suspend|info` と `pinion ls --versions` が使えます
- **マルチパート**：Create、UploadPart、UploadPartCopy、Complete、Abort、ListParts、ListMultipartUploads
- **認証**：SigV4 のヘッダー方式、署名付き URL（Presigned URL）、aws-chunked 形式の分割転送（`STREAMING-AWS4-HMAC-SHA256-PAYLOAD` とその `-TRAILER` 版、`STREAMING-UNSIGNED-PAYLOAD-TRAILER`）、一時的な認証情報（`X-Amz-Security-Token`、STS の AssumeRole・AssumeRoleWithWebIdentity）
- **認可**：IAM ポリシーとバケットポリシーを、操作ごとの権限名（`s3:GetObject` など）で判定します。Get・Put・DeleteBucketPolicy、GetBucketPolicyStatus
- **レプリケーション**：Get・Put・DeleteBucketReplication（外部の S3 への一方向・非同期）
- **Object Lock**：CreateBucket（`x-amz-bucket-object-lock-enabled`）、Get・PutObjectLockConfiguration、Get・PutObjectRetention、Get・PutObjectLegalHold、GOVERNANCE と COMPLIANCE、解除の権限（`s3:BypassGovernanceRetention`）
- **サーバー側の暗号化**：SSE-S3、SSE-KMS、SSE-C（Put・Get・Head・Copy・Multipart・範囲指定）、Get・Put・DeleteBucketEncryption
- **ライフサイクル・CORS**：Get・Put・DeleteBucketLifecycleConfiguration、Get・Put・DeleteBucketCors、ルールに沿った事前確認（preflight）と応答ヘッダー
- **通知**：Get・PutBucketNotificationConfiguration（Queue・Topic・CloudFunction の各形式、prefix・suffix の絞り込み）
- **データの整合性**：Content-MD5、`x-amz-content-sha256`、チェックサム（CRC32、CRC32C、CRC64NVME、SHA1、SHA256）。ヘッダーでも末尾（トレーラー）でも受け付けます。クライアントがチェックサムを付けない場合は、S3 と同じく CRC64NVME を自動で計算します
- **条件付き書き込み**：`If-None-Match: *`、`If-Match`

**未対応**（予定のフェーズ）：ACL（`private` 以外の付与。代わりにバケットポリシーを使います）、Signature Version 2（POST Object のポリシーを除く）、ストレージクラスの移行（Transition）、`mc admin` 互換（法務の確認後）。未対応の操作には、理由と予定を書いた `NotImplemented` エラーを返します。ceph/s3-tests の結果は [docs/compat.md](docs/compat.md) にあります。

## AI エージェント・自動化に向けた作り

- `pinion mcp ALIAS`：AI エージェント向けの MCP サーバー（標準入出力。S3 のポートの `/pinion/mcp` で HTTP でも使えます）。既定は読み取り専用です。`--allow-write` を付けても、書き込みは**人が承認するまで実行されません**（`pinion mcp approve`・Console の「承認」ページ）。詳しくは [docs/ai-agents.md](docs/ai-agents.md) を見てください。
- `pinion search ALIAS[/BUCKET] 'tag.project=x AND size>1GB AND modified<7d AND key^logs/'`：タグ・ユーザーメタデータ・サイズ・更新日時・Content-Type でオブジェクトを探せます（Console の検索欄、MCP の `search_objects` からも）。
- AI が読みやすいドキュメント：[docs/llms.txt](docs/llms.txt)、[CLI](docs/reference/cli.md)、[環境変数](docs/reference/environment.md)、[エラーコード](docs/reference/errors.md) のリファレンス。
- すべてのコマンドで `--output json` が使えます。終了コードは 0（成功）、1（エラー）、2（使い方の誤り）です。
- エラーには、対処方法を書いた `hint` を付けます。XML の `<Hint>` 要素と `X-Pinion-Hint` ヘッダーの両方で返します。
- 破壊的な操作には安全装置を付けています。`rm --recursive` は `--force` を付けないと実行できず、`--dry-run` で事前に確認できます。
- 開発用の指示は [AGENTS.md](AGENTS.md) にまとめています。

## 開発

```sh
go vet ./... && go test ./...
```

テストには、AWS の公式テストベクターでの署名検証、AWS SDK for Go v2 と minio-go を使った結合テスト、CLI の一連の操作のテストが含まれます。

## ライセンス

[MIT](LICENSE-MIT) と [Apache-2.0](LICENSE-APACHE) のうち、好きな方を選べます（`MIT OR Apache-2.0`）。
「MinIO」は MinIO, Inc. の商標です。Pinion は MinIO, Inc. とは関係のない、独立したプロジェクトです。
