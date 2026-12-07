---
title: 本番での運用
description: TLS、ヘルスチェック、メトリクス、OpenTelemetry、ログ、診断、宣言的な設定、バックアップ、アップグレードなど、本番で Pinion を動かすための設定と手順です。
---

Pinion は 1 つのバイナリで動き、追加のミドルウェアなしで本番に置けます。ただし、本番では通信の暗号化、監視、設定の管理、バックアップを自分で用意する必要があります。このページでは、そのための設定と手順をまとめます。サーバーのフラグと主な環境変数の一覧は最後の方にあります。

## 本番の前に確かめること

- root の鍵を自分で決め、アプリには別のユーザーかサービスアカウントを渡す（[ユーザーと権限](/iam/)）。
- TLS を設定する（この下の節）。
- ディスクの故障に備える。複数ドライブ（[分散構成](/distributed/)）、別の拠点へのコピー（[レプリケーション](/replication/)）、ゴミ箱（[データを守る](/data-protection/)）を組み合わせます。
- ヘルスチェックとメトリクスを監視に登録する。
- 設定のバックアップを取る（`pinion admin backup-config`）。
- `pinion doctor` で診断し、警告がないことを確かめる。

## TLS を設定する

Pinion は TLS 1.2 以上で HTTPS を提供します。S3 の API と Web Console は同じ証明書を使います。

1. 証明書と秘密鍵を、MinIO と同じ名前で 1 つのディレクトリに置きます。中間証明書があるときは、`public.crt` にサーバー証明書の後ろに続けて入れます。

   ```text
   /etc/pinion/certs/
     public.crt     サーバー証明書（PEM）
     private.key    秘密鍵（PEM）
     CAs/           ほかのノードの証明書を発行した CA（複数ノードのときだけ）
   ```

2. 秘密鍵を、サーバーを動かすユーザーだけが読めるようにします。

   ```sh
   chmod 600 /etc/pinion/certs/private.key
   ```

3. `--certs-dir` を付けて起動します。

   ```sh
   pinion server --certs-dir /etc/pinion/certs /mnt/disk{1...4}
   ```

   起動時の表示に、証明書のファイル、期限、指紋が出ます。

   ```text
     S3 API     : https://127.0.0.1:9000
     Console    : https://127.0.0.1:9001
     TLS        : /etc/pinion/certs/public.crt (expires 2027-11-29, sha256 f616ac4a422ad375...)
   ```

4. クライアントから確かめます。

   ```sh
   pinion doctor local
   ```

証明書は、次の順番で探します。

| 順番 | 指定のしかた | 内容 |
|---|---|---|
| 1 | `PINION_TLS_CERT` と `PINION_TLS_KEY` | 証明書と秘密鍵のファイルを直接指定します |
| 2 | `--certs-dir DIR`（`PINION_CERTS_DIR`、`MINIO_CERTS_DIR`） | `DIR/public.crt` と `DIR/private.key`。ないとエラーで止まります |
| 3 | `~/.pinion/certs/` | ここに `public.crt` と `private.key` があれば、指定がなくても使います |
| 4 | `--tls` | 開発用の自己署名証明書を `~/.pinion/certs-dev/` に作ります（下の TIP） |

- `CAs/` の CA は、複数ノードでほかのノードを検証するときに使います（`--certs-dir` を使ったときだけ読みます）。
- 証明書の期限が 30 日を切ると、起動時のログに警告を出します。`pinion doctor` は 30 日未満で警告、14 日未満で失敗にします。
- 証明書を更新したら、サーバーを再起動します。動いている間に読み直すことはしません。
- `pinion cluster init` で作ったクラスタでは、クラスタの証明書を自動で使います（[分散構成](/distributed/)）。

> [!TIP]
> `pinion server --dev --tls` は、`localhost`、`127.0.0.1`、`::1`、ホスト名を含む 1 年間有効の自己署名証明書を作り、alias `local` からはその証明書を信頼します。本番では使わないでください。`--dev` なしで `--tls` を使うと、ログに警告が出ます。自己署名の証明書のサーバーに CLI でつなぐときは、alias の `--ca FILE` を使います（`--insecure` は検証を止めるので開発だけにします）。

## ヘルスチェック

ヘルスチェックの URL は認証なしで使えます。`GET` と `HEAD` に答え、状態は HTTP のステータスコードで返します。

| パス | 返すもの |
|---|---|
| `/minio/health/live`、`/pinion/health/live` | プロセスが動いていれば `200`。起動中（ほかのノードを待っている間）も `200` です |
| `/minio/health/ready`、`/pinion/health/ready` | リクエストを受け付けられれば `200`。起動中は `503`（`Retry-After: 1` 付き） |
| `/minio/health/cluster`、`/minio/health/cluster/read` | `ready` と同じです（MinIO と同じパスを使う監視向け） |

Kubernetes では、次のように設定します。

