---
title: 互換性
description: Pinion が対応している S3 API、MinIO との互換性（環境変数・起動の書き方・URL）、ceph/s3-tests の結果、知っておくべき動きの違いと、テストしているクライアントをまとめます。
---

Pinion は Amazon S3 の API を話し、MinIO の環境変数・起動の書き方・ヘルスチェック URL・メトリクスのパスをそのまま受け付けます。そのため、S3 や MinIO 向けに書いたアプリ・SDK・監視の設定を、ほとんど変えずに使えます。このページでは、対応している操作と対応していない操作、MinIO との対応表、互換性テスト（ceph/s3-tests）の結果と再現のしかた、そして移行の前に知っておくべき動きの違いを説明します。

## 対応している S3 API

| 分類 | 操作 |
|---|---|
| バケット | ListBuckets、CreateBucket、HeadBucket、DeleteBucket、GetBucketLocation、Get・PutBucketVersioning（有効・一時停止）、Get・Put・DeleteBucketTagging、GetBucketAcl |
| オブジェクト | PutObject、POST Object（HTML フォームからのアップロード。ポリシーの署名は SigV4 と V2）、GetObject（Range 指定、条件付き取得、`response-*` パラメーター、partNumber 指定）、HeadObject、DeleteObject、DeleteObjects、CopyObject（メタデータとタグの COPY / REPLACE 指定）、Get・Put・DeleteObjectTagging、GetObjectAcl |
| 一覧 | ListObjects（V1）、ListObjectsV2（prefix、delimiter、継続トークン、`encoding-type=url`）、ListObjectVersions（全バージョンと削除マーカー、ページ分割） |
| バージョニング | PUT ごとに新しいバージョンを作成。`versionId` を指定した GET・HEAD・DELETE・CopyObject・タグ操作。削除マーカーの作成と削除 |
| マルチパート | CreateMultipartUpload、UploadPart、UploadPartCopy、CompleteMultipartUpload、AbortMultipartUpload、ListParts、ListMultipartUploads |
| 認証 | SigV4 のヘッダー方式、署名付き URL（Presigned URL）、aws-chunked 形式の分割転送（`STREAMING-AWS4-HMAC-SHA256-PAYLOAD` とその `-TRAILER` 版、`STREAMING-UNSIGNED-PAYLOAD-TRAILER`）、一時的な認証情報（`X-Amz-Security-Token`） |
| STS | AssumeRole、AssumeRoleWithWebIdentity（OpenID Connect） |
| 認可 | IAM ポリシーとバケットポリシー（操作ごとの権限名 `s3:GetObject` などで判定）、Get・Put・DeleteBucketPolicy、GetBucketPolicyStatus |
| Object Lock | CreateBucket（`x-amz-bucket-object-lock-enabled`）、Get・PutObjectLockConfiguration、Get・PutObjectRetention、Get・PutObjectLegalHold、GOVERNANCE と COMPLIANCE、解除の権限（`s3:BypassGovernanceRetention`） |
| サーバー側の暗号化 | SSE-S3、SSE-KMS、SSE-C（Put・Get・Head・Copy・Multipart・範囲指定）、Get・Put・DeleteBucketEncryption |
| レプリケーション | Get・Put・DeleteBucketReplication（外部の S3 への一方向・非同期）、`x-amz-replication-status` |
| ライフサイクル | Get・Put・DeleteBucketLifecycleConfiguration（Expiration、NoncurrentVersionExpiration、AbortIncompleteMultipartUpload、Prefix・タグ・サイズでの絞り込み） |
| CORS | Get・Put・DeleteBucketCors、ルールに沿った事前確認（preflight）と応答ヘッダー |
| 通知 | Get・PutBucketNotificationConfiguration（Queue・Topic・CloudFunction の各形式、prefix・suffix の絞り込み） |
| データの整合性 | Content-MD5、`x-amz-content-sha256`、チェックサム（CRC32、CRC32C、CRC64NVME、SHA1、SHA256）。ヘッダーでも末尾（トレーラー）でも受け付けます。クライアントが付けないときは、S3 と同じく CRC64NVME を自動で計算します |
| 条件付き書き込み | `If-None-Match: *`、`If-Match` |
| アドレスの形式 | パス形式（path-style）。仮想ホスト形式（`bucket.domain`）は `PINION_DOMAIN` を設定したときに使えます |

## 対応していない操作