```yaml
livenessProbe:
  httpGet:
    path: /minio/health/live
    port: 9000
    scheme: HTTPS        # TLS を使わないときは HTTP
readinessProbe:
  httpGet:
    path: /minio/health/ready
    port: 9000
    scheme: HTTPS
```

このリポジトリの Docker イメージには、`pinion --insecure wait --timeout 2s local`（サーバーが自分自身に向ける別名）を使う `HEALTHCHECK` が入っています。スクリプトから起動を待つときも `pinion wait URL` が使えます。

## メトリクス（Prometheus）

Prometheus 形式のメトリクスを、次のパスで出力します。どれも同じ内容です。

- `/pinion/metrics`
- `/minio/v2/metrics/cluster`、`/minio/v2/metrics/node`、`/minio/v2/metrics/bucket`（MinIO と同じパス）

認証のしかたは、環境変数で選びます。

| 方式 | 設定 | 取得のしかた |
|---|---|---|
| 署名（既定） | なし | SigV4 で署名したリクエスト。root か、`admin:Prometheus` を許すポリシーを持つユーザー |
| Bearer トークン | `PINION_PROMETHEUS_TOKEN=トークン` | `Authorization: Bearer <トークン>` ヘッダー。設定すると、署名での取得はできなくなります |
| 認証なし | `PINION_PROMETHEUS_AUTH_TYPE=public`（`MINIO_PROMETHEUS_AUTH_TYPE` も可） | だれでも取得できます。トークンより優先します |

Prometheus は SigV4 で署名できないので、Bearer トークンを使うのが簡単です。

1. トークンを決めて、サーバーに設定します。

   ```sh
   export PINION_PROMETHEUS_TOKEN="$(openssl rand -hex 32)"
   pinion server --certs-dir /etc/pinion/certs /mnt/disk{1...4}
   ```

2. Prometheus の設定に、同じトークンを書きます。

   ```yaml
   scrape_configs:
     - job_name: pinion
       metrics_path: /pinion/metrics
       scheme: https
       authorization:
         credentials: "<PINION_PROMETHEUS_TOKEN と同じ値>"
       static_configs:
         - targets: ["node1:9000", "node2:9000", "node3:9000", "node4:9000"]
   ```

3. 取れることを確かめます。

   ```sh
   curl -H "Authorization: Bearer $PINION_PROMETHEUS_TOKEN" https://node1:9000/pinion/metrics | head
   ```

主なメトリクスは次のとおりです。

| 名前 | 種類 | 内容 |
|---|---|---|
| `pinion_s3_requests_total{api,code}` | counter | S3 の操作と HTTP ステータスごとのリクエスト数 |
| `pinion_s3_request_duration_seconds{api}` | histogram | 操作ごとの応答時間 |
| `pinion_s3_received_bytes_total`、`pinion_s3_sent_bytes_total` | counter | 受け取ったバイト数、送ったバイト数 |
| `pinion_drive_online{drive}` | gauge | ドライブが動いていれば 1 |
| `pinion_drive_total_bytes{drive}`、`pinion_drive_free_bytes{drive}` | gauge | ドライブの容量と空き |
| `pinion_buckets`、`pinion_bucket_objects{bucket}`、`pinion_bucket_usage_bytes{bucket}` | gauge | バケットの数、オブジェクトの数、使っている容量 |
| `pinion_protection_level` | gauge | 保護レベル（0〜4） |
| `pinion_replication_queued{target}`、`pinion_replication_lag_seconds{target}`、`pinion_replication_failed_total{target}` | gauge / counter | レプリケーションの待ち件数、遅れ、失敗 |
| `pinion_lifecycle_expired_objects_total` など | counter | ライフサイクルで消した件数 |
| `pinion_iam_users`、`pinion_uptime_seconds`、`pinion_build_info{version,commit}` | gauge | ユーザー数、稼働時間、版 |

MinIO 向けのダッシュボードのために、`minio_s3_requests_total`、`minio_s3_requests_errors_total`、`minio_s3_traffic_received_bytes`、`minio_s3_traffic_sent_bytes`、`minio_node_drive_total_bytes`、`minio_node_drive_free_bytes`、`minio_bucket_usage_object_total`、`minio_bucket_usage_total_bytes` も出力します。

> [!NOTE]
> 複数ノードでは、各ノードがそれぞれ自分の数字を出します。全ノードを scrape の対象にしてください。

## OpenTelemetry

`OTEL_EXPORTER_OTLP_ENDPOINT` を設定すると、トレース・メトリクス・監査ログを OTLP/HTTP（protobuf）で OpenTelemetry Collector などに送ります。

```sh
export OTEL_EXPORTER_OTLP_ENDPOINT=http://collector:4318
export OTEL_SERVICE_NAME=pinion-prod
pinion server /mnt/disk{1...4}
```

| 環境変数 | 既定 | 意味 |
|---|---|---|
| `OTEL_EXPORTER_OTLP_ENDPOINT` | なし | 送り先の基本の URL。`/v1/traces`、`/v1/metrics`、`/v1/logs` を足して送ります |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`、`..._METRICS_ENDPOINT`、`..._LOGS_ENDPOINT` | なし | 種類ごとの完全な URL（基本の URL より優先） |
| `OTEL_EXPORTER_OTLP_HEADERS` | なし | 送るときのヘッダー（`k=v,k2=v2`。認証など） |
| `OTEL_SERVICE_NAME` | `pinion` | `service.name` |
| `OTEL_RESOURCE_ATTRIBUTES` | なし | リソースの属性（`k=v,k2=v2`） |
| `OTEL_TRACES_EXPORTER`、`OTEL_METRICS_EXPORTER`、`OTEL_LOGS_EXPORTER` | `otlp` | `none` でその種類を送りません |
| `OTEL_TRACES_SAMPLER` | `parentbased_always_on` | `always_on`、`always_off`、`traceidratio`、`parentbased_*` |
| `OTEL_TRACES_SAMPLER_ARG` | 1 | `traceidratio` の割合（0〜1） |
| `OTEL_METRIC_EXPORT_INTERVAL` | 60000 | メトリクスを送る間隔（ミリ秒） |

- トレース：S3 の操作ごとにスパンを作ります。クライアントの `traceparent`（W3C Trace Context）を引き継ぎ、ノード間の内部 RPC にも伝えます。
- メトリクス：Prometheus の `/pinion/metrics` と同じ内容を送ります。
- 監査ログ：リクエストごとに、操作、バケット、キー、アクセスキー、送信元、User-Agent、AI エージェントのセッション（`x-pinion-agent-session`）を記録します。監査ログは OTLP でだけ出します。

## ログ

- サーバーのログは標準エラー出力に出ます。起動時の表示（バナー）は標準出力です。
- 形式は既定でテキスト（`time=... level=INFO msg="..."`）です。`PINION_LOG_FORMAT=json` か、`--output json` で JSON になります。
- 量は `--log-level`（`PINION_LOG_LEVEL`）で `debug`、`info`（既定）、`warn`、`error` から選びます。
- `PINION_EVENT_LOG=1` で、バケットのイベント（オブジェクトの作成・削除など）をすべてログに出します。
- `pinion server --output json` は、起動時の表示を 1 行の JSON（`{"status":"ready","endpoint":...}`）で出します。起動を待つスクリプトに使えます。

systemd で動かすなら、ログは journald に入ります。

```ini
[Unit]
Description=Pinion object storage
After=network-online.target
Wants=network-online.target

[Service]
User=pinion
EnvironmentFile=/etc/pinion/pinion.env
ExecStart=/usr/local/bin/pinion server --no-alias --certs-dir /etc/pinion/certs /mnt/disk{1...4}
Restart=on-failure
TimeoutStopSec=30

[Install]
WantedBy=multi-user.target
```

`{1...4}` はシェルではなく Pinion が展開するので、systemd の `ExecStart` にそのまま書けます。`/etc/pinion/pinion.env` には `PINION_ROOT_USER`、`PINION_ROOT_PASSWORD`、`PINION_LOG_FORMAT=json` などを書き、権限を 600 にします。`SIGTERM` を受け取ると新しい接続を止め、処理中のリクエストを最大 10 秒待ってから終わります。

## 診断（pinion doctor）

`pinion doctor` は、つながるか、認証できるか、時刻はずれていないか、TLS の期限、保護レベル、ディスクの空きを調べ、対処法を表示します。

```sh
pinion doctor local                          # サーバーへの接続と設定を調べる
pinion doctor --data-dir /mnt/disk1          # このマシンのデータディレクトリを調べる
pinion doctor --port 9000                    # ポートが空いているかを調べる（導入前）
```

```text
✔ reachable    https://127.0.0.1:9000 answers
✔ clock        client and server clocks agree
✔ tls          TLS 1.3, certificate valid for 364 days
✔ ready        the server is ready
✔ auth         signed in as admin (3 buckets visible)
! protection   protection level 0: single drive, no redundancy: a disk failure loses data
    hint: Keep a copy elsewhere (`pinion migrate run`), enable the trash and back up the configuration (`pinion status` lists the steps).
! iam          no IAM users: every client uses the root key
    hint: Create scoped users for apps and CI (`pinion admin user add`).