対応していない操作には、理由と代わりの方法を書いた `NotImplemented` エラーを返します。

| 項目 | 状態 | 代わりの方法 |
|---|---|---|
| ACL の設定（PutBucketAcl、PutObjectAcl、`private` 以外の canned ACL） | 対応しない方針 | バケットポリシーと IAM ポリシーで制御します。GetBucketAcl・GetObjectAcl は所有者だけの ACL を返します |
| Signature Version 2 | 対応しない方針（POST Object のポリシーの署名だけは受け付けます） | SigV4 を使います |
| バケットのアクセスログ（PutBucketLogging） | 対応しない方針 | 監査ログを OpenTelemetry（OTLP）で出します |
| ストレージクラスの移行（ライフサイクルの Transition） | `COLD` だけ | 同じ構成の中の cold のプール（HDD）へ移します。ほかのクラスと `NoncurrentVersionTransition` はエラーになります。[SSD と HDD を組み合わせる](/distributed/#ssd-と-hdd-を組み合わせる)を見てください |
| 静的 Web サイトの設定（PutBucketWebsite） | 未対応 | |
| GetObjectAttributes、BitTorrent | 未対応 | HeadObject を使います |
| MFA Delete | 未対応 | Object Lock を使います |
| MinIO の管理 API（`mc admin`） | 未対応 | `pinion admin` と、Pinion の管理 API（`/pinion/admin/v1`）を使います |

## MinIO との互換性

### 環境変数

`PINION_*` が正式な名前です。MinIO の名前も同じ意味で受け付けます。

| MinIO の名前 | Pinion の名前 | 補足 |
|---|---|---|
| `MINIO_ROOT_USER` / `MINIO_ROOT_PASSWORD` | `PINION_ROOT_USER` / `PINION_ROOT_PASSWORD` | 古い `MINIO_ACCESS_KEY` / `MINIO_SECRET_KEY` も受け付けます |
| `MINIO_ROOT_PASSWORD_OLD` | `PINION_ROOT_PASSWORD_OLD` | root のパスワードを変えたあと、一度だけ古い値を渡します |
| `MINIO_VOLUMES` | `PINION_VOLUMES` | `{1...N}` の省略記法も同じです |
| `MINIO_ADDRESS` | `PINION_ADDRESS` | 既定は `:9000` |
| `MINIO_CONSOLE_ADDRESS` | `PINION_CONSOLE_ADDRESS` | 既定は `:9001`。`off` で無効 |
| `MINIO_BROWSER` | `PINION_BROWSER` | `off` で Web Console を無効にします |
| `MINIO_REGION`、`MINIO_SITE_REGION` | `PINION_REGION` | 既定は `us-east-1` |
| `MINIO_DOMAIN` | `PINION_DOMAIN` | 仮想ホスト形式のドメイン |
| `MINIO_CERTS_DIR` | `PINION_CERTS_DIR` | `public.crt`・`private.key`・`CAs/` の配置も同じです |
| `MINIO_STORAGE_CLASS_STANDARD` | `PINION_STORAGE_CLASS_STANDARD` | パリティ数 `EC:N` |
| `MINIO_KMS_SECRET_KEY` | `PINION_KMS_SECRET_KEY` | `名前:32 バイトの base64` の形式も同じです |
| `MINIO_PROMETHEUS_AUTH_TYPE` | `PINION_PROMETHEUS_AUTH_TYPE` | `public` で認証なし |
| `MINIO_NOTIFY_WEBHOOK_*` | `PINION_NOTIFY_WEBHOOK_*` | `ENABLE`、`ENDPOINT`、`AUTH_TOKEN` |
| `MINIO_NOTIFY_KAFKA_*` | `PINION_NOTIFY_KAFKA_*` | `ENABLE`、`BROKERS`、`TOPIC`、`SASL`、`SASL_USERNAME`、`SASL_PASSWORD`、`SASL_MECHANISM`、`TLS`、`TLS_SKIP_VERIFY` |
| `MINIO_NOTIFY_NATS_*` | `PINION_NOTIFY_NATS_*` | `ENABLE`、`ADDRESS`、`SUBJECT`、`USERNAME`、`PASSWORD`、`TOKEN`、`TLS`、`TLS_SKIP_VERIFY`、`JETSTREAM` |
| `MINIO_NOTIFY_ELASTICSEARCH_*` | `PINION_NOTIFY_ELASTICSEARCH_*` | `ENABLE`、`URL`、`INDEX`、`FORMAT`、`USERNAME`、`PASSWORD`（OpenSearch にも使えます） |
| `MINIO_NOTIFY_REDIS_*` | `PINION_NOTIFY_REDIS_*` | `ENABLE`、`ADDRESS`、`KEY`、`FORMAT`、`USER`、`PASSWORD` |
| `MINIO_NOTIFY_POSTGRES_*` | `PINION_NOTIFY_POSTGRES_*` | `ENABLE`、`CONNECTION_STRING`、`TABLE`、`FORMAT` |
| `MINIO_NOTIFY_MQTT_*` | `PINION_NOTIFY_MQTT_*` | `ENABLE`、`BROKER`、`TOPIC`、`QOS`、`USERNAME`、`PASSWORD`、`KEEP_ALIVE_INTERVAL` |
| `MINIO_NOTIFY_AMQP_*` | `PINION_NOTIFY_AMQP_*` | `ENABLE`、`URL`、`EXCHANGE`、`EXCHANGE_TYPE`、`ROUTING_KEY`、`MANDATORY`、`DURABLE`、`AUTO_DELETED`、`INTERNAL`、`NO_WAIT`、`DELIVERY_MODE`、`PUBLISHER_CONFIRMS` |
| `MINIO_IDENTITY_OPENID_*` | `PINION_IDENTITY_OPENID_*` | `CONFIG_URL`、`CLIENT_ID`、`CLIENT_SECRET`、`CLAIM_NAME`、`ROLE_POLICY`、`SCOPES`、`REDIRECT_URI` |
| `MC_HOST_<別名>` | `PINION_HOST_<別名>` | CLI の接続先。`http(s)://ACCESS_KEY:SECRET_KEY@host:port` の形式 |

すべての環境変数は[環境変数リファレンス](/reference/environment/)にあります。

### 起動の書き方

| MinIO | Pinion | 補足 |
|---|---|---|
| `minio server /data` | `pinion server /data` | Docker イメージも `docker run ... server /data` の形で動きます |
| `minio server /data --console-address :9001` | そのまま動きます | |
| `minio server /data{1...4}` | そのまま動きます | Reed–Solomon のイレイジャーコーディングで保存します |
| `minio server http://node{1...4}/data{1...4}` | そのまま動きます | 全ノードに同じ一覧を同じ順番で渡します |
| `--certs-dir`、`-S` | そのまま動きます | |

### ヘルスチェックとメトリクス

| 用途 | MinIO と同じパス | Pinion のパス |
|---|---|---|
| 生きているか | `/minio/health/live` | `/pinion/health/live` |
| 受け付けられるか | `/minio/health/ready` | `/pinion/health/ready` |
| クラスタ | `/minio/health/cluster`、`/minio/health/cluster/read` | |
| Prometheus のメトリクス | `/minio/v2/metrics/cluster`、`/minio/v2/metrics/node`、`/minio/v2/metrics/bucket` | `/pinion/metrics` |

メトリクスは、主なダッシュボード向けに MinIO と同じ名前（`minio_s3_requests_total` など）でも出します。認証は既定で SigV4（root か `admin:Prometheus` の権限）です。`PINION_PROMETHEUS_TOKEN` で Bearer トークン、`PINION_PROMETHEUS_AUTH_TYPE=public` で認証なしにできます。

### そのほかの対応

- **組み込みポリシー**：`readwrite`、`readonly`、`writeonly`、`consoleAdmin`、`diagnostics` は MinIO と同じ名前です。
- **ARN**：通知とレプリケーションの ARN は `arn:pinion:...` ですが、MinIO の `arn:minio:sqs::...`・`arn:minio:replication::...` も受け付けます。
- **通知の形式**：S3 と同じ `Records[]` の形で、MinIO と同じく先頭に `EventName` と `Key` も付けます。
- **CLI**：`pinion` の CLI は `MC_HOST_<別名>` を読みます。`mb`・`ls`・`cp`・`rm` などの書き方は mc に近い形です。

## 動きの違い

MinIO から移るときに知っておくべき違いです。

- **ディスク上の形式**：Pinion のディスク上の形式は、MinIO の `xl.meta` とは違います。MinIO のドライブを Pinion のデータディレクトリとしてそのまま使うことはできません。代わりに、止めた MinIO のドライブを `pinion migrate import` で取り込むか、`pinion server --minio-takeover` でその場で引き継げます（[MinIO からの移行](/migration/)）。読める MinIO の形式は、`xl-single` と `xl` の xl.meta 1.3 です。
- **ACL**：`private` 以外の ACL は付けられません。AWS も新しいバケットでは ACL を無効にしています（Object Ownership の既定値）。公開や共有はバケットポリシーで行います。
- **Signature Version 2**：使えません。2019 年以降の AWS でも使えない方式です。POST Object のポリシーの署名だけは、フォームを作る既存のライブラリのために V2 も受け付けます。
- **Transition**：ライフサイクルの Transition は、キーをすべての版ごと `COLD`（同じ構成の中の cold のプール、HDD など）へ移します。移したキーは GET と HEAD で `x-amz-storage-class: COLD` を返します。ほかのストレージクラス、クラウドへの移行、`NoncurrentVersionTransition` には対応していません。
- **`mc admin`**：MinIO の管理 API には対応していません。ユーザー・ポリシー・修復などの管理は `pinion admin` で行います（`mc` の S3 操作は、minio-go でテストしているので動くはずですが、CI では確かめていません）。
- **プール**：プールの追加（`minio server /data{1...4} /data{5...8}` の形）と撤去（`pinion admin pool decommission`）は、1 台のサーバーで使えます。プール間の容量をならす機能はなく、分散構成にはまだ 2 つ目のプールを足せません（[分散構成](/distributed/#プールで容量を増やす)）。
- **レプリケーション**：一方向・非同期のバケットレプリケーションだけです。MinIO のサイトレプリケーションと双方向のレプリケーションはありません。
- **STS と認証**：AssumeRole と AssumeRoleWithWebIdentity に対応しています。LDAP と AssumeRoleWithClientGrants には対応していません。
- **Web Console**：同じ `:9001` で開きますが、画面は MinIO とは別物です。
- **MinIO だけの機能**：ILM の階層、KMS の外部サーバー（KES）などの設定は読みません。バケットのクォータには対応しています（`pinion quota`、[運用](/operations/#バケットの容量の上限-クォータ)）が、MinIO で設定したクォータはまだ引き継ぎません。外部の KMS は `kms/v1` のプラグインでつなぎます。

## ceph/s3-tests の結果

S3 互換性は、Ceph プロジェクトの [s3-tests](https://github.com/ceph/s3-tests)（`s3tests/functional/test_s3.py`）で測っています。

### 結果（v1.0.0-rc.1、2026-11-29）

| 項目 | 件数 |
|---|---|
| 対象のテスト | 593（ほかに 2 件はスキップ、243 件は対象外のマーカー） |
| **通過** | **423（71.3%）** |
| 失敗 | 170 |
| 対応しない方針の機能（ACL・Signature V2・アクセスログ）を除いた通過率 | **80.9%**（423 / 523） |

次のテストは対象から外しています。

- AWS 自身が通らないテスト（`fails_on_aws`）。
- Pinion が対応していない機能のテスト：ライフサイクルの期限切れの即時実行（`lifecycle_expiration`）と Transition（`lifecycle_transition`）、クラウドへの移行（`cloud_transition`）、RGW 固有の SSE-S3（`sse_s3_rgw`）。

### 通らないテストの内訳

| 分類 | 件数 | 内容 |
|---|---|---|
| ACL | 63 | `PutBucketAcl`・`PutObjectAcl`、canned ACL、所有者の表示名 |
| SSE・KMS | 37 | 多くはバケットポリシーと ACL を組み合わせたもの、SSE-KMS の鍵 ID を省いたときの扱い、読み出し時の SSE ヘッダーの検査の違い |
| バケットポリシーの条件 | 23 | ACL に関する条件キー（`s3:x-amz-acl`、`s3:x-amz-grant-*`）、`NotPrincipal`、一部の演算子 |
| その他 | 14 | 非 ASCII のメタデータの符号化、`encoding-type` の細部、`BucketAlreadyOwnedByYou` と `BucketAlreadyExists` の使い分け（AWS のリージョンで異なる）など |
| バージョニング・マルチパート・ライフサイクル | 11 | ACL・アクセスログを前提にしたものと、エラーコードの違い |
| チェックサム | 9 | 合成チェックサムの一部の形式 |
| Signature V2・アクセスログ | 7 | 対応しない方針 |
| POST Object | 6 | 匿名のアップロード（バケットの ACL で書き込みを許す前提のもの） |

対応しない方針の理由は、次のとおりです。

| 項目 | 理由と代わりの方法 |
|---|---|
| ACL（`private` 以外の付与、所有者の表示名） | AWS も新しいバケットでは ACL を無効にしています。アクセスの制御はバケットポリシーと IAM ポリシーで行います |
| Signature Version 2 | 2019 年以降の AWS では使えません |
| バケットのアクセスログ（`PutBucketLogging`） | 監査ログは OpenTelemetry（OTLP）で出します |
| RGW 固有の挙動（テナント、RGW 独自のヘッダーやエラー） | Ceph RGW の拡張で、S3 にはありません |

今後は、バケットポリシーの ACL に関する条件キーとポリシー文書の検証の細部、AWS と RGW で返すコードが違うエラーへの対応を検討しています。

### 手元で再現する

テストは Docker で動かします。Docker が使える Linux や macOS で、リポジトリのルートから実行します。

1. スクリプトを実行します。このチェックアウトから Pinion のイメージを作り、テスト用のユーザーと KMS の鍵を用意してから、s3-tests を最新の状態で取ってきて実行します。

   ```sh
   scripts/s3-tests.sh
   ```

2. 作ってあるイメージを使うときは、`PINION_IMAGE` で指定します。結果の置き場所は `OUT` で変えられます。

   ```sh
   PINION_IMAGE=ghcr.io/paps-jp/pinion:{{version}} OUT=/tmp/s3t scripts/s3-tests.sh
   ```

3. 結果を見ます。既定では `s3-tests-results/` に、JUnit 形式の `results.xml` と、pytest の出力 `pytest.log` が出ます。最後に、pytest の集計の行を表示します。

> [!NOTE]
> s3-tests は SSE-C を平文の HTTP で試すため、テスト用のサーバーは `PINION_SSEC_INSECURE=1` で起動しています。本番では SSE-C に HTTPS が必須です。s3-tests は最新の版を取ってくるので、件数は実行した時期によって変わることがあります。

## テストしているクライアントと SDK

| クライアント | 版 | テストしている内容 |
|---|---|---|
| AWS SDK for Go v2 | `aws-sdk-go-v2` v1.48.2、`service/s3` v1.116.2 | 基本操作、チェックサムの各方式、マルチパート、UploadPartCopy、一覧のページ分割、署名付き URL、認証エラー、TLS 上のトレーラー付きチェックサム、タグ、バージョニング、Object Lock、SSE、STS、IAM、ライフサイクル、通知、レプリケーション（`internal/s3` の結合テスト） |
| minio-go | v7.4.1 | 基本操作、バージョニング、Object Lock、SSE、STS の一時的な認証情報、イレイジャーコーディングの構成（`internal/s3`）、Testcontainers のモジュール（`testcontainers/go`） |
| AWS CLI | CI のランナーの版 | Docker イメージと GitHub Action で起動した Pinion への `aws s3 cp`・`aws s3 ls` |
| boto3 | ceph/s3-tests が使う版 | ceph/s3-tests（上の結果） |

`internal/s3` の結合テストは、CI の Linux・Windows・macOS で 1 ドライブの構成に対して実行しています。Linux では、4 ドライブと 8 ドライブの構成、MinIO の引き継ぎ（`--minio-takeover`）の上でも実行しています。ほかの S3 クライアント（rclone、各言語の AWS SDK、`mc` など）も、パス形式でつなげば動くはずですが、CI では確かめていません。つなぎ方の例は[クライアントからの利用](/client/)にあります。

## 関連

- [MinIO からの移行](/migration/)：S3 経由のコピー、ドライブからの取り込み、その場での引き継ぎ
- [クライアントからの利用](/client/)：aws CLI・boto3・Go・JavaScript からのつなぎ方
- [ユーザーと権限](/iam/)：バケットポリシーと IAM ポリシー
- [暗号化](/encryption/)：SSE-S3・SSE-KMS・SSE-C
- [環境変数リファレンス](/reference/environment/)：MinIO の名前との対応
- [エラーコードリファレンス](/reference/errors/)
- [docs/compat.md](https://github.com/paps-jp/pinion/blob/main/docs/compat.md)：s3-tests の結果の元の文書