```

| 項目 | 調べること |
|---|---|
| `reachable`、`ready` | `/minio/health/live` と `/minio/health/ready` に答えるか |
| `clock` | 時刻のずれ。1 分を超えると警告、15 分を超えると失敗（署名付きのリクエストが拒否されます） |
| `tls` | 証明書の残り日数。暗号化していない接続をネットワーク越しに使っていると警告 |
| `auth` | alias の鍵で署名したリクエストが通るか |
| `protection`、`iam`、`trash` | 保護レベル、IAM ユーザーの有無、ゴミ箱のないバケット（管理の権限が必要） |
| `data-dir`、`disk-space` | データディレクトリに書けて fsync できるか、空きが 10% 未満で警告、2% 未満で失敗 |
| `port` | `--port` のポートが空いているか |
| `permissions` | `credentials.json` と `config.json` がほかのユーザーから読めないか（Windows 以外） |

失敗（`✘`）が 1 つでもあると、終了コードは 1 になります。ALIAS を省くと、`~/.pinion/data` を調べます。

## 宣言的な設定（pinion diff / apply）

バケット、ポリシー、ユーザー、グループを `pinion.yaml` に書き、Git で管理できます。`pinion diff` で差分を見て、`pinion apply` で反映します。何度実行しても結果は同じです。ファイルに書いていないものは変えず、消しません。

1. `pinion.yaml` を書きます。形式は [docs/schema/pinion.schema.json](https://github.com/paps-jp/pinion/blob/main/docs/schema/pinion.schema.json)（JSON Schema）にあります。

   ```yaml
   # pinion.yaml
   version: 1

   policies:
     - name: ci-artifacts-rw
       document:
         Version: "2012-10-17"
         Statement:
           - Effect: Allow
             Action: ["s3:ListBucket"]
             Resource: ["arn:aws:s3:::ci-artifacts"]
           - Effect: Allow
             Action: ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"]
             Resource: ["arn:aws:s3:::ci-artifacts/*"]

   users:
     - accessKey: ci-runner
       secretKeyEnv: CI_RUNNER_SECRET   # 作るときだけ使う
       policies: [ci-artifacts-rw]
     - accessKey: grafana
       policies: [diagnostics]

   groups:
     - name: analysts
       members: [grafana]
       policies: [readonly]

   buckets:
     - name: ci-artifacts
       trash: 7d
       lifecycle:
         - id: expire-old-builds
           prefix: builds/
           expireDays: 30
         - id: abort-stale-uploads
           abortUploadsDays: 2
     - name: backups
       lock: governance:30d
       trash: 14d
     - name: www
       policy: public-read
       cors:
         - origins: ["https://example.com"]
           methods: [GET, HEAD]
           maxAge: 3600
   ```

   バケットには `notifications` も書けます。サーバーに設定した通知先へイベントを送るルールです（`target`、`put` や `delete` などの `events`、必要なら `id`、`prefix`、`suffix`。[イベント通知とフック](/events/)を見てください）。書いた一覧で、そのバケットのルールをすべて置き換えます。

2. 差分を見ます（何も変えません）。

   ```sh
   export CI_RUNNER_SECRET='a-long-secret-for-ci'
   pinion diff -f pinion.yaml local
   ```

   ```text
   + policy        ci-artifacts-rw          create policy
   + user          ci-runner                create user with policies ci-artifacts-rw
   + user          grafana                  create user with policies diagnostics
   + group         analysts                 create group
   + bucket        ci-artifacts             create bucket
   ~ versioning    ci-artifacts             unversioned -> Enabled
   ~ lifecycle     ci-artifacts             set 4 lifecycle rules
   + bucket        backups                  create bucket with Object Lock
   ~ lock          backups                  none -> governance:30d
   ~ versioning    backups                  unversioned -> Enabled
   ~ lifecycle     backups                  set 2 lifecycle rules
   + bucket        www                      create bucket
   ~ cors          www                      set 1 CORS rules
   ~ bucket-policy www                      set bucket policy

   14 change(s) planned; run `pinion apply` to apply them.
   ```

3. 反映します。`secretKeyEnv` のないユーザーは、シークレットを作って一度だけ表示します。

   ```sh
   pinion apply -f pinion.yaml local
   ```

   ```text
   + user          grafana                  create user with policies diagnostics
       generated secret key: WI9KsVOgrxjOYDfY6vZFO3lgIoQE2YoIL6dvrQsx   (shown once; store it now)
   ...
   14 change(s) applied.
   ```

4. もう一度 `pinion diff` を実行すると、`0 change(s) planned.` になります。

- 記号の意味は `+` が作成、`~` が変更、`-` が削除です。
- `pinion apply --plan` は `pinion diff` と同じです。CI では `pinion diff` で差分を確認してから `apply` するのが安全です。
- `trash` を付けると、バージョニングを有効にし、ゴミ箱のライフサイクルのルールを足します（上の例の「4 rules」は、ゴミ箱の 2 つと書いた 2 つです）。
- `lock` は Object Lock を有効にしてバケットを作ります。Object Lock はあとから止められません。
- バケットの `policy` は `private`（ポリシーを消す）、`public-read`、またはポリシーの文書です。`publicRead: [prefix/]` で一部だけ公開できます。
- `quota: 500GiB` でバケットの[容量の上限](#バケットの容量の上限クォータ)を設定し、`quota: none` でなくします。書かなければ、今の上限をそのまま残します。
- ユーザーのシークレットは、作るときだけ設定します。あとで `secretKeyEnv` の値を変えても、既存のユーザーは変わりません。
- 知らない項目があるとエラーになり、何も変えません。JSON のファイルも使えます。YAML のアンカーや複数の文書は使えません。

## リバースプロキシの後ろで動かす

nginx や HAProxy などの後ろに置くときは、次の点を守ってください。署名（SigV4）は、ホスト名・パス・ヘッダーを含めて計算するため、途中で書き換えると `SignatureDoesNotMatch` になります。

- `Host` ヘッダーをそのまま渡します（ポートも含めて）。
- パスを書き換えません。サブパス（`https://example.com/s3/` など）での公開はできません。
- 既定はパス形式（`https://s3.example.com/bucket/key`）です。仮想ホスト形式（`https://bucket.s3.example.com/key`）を使うなら、`--domain s3.example.com`（`PINION_DOMAIN`）を設定し、ワイルドカードの DNS と証明書を用意します。
- 大きなアップロードのために、本文の大きさの上限とバッファリングを外します。
- Web Console は別のポート（既定 9001）です。公開するなら別のサーバー名で転送します。
- 複数ノードの内部通信（ノード間の RPC）はプロキシを通さず、ノード同士で直接つなぎます。
- `aws:SourceIp` の条件は、プロキシの IP アドレスで判定されます（`X-Forwarded-For` は読みません）。
- OpenID Connect を使うなら、`PINION_IDENTITY_OPENID_REDIRECT_URI` を公開している URL に合わせます。

nginx の例です。

```text
server {
    listen 443 ssl;
    server_name s3.example.com;
    ssl_certificate     /etc/nginx/tls/s3.example.com.crt;
    ssl_certificate_key /etc/nginx/tls/s3.example.com.key;

    client_max_body_size 0;          # アップロードの大きさを制限しない
    proxy_request_buffering off;     # 本文をためずに流す
    proxy_buffering off;

    location / {
        proxy_set_header Host $http_host;
        proxy_http_version 1.1;
        proxy_pass http://127.0.0.1:9000;
    }
}
```

## バックアップ

Pinion の状態は、次のものからできています。それぞれ別の方法で守ります。

| 守るもの | 方法 |
|---|---|
| オブジェクトのデータ | 別の拠点の S3 へ複製する（`pinion replicate add`、[レプリケーション](/replication/)）、または `pinion migrate run` / `sync` で別のサーバーへ写す。消された・上書きされたデータはゴミ箱と Object Lock で守ります |
| IAM とバケットの設定 | `pinion admin backup-config ALIAS --out FILE --passphrase-env VAR` を定期的に実行します（[ユーザーと権限](/iam/)） |
| root の鍵 | `PINION_ROOT_USER` と `PINION_ROOT_PASSWORD`、または `credentials.json`。IAM のデータを読むのに必要です |
| KMS のマスター鍵 | `PINION_KMS_SECRET_KEY`。失うと、暗号化したオブジェクトを読めなくなります |
| クラスタのディレクトリ | `pinion cluster init` をしたノードの `~/.pinion/cluster`（特に `ca.key`） |
| 宣言的な設定 | `pinion.yaml` を Git で管理します |

> [!WARNING]
> ドライブのディレクトリを、動いているまま `cp` や `rsync` で写さないでください。書き込みの途中の状態が写ると、正しく戻せない場合があります。データの写しは S3 API 経由（レプリケーションや `pinion migrate`）で取ります。

## アップグレード

1. [リリースノート](https://github.com/paps-jp/pinion/releases) を読み、ディスク上の形式が変わるかを確かめます。
2. 設定のバックアップを取ります。

   ```sh
   pinion admin backup-config local --out before-upgrade.json --passphrase-env BACKUP_PASS
   ```

3. サーバーを止めます。複数ノードなら全ノードを止めます。
4. バイナリ（またはコンテナのイメージ）を新しい版に入れ替えます。
5. 起動し、`pinion version` と `pinion admin info local` で版と状態を確かめます。
6. `pinion doctor local` と `pinion verify local` で問題がないことを確かめます。

- ディスク上の形式には版があります。新しい Pinion は古い形式を読めます。古い Pinion は、新しい版で書かれたドライブを開くのを拒みます（「written by a newer Pinion ... upgrade Pinion」）。
- 形式が上がるとき（1 ドライブ構成の v2 から v3 など）は、一度だけ変換し、元には戻りません。古い版に戻すつもりがあるなら、上げる前にデータの写しを取ってください。
- v1.0.0-rc.13 からは、erasure set に書く新しいオブジェクトはブロックのハッシュが CRC-32C になり、`meta.json` が v4 になります。v1.0.0-rc.12 以前の版はこれを読めません。古い版に戻す可能性があるうちは、`PINION_BITROT_HASH=sha256` を設定してください。
- v1.0.0-rc.13 からは、Linux の 1 ドライブ構成では、サーバーがメタログ（`PINION_META_LOG`、既定でオン）を使って動いている間、`format.json` の形式が v4 になり、古い版は開くのを拒みます。止めたときに最後のチェックポイントが終われば v3 に戻ります。止めるときにチェックポイントを待つのは 5 秒までなので、忙しいボリュームでは、異常終了したときと同じく v4 のまま残ることがあります。古い版に戻す前に `format.json` を確かめ、4 のままなら、v1.0.0-rc.13 以降を `PINION_META_LOG=off` で一度起動して止めてください。このときログを再生し、同期を待って v3 にします。
- 1 ドライブ構成は、`PINION_PACK=on` で最初に起動したときにも形式が v5 になり、元には戻りません（版を変えなくても）。古い版を使う可能性があるなら、写しで試してください。
- 複数ノードでは、全ノードを同じ版にそろえます。ノードを 1 台ずつ入れ替える手順（ローリングアップグレード）は、今の版では手順として示していません。
- v1.0.0-rc.14 からは、分散構成でもプールを足したり撤去したりできます（[分散構成にノードを足す](/distributed/#分散構成にノードを足す)）。そのとき `pools.json` に、プールごとのドライブ、追加中の状態（`adding`）、ロックを受け持つノードを書きます。v1.0.0-rc.13 以前の版はこれを知らないので、プールを足すか撤去したあとは、全ノードを v1.0.0-rc.14 以降で動かしてください。
- v1.0.0-rc.18 からは、最初のプール以外の erasure set の鍵のロックの名前が変わり、どのノードでも同じ名前になります（以前はノードごとの番号で、撤去や作り直しのあとにノードによって違うことがありました）。複数のプールがあるクラスタでは、同じ鍵への同時の書き込みを防げるのは、同じ版のノードどうしだけです。書き込みを止めるか、全ノードをまとめて更新してください。

## バケットの容量の上限（クォータ）

クォータは、バケットの大きさの上限です。超える書き込みは `BucketQuotaExceeded`（HTTP 400）で拒否され、何も保存されません。

```sh
pinion quota set local/uploads --size 500GiB   # 設定・変更
pinion quota info local/uploads                # 上限・使用量・オブジェクト数
pinion quota clear local/uploads               # 上限をなくす
```

- **数え方**：各オブジェクトの最新版の大きさの合計です（`pinion quota info` に出る値）。古いバージョンとゴミ箱の中身は数えません。マルチパートアップロードも、完了するまでは数えません。
- **確かめるタイミング**：PutObject・POST でのアップロード・CopyObject は、新しいオブジェクトの大きさで確かめます。UploadPart と UploadPartCopy はパートごとに、CompleteMultipartUpload はオブジェクト全体で確かめます。上書きも大きさをそのまま足して数えるので、上限に近いバケットでは、同じ大きさのオブジェクトへの置き換えも拒否されることがあります。
- **大きさの書き方**：KB・MB・GB・TB は 1000 の累乗、KiB・MiB・GiB・TiB は 1024 の累乗です。
- **ほかの設定方法**：[Console](/console/) のバケットのページで確認・設定できます。[pinion.yaml](#宣言的な設定-pinion-diff-apply) では `quota: 500GiB`（なくすときは `none`）と書きます。管理 API では `GET`・`PUT`・`DELETE /pinion/admin/v1/buckets/BUCKET/quota` です。権限は `admin:GetBucketQuota` と `admin:SetBucketQuota` です。
- MinIO で設定したクォータは、取り込みや引き継ぎではまだ移りません。`pinion quota set` で設定し直してください。

## 容量とディスクの空き

- Pinion は空き容量を前もって確保したり、残りが少なくなったときに書き込みを止めたりしません。ディスクがいっぱいになると、その書き込みはエラーで失敗し、途中までのデータは保存しません。
- `pinion_drive_free_bytes` を監視し、早めに警告を出してください。`pinion doctor --data-dir` は空きが 10% 未満で警告、2% 未満で失敗にします。
- ゴミ箱やバージョニングが有効なバケットでは、削除しても保持期間が過ぎるまで容量は減りません。ライフサイクルのルールで古いバージョンを消します（[データを守る](/data-protection/)）。
- 複数ドライブの構成で使える容量の計算は、[分散構成](/distributed/) の「容量の目安」を見てください。

## サーバーのフラグ

`pinion server [flags] [DIR...]` のすべてのフラグです。フラグは引数の前後どちらに書いてもかまいません。

| フラグ | 環境変数 | 既定 | 意味 |
|---|---|---|---|
| `DIR...`（引数） | `PINION_VOLUMES`、`MINIO_VOLUMES` | `~/.pinion/data` | データディレクトリ、またはドライブやノードの一覧（`{1...N}` が使えます） |
| `--address`、`-a` | `PINION_ADDRESS`、`MINIO_ADDRESS` | `:9000` | S3 API の待ち受け先 |
| `--console-address` | `PINION_CONSOLE_ADDRESS`、`MINIO_CONSOLE_ADDRESS` | `:9001` | Web Console の待ち受け先。`off` で無効。既定のポートが使用中なら警告して Console なしで起動します |
| `--certs-dir`、`-S` | `PINION_CERTS_DIR`、`MINIO_CERTS_DIR` | なし（`~/.pinion/certs` があれば使います） | `public.crt`、`private.key`、`CAs/` のあるディレクトリ |
| `--tls` | なし | オフ | 開発用の自己署名証明書を作って HTTPS にします |
| `--domain` | `PINION_DOMAIN`、`MINIO_DOMAIN` | なし | 仮想ホスト形式のドメイン（カンマ区切りで複数） |
| `--region` | `PINION_REGION`、`MINIO_REGION`、`MINIO_SITE_REGION` | `us-east-1` | リージョン名 |
| `--log-level` | `PINION_LOG_LEVEL` | `info` | `debug`、`info`、`warn`、`error` |
| `--trash-default` | `PINION_TRASH_DEFAULT` | なし | 新しく作るバケットすべてでゴミ箱を有効にします（例：`7d`） |
| `--plugins-dir` | `PINION_PLUGINS_DIR` | なし | WASM・gRPC プラグインのディレクトリ（[プラグイン](/plugins/)） |
| `--cluster-dir` | `PINION_CLUSTER_DIR` | `~/.pinion/cluster` | `pinion cluster init/join` で作ったディレクトリ |
| `--minio-takeover` | `PINION_MINIO_TAKEOVER` | なし | 止めた MinIO のドライブをその場で引き継ぎます（[MinIO からの移行](/migration/)） |
| `--dev` | `PINION_DEV=1` | オフ | 開発モード。データは一時的、鍵は `pinionadmin`、fsync なし、障害の注入を許可 |
| `--buckets` | `PINION_BUCKETS` | なし | 起動時に作るバケット（カンマ区切り） |
| `--seed` | `PINION_SEED` | なし | 起動時に読み込むディレクトリ（`DIR/<バケット>/<キー>`） |
| `--no-alias` | なし | オフ | 接続先の別名 `local` を登録しません。サービスとして動かすときに付けます |

すべてのコマンドで使えるフラグに、`--output json`（結果を 1 行ずつの JSON で出す）と `--insecure`（TLS の検証を止める。開発だけ）があります。

## 主な環境変数

| 環境変数 | 既定 | 意味 |
|---|---|---|
| `PINION_ROOT_USER`、`PINION_ROOT_PASSWORD` | 自動生成 | root の鍵（3 文字以上、8 文字以上） |
| `PINION_ROOT_PASSWORD_OLD` | なし | root のパスワードを変えたあと、一度だけ古いものを渡します |
| `PINION_CONFIG_DIR` | `~/.pinion` | 認証情報、alias、証明書を置くディレクトリ |
| `PINION_TLS_CERT`、`PINION_TLS_KEY` | なし | 証明書と秘密鍵のファイル（`--certs-dir` より優先） |
| `PINION_BROWSER` | なし | `off` で Web Console を無効にします |
| `PINION_STORAGE_CLASS_STANDARD` | set の大きさで決まる | パリティ `EC:N`（[分散構成](/distributed/)） |
| `PINION_HEAL_INTERVAL` | `24h` | 定期的な全体の修復の間隔。`0` で止めます |
| `PINION_KMS_SECRET_KEY` | なし | SSE のマスター鍵（`名前:32 バイトの base64`）。全ノードで同じ値（[暗号化](/encryption/)） |
| `PINION_FSYNC` | 開発モード以外はオン | `1` / `0` で fsync を強制的にオン・オフします |
| `PINION_INLINE_MAX` | 128 KiB ÷ set のドライブ数（4〜32 KiB） | データのファイルではなく `meta.json` の中に置くオブジェクトの上限（`16KiB` などの大きさ、`1MiB` まで）。`0` ですべてデータのファイルに置きます |
| `PINION_BITROT_HASH` | `crc32c` | erasure セットで新しく書く断片ファイルの、ブロックごとのハッシュ。`sha256` にすると、CRC-32C より前の版でも読めます（全ノードを新しい版にするまで、すべてのノードで指定します）。今あるオブジェクトのハッシュは変わりません |
| `PINION_META_LOG` | オン | 1 ドライブ・Linux・fsync ありのとき、索引の WAL に新しい `meta.json` を書き、書き込みごとの fsync を同時の書き込みでまとめた 1 回にします。`off` で `meta.json` ごとに fsync します。オンの間、ドライブの形式は v4 です（きれいに止めると v3 に戻ります） |
| `PINION_PACK` | オフ | 1 ドライブのとき、`on` で新しい小さなキー（すべてのバージョンがインライン）のメタデータを、キーごとのディレクトリと `meta.json` ではなく索引のログに書きます。書き込みでファイルを作りません。`on` で最初に起動したときにドライブの形式が v5 になり、元には戻りません（古い版は開けなくなります）。今あるキーは書き換えません |
| `PINION_SCANNER_INTERVAL` | `1h` | ライフサイクルの走査の間隔 |
| `PINION_REPLICATION_WORKERS` | `16` | レプリケーションの送り先ごとの送信の並列数（1〜256）。同じキーのバージョンは必ず同じ送り手を通ります |
| `PINION_REPLICATION_QUEUE_LIMIT` | `1000000` | 送り先ごとに待ち行列へ置く件数の上限。超えた分は `PENDING` のまま残り、`pinion replicate resync` で送ります |
| `PINION_SERVER_NAME` | ホスト名 | 「トポロジー」ページと、サーバー間のバックアップの相手に示す、このサーバーの名前（63 文字まで）。コンテナではホスト名がコンテナの ID になるので、これを設定するか、コンテナを `--hostname` 付きで起動します |
| `PINION_SERVER_URL` | 待ち受けアドレス | ほかのマシンからこのサーバーに接続する S3 のエンドポイント（`http://HOST[:PORT]` か `https://HOST[:PORT]`）。「トポロジー」ページに表示します。コンテナやリバースプロキシの後ろで使います。表示に使うだけで、サーバーの動作は変わりません |
| `PINION_LAN_DISCOVERY` | `on` | `off` にすると、ネットワークにいるサーバーを探す Pinion に答えなくなります（UDP 9079）。ほかのサーバーの「トポロジー」ページに、このサーバーが出なくなります。答える内容は、名前、版、S3 の API と管理画面のポート、台数で、秘密は含みません。受け取りコードには、有効なあいだ答えます |
| `PINION_PROMETHEUS_TOKEN`、`PINION_PROMETHEUS_AUTH_TYPE` | なし | メトリクスの認証 |
| `PINION_LOG_FORMAT` | テキスト | `json` で JSON のログ |
| `PINION_IDENTITY_OPENID_*` | なし | OpenID Connect（[ユーザーと権限](/iam/)） |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | なし | OpenTelemetry の送り先 |
| `PINION_CHAOS` | なし | `1` で障害の注入を許可します。本番では設定しません |
| `PINION_JOIN` | なし | `pinion cluster add` のトークン。クラスタのディレクトリがなければ、`pinion server` が先に新しいプールのノードとして参加します（コンテナ向け。[分散構成にノードを足す](/distributed/#分散構成にノードを足す)） |
| `PINION_JOIN_DRIVES`、`PINION_ADVERTISE` | 今のノードと同じパス、送信元のアドレス | `pinion join` と `PINION_JOIN` で参加するときのドライブと、このノードの URL（`https://HOST:PORT`） |

全部の一覧は [環境変数のリファレンス](/reference/environment/) にあります。MinIO の名前（`MINIO_*`）も多くがそのまま使えます。

## トラブルシューティング

| 症状 | 原因と対処 |
|---|---|
| `SignatureDoesNotMatch` | シークレットキーの誤り、またはプロキシが `Host` やパスを書き換えています。パス形式を使うか、`PINION_DOMAIN` を設定します |
| `RequestTimeTooSkewed` | クライアントとサーバーの時刻が 15 分以上ずれています。両方で NTP を有効にします |
| メトリクスが `403` | 署名がないか、`admin:Prometheus` がありません。`PINION_PROMETHEUS_TOKEN` を使うか、ポリシーを付けます |
| 起動時に `the web console is disabled: its port is in use` | 9001 番ポートが使われています。`--console-address` で別のポートを指定します |
| 起動時に `no public.crt/private.key in DIR` | `--certs-dir` のディレクトリにファイルがないか、名前が違います |
| ログに `the TLS certificate expires soon` | 証明書の期限まで 30 日を切っています。更新して再起動します |
| `listen on :9000: ... address already in use` | 別のプロセスがポートを使っています。`--address` を変えるか、そのプロセスを止めます |
| `/minio/health/ready` が `503` のまま | 起動中で、ほかのノードやドライブを待っています。ログの `waiting for the other nodes` を確かめます（[分散構成](/distributed/)） |

エラーコードの一覧は [エラーコード](/reference/errors/) にあります。

## 関連

- [インストール](/install/)
- [ユーザーと権限](/iam/)
- [分散構成](/distributed/)
- [データを守る](/data-protection/)、[レプリケーション](/replication/)、[暗号化](/encryption/)
- [CLI リファレンス](/reference/cli/)、[環境変数](/reference/environment/)、[エラーコード](/reference/errors/)
