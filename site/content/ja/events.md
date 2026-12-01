---
title: イベント通知とフック
description: オブジェクトの作成・削除などのイベントを Webhook・Kafka・NATS・Elasticsearch/OpenSearch・Redis・PostgreSQL・MQTT・AMQP に送る方法と、書き込みの前に外部のサーバーへ問い合わせるフックを説明します。
---

イベント通知は、バケットでオブジェクトが作られたり消されたりしたときに、その内容を外部のシステムへ送る仕組みです。サムネイルの作成、ウイルス検査、検索インデックスの更新、CI の起動などを、オブジェクトの変化に合わせて動かせます。Pinion は S3 と同じ形式（`Records[]`）でイベントを送り、送れなかったイベントはディスク上のキューに残して送り直します。このページの後半では、書き込みを受け付ける前に外部のサーバーへ可否を問い合わせる「書き込み前のフック」も説明します。

## しくみ

通知は 2 つの設定でできています。

1. **通知先（ターゲット）**：イベントを送る先です。サーバーの起動時に環境変数で設定します。Webhook・Kafka・NATS・Elasticsearch と OpenSearch・Redis・PostgreSQL・MQTT・AMQP（RabbitMQ）と、`event-target/v1` の[プラグイン](/plugins/)が使えます。
2. **バケットのルール**：どのバケットの、どのイベントを、どの通知先へ送るかです。`pinion events add` か、S3 の PutBucketNotificationConfiguration で設定します。

通知先は ARN（通知先を表す名前）で指定します。形式は `arn:pinion:sqs::<ID>:<種類>` で、種類は `webhook`、`kafka`、`nats`、`elasticsearch`、`redis`、`postgresql`、`mqtt`、`amqp`、`plugin` のどれかです。MinIO と同じ `arn:minio:sqs::<ID>:<種類>` の形も受け付けます。

## 通知先を設定する

通知先は、`PINION_NOTIFY_<種類>_<項目>_<ID>` という名前の環境変数で設定します。MinIO と同じ `MINIO_NOTIFY_<種類>_<項目>_<ID>` も同じ意味で使えます。`<ID>` は通知先を区別する名前で、大文字で書いても小文字に変わります（`_CI` は ID `ci`）。

### Webhook

1. 通知先を設定してサーバーを起動します。

   ```sh
   export PINION_NOTIFY_WEBHOOK_ENABLE_CI=on
   export PINION_NOTIFY_WEBHOOK_ENDPOINT_CI=https://ci.example.com/hook
   export PINION_NOTIFY_WEBHOOK_AUTH_TOKEN_CI=change-me
   pinion server /data
   ```

2. 通知先が読み込まれたことを確かめます。

   ```sh
   pinion events targets local
   ```

   ```text
   ci         arn:pinion:sqs::ci:webhook           queued 0, dead-letter 0, delivered 0, failures 0
   ```

| 環境変数 | MinIO の名前 | 意味 |
|---|---|---|
| `PINION_NOTIFY_WEBHOOK_ENABLE_<ID>` | `MINIO_NOTIFY_WEBHOOK_ENABLE_<ID>` | `on`（`true`、`1` も可）で有効にします |
| `PINION_NOTIFY_WEBHOOK_ENDPOINT_<ID>` | `MINIO_NOTIFY_WEBHOOK_ENDPOINT_<ID>` | 送り先の URL。イベントを `POST` で送ります |
| `PINION_NOTIFY_WEBHOOK_AUTH_TOKEN_<ID>` | `MINIO_NOTIFY_WEBHOOK_AUTH_TOKEN_<ID>` | 設定すると `Authorization: Bearer <トークン>` を付けて送ります |

Webhook は `Content-Type: application/json` と `User-Agent: Pinion-Notify/1` を付けて送ります。2xx の応答で成功、それ以外の応答や接続の失敗、10 秒の時間切れは失敗として送り直します。

### Kafka

Kafka には、Pinion に組み込みのクライアントで送ります（Kafka 2.1 以降）。すべての複製が受け取るまで待つ設定（acks=all）で送り、メッセージのキーは `バケット/キー` です。同じオブジェクトのイベントは同じパーティションに入ります。

```sh
export PINION_NOTIFY_KAFKA_ENABLE_K1=on
export PINION_NOTIFY_KAFKA_BROKERS_K1=kafka1:9092,kafka2:9092
export PINION_NOTIFY_KAFKA_TOPIC_K1=s3-events
pinion server /data
pinion events add local/media arn:pinion:sqs::k1:kafka --event put
```

| 環境変数 | MinIO の名前 | 意味 |
|---|---|---|
| `PINION_NOTIFY_KAFKA_ENABLE_<ID>` | `MINIO_NOTIFY_KAFKA_ENABLE_<ID>` | `on` で有効にします |
| `PINION_NOTIFY_KAFKA_BROKERS_<ID>` | `MINIO_NOTIFY_KAFKA_BROKERS_<ID>` | ブローカーの `host:port`（カンマ区切り）。必須 |
| `PINION_NOTIFY_KAFKA_TOPIC_<ID>` | `MINIO_NOTIFY_KAFKA_TOPIC_<ID>` | 送り先のトピック。必須 |
| `PINION_NOTIFY_KAFKA_TLS_<ID>` | `MINIO_NOTIFY_KAFKA_TLS_<ID>` | `on` で TLS（1.2 以上）を使います |
| `PINION_NOTIFY_KAFKA_TLS_SKIP_VERIFY_<ID>` | `MINIO_NOTIFY_KAFKA_TLS_SKIP_VERIFY_<ID>` | `on` で証明書を検証しません（テスト用） |
| `PINION_NOTIFY_KAFKA_SASL_<ID>` | `MINIO_NOTIFY_KAFKA_SASL_<ID>` | `on` で SASL 認証を使います。ユーザー名を設定したときも有効になります |
| `PINION_NOTIFY_KAFKA_SASL_USERNAME_<ID>` | `MINIO_NOTIFY_KAFKA_SASL_USERNAME_<ID>` | SASL のユーザー名 |
| `PINION_NOTIFY_KAFKA_SASL_PASSWORD_<ID>` | `MINIO_NOTIFY_KAFKA_SASL_PASSWORD_<ID>` | SASL のパスワード |
| `PINION_NOTIFY_KAFKA_SASL_MECHANISM_<ID>` | `MINIO_NOTIFY_KAFKA_SASL_MECHANISM_<ID>` | `plain`（既定）、`sha256`（SCRAM-SHA-256）、`sha512`（SCRAM-SHA-512） |

レコードには `content-type: application/json` と `producer: pinion` のヘッダーが付きます。トピックは前もって作っておいてください。

### NATS

```sh
export PINION_NOTIFY_NATS_ENABLE_N1=on
export PINION_NOTIFY_NATS_ADDRESS_N1=nats:4222
export PINION_NOTIFY_NATS_SUBJECT_N1=s3.events
export PINION_NOTIFY_NATS_JETSTREAM_N1=on
pinion server /data
pinion events add local/media arn:pinion:sqs::n1:nats --event put,delete
```

| 環境変数 | MinIO の名前 | 意味 |
|---|---|---|
| `PINION_NOTIFY_NATS_ENABLE_<ID>` | `MINIO_NOTIFY_NATS_ENABLE_<ID>` | `on` で有効にします |
| `PINION_NOTIFY_NATS_ADDRESS_<ID>` | `MINIO_NOTIFY_NATS_ADDRESS_<ID>` | サーバーの `host:port`。必須 |
| `PINION_NOTIFY_NATS_SUBJECT_<ID>` | `MINIO_NOTIFY_NATS_SUBJECT_<ID>` | 送り先のサブジェクト。必須 |
| `PINION_NOTIFY_NATS_USERNAME_<ID>` | `MINIO_NOTIFY_NATS_USERNAME_<ID>` | ユーザー名 |
| `PINION_NOTIFY_NATS_PASSWORD_<ID>` | `MINIO_NOTIFY_NATS_PASSWORD_<ID>` | パスワード |
| `PINION_NOTIFY_NATS_TOKEN_<ID>` | `MINIO_NOTIFY_NATS_TOKEN_<ID>` | トークン認証のトークン |
| `PINION_NOTIFY_NATS_TLS_<ID>` | `MINIO_NOTIFY_NATS_TLS_<ID>` | `on` で TLS（1.2 以上）を使います |
| `PINION_NOTIFY_NATS_TLS_SKIP_VERIFY_<ID>` | `MINIO_NOTIFY_NATS_TLS_SKIP_VERIFY_<ID>` | `on` で証明書を検証しません（テスト用） |
| `PINION_NOTIFY_NATS_JETSTREAM_<ID>` | `MINIO_NOTIFY_NATS_JETSTREAM_<ID>` | `on` で JetStream のストリームが受け取ったという確認（ack）を待ちます。サブジェクトを受け取るストリームがないと失敗になります |

### Elasticsearch と OpenSearch

```sh
export PINION_NOTIFY_ELASTICSEARCH_ENABLE_ES=on
export PINION_NOTIFY_ELASTICSEARCH_URL_ES=http://opensearch:9200
export PINION_NOTIFY_ELASTICSEARCH_INDEX_ES=bucketevents
export PINION_NOTIFY_ELASTICSEARCH_FORMAT_ES=namespace
pinion events add local/docs arn:pinion:sqs::es:elasticsearch --event put,delete
```

| 環境変数 | MinIO の名前 | 意味 |
|---|---|---|
| `PINION_NOTIFY_ELASTICSEARCH_ENABLE_<ID>` | `MINIO_NOTIFY_ELASTICSEARCH_ENABLE_<ID>` | `on` で有効にします |
| `PINION_NOTIFY_ELASTICSEARCH_URL_<ID>` | `MINIO_NOTIFY_ELASTICSEARCH_URL_<ID>` | サーバーの URL（`http://host:9200` か `https://...`）。必須 |
| `PINION_NOTIFY_ELASTICSEARCH_INDEX_<ID>` | `MINIO_NOTIFY_ELASTICSEARCH_INDEX_<ID>` | インデックス名（小文字）。必須 |
| `PINION_NOTIFY_ELASTICSEARCH_FORMAT_<ID>` | `MINIO_NOTIFY_ELASTICSEARCH_FORMAT_<ID>` | `namespace`（既定）か `access`（下の「形式」） |
| `PINION_NOTIFY_ELASTICSEARCH_USERNAME_<ID>` | `MINIO_NOTIFY_ELASTICSEARCH_USERNAME_<ID>` | ベーシック認証のユーザー名 |
| `PINION_NOTIFY_ELASTICSEARCH_PASSWORD_<ID>` | `MINIO_NOTIFY_ELASTICSEARCH_PASSWORD_<ID>` | ベーシック認証のパスワード |

インデックスは、最初の書き込みのときにサーバー側で作られます（Elasticsearch と OpenSearch の既定の動き）。`namespace` 形式では、ドキュメントの ID は `bucket/key` です（512 バイトを超えるときはその SHA-256）。削除のイベントではドキュメントを消し、すでになくてもエラーにしません。`access` 形式では、イベントごとに `event_time` の付いた新しいドキュメントを作ります。

### Redis

```sh
export PINION_NOTIFY_REDIS_ENABLE_R1=on
export PINION_NOTIFY_REDIS_ADDRESS_R1=redis:6379
export PINION_NOTIFY_REDIS_KEY_R1=bucketevents
pinion events add local/docs arn:pinion:sqs::r1:redis --event put,delete
```

| 環境変数 | MinIO の名前 | 意味 |
|---|---|---|
| `PINION_NOTIFY_REDIS_ENABLE_<ID>` | `MINIO_NOTIFY_REDIS_ENABLE_<ID>` | `on` で有効にします |
| `PINION_NOTIFY_REDIS_ADDRESS_<ID>` | `MINIO_NOTIFY_REDIS_ADDRESS_<ID>` | `host:port`、または `redis://user:pass@host:port/db`・`rediss://...`。必須 |
| `PINION_NOTIFY_REDIS_KEY_<ID>` | `MINIO_NOTIFY_REDIS_KEY_<ID>` | ハッシュかリストのキー。必須 |
| `PINION_NOTIFY_REDIS_FORMAT_<ID>` | `MINIO_NOTIFY_REDIS_FORMAT_<ID>` | `namespace`（既定）か `access` |
| `PINION_NOTIFY_REDIS_USER_<ID>` | `MINIO_NOTIFY_REDIS_USER_<ID>` | ACL のユーザー（Redis 6 以降） |
| `PINION_NOTIFY_REDIS_PASSWORD_<ID>` | `MINIO_NOTIFY_REDIS_PASSWORD_<ID>` | パスワード（`AUTH`） |
| `PINION_NOTIFY_REDIS_TLS_<ID>` | `MINIO_NOTIFY_REDIS_TLS_<ID>` | `on` で TLS を使います（Pinion だけの設定） |

`namespace` 形式では、キーはハッシュになります。フィールドが `bucket/key`、値がイベントです（`HSET`、削除では `HDEL`）。`access` 形式では、キーはリストになり、イベントごとに JSON の配列 `[時刻, イベント]` を追加します（`RPUSH`）。

### PostgreSQL

```sh
export PINION_NOTIFY_POSTGRES_ENABLE_PG=on
export PINION_NOTIFY_POSTGRES_CONNECTION_STRING_PG="host=db port=5432 user=pinion password=change-me dbname=events sslmode=disable"
export PINION_NOTIFY_POSTGRES_TABLE_PG=bucketevents
pinion events add local/docs arn:pinion:sqs::pg:postgresql --event put,delete
```

| 環境変数 | MinIO の名前 | 意味 |
|---|---|---|
| `PINION_NOTIFY_POSTGRES_ENABLE_<ID>` | `MINIO_NOTIFY_POSTGRES_ENABLE_<ID>` | `on` で有効にします |
| `PINION_NOTIFY_POSTGRES_CONNECTION_STRING_<ID>` | `MINIO_NOTIFY_POSTGRES_CONNECTION_STRING_<ID>` | `host=... port=... user=... password=... dbname=... sslmode=...` か `postgres://user:pass@host:5432/db?sslmode=...`。必須 |
| `PINION_NOTIFY_POSTGRES_TABLE_<ID>` | `MINIO_NOTIFY_POSTGRES_TABLE_<ID>` | テーブル名（英数字と `_`。`スキーマ.テーブル` も可）。必須 |
| `PINION_NOTIFY_POSTGRES_FORMAT_<ID>` | `MINIO_NOTIFY_POSTGRES_FORMAT_<ID>` | `namespace`（既定）か `access` |

テーブルがなければ作ります。`namespace` 形式では `(key VARCHAR PRIMARY KEY, value JSONB)` で、作成のイベントで `bucket/key` の行を追加・更新し、削除のイベントで消します。`access` 形式では `(event_time TIMESTAMP WITH TIME ZONE NOT NULL, event_data JSONB)` で、イベントごとに行を追加します。パスワード認証（SCRAM-SHA-256・MD5・平文）と TLS（`sslmode=require`・`verify-ca`・`verify-full`）に対応しています。値はクエリのパラメーターとして送り、SQL に埋め込むことはありません。

### MQTT

```sh
export PINION_NOTIFY_MQTT_ENABLE_M1=on
export PINION_NOTIFY_MQTT_BROKER_M1=tcp://mosquitto:1883
export PINION_NOTIFY_MQTT_TOPIC_M1=pinion/events
export PINION_NOTIFY_MQTT_QOS_M1=1
pinion events add local/sensors arn:pinion:sqs::m1:mqtt --event put
```

| 環境変数 | MinIO の名前 | 意味 |
|---|---|---|
| `PINION_NOTIFY_MQTT_ENABLE_<ID>` | `MINIO_NOTIFY_MQTT_ENABLE_<ID>` | `on` で有効にします |
| `PINION_NOTIFY_MQTT_BROKER_<ID>` | `MINIO_NOTIFY_MQTT_BROKER_<ID>` | `tcp://host:1883` か `ssl://host:8883`（`tls://` も可）。必須 |
| `PINION_NOTIFY_MQTT_TOPIC_<ID>` | `MINIO_NOTIFY_MQTT_TOPIC_<ID>` | トピック。必須 |
| `PINION_NOTIFY_MQTT_QOS_<ID>` | `MINIO_NOTIFY_MQTT_QOS_<ID>` | `0`（既定）か `1` |
| `PINION_NOTIFY_MQTT_USERNAME_<ID>` | `MINIO_NOTIFY_MQTT_USERNAME_<ID>` | ユーザー名 |
| `PINION_NOTIFY_MQTT_PASSWORD_<ID>` | `MINIO_NOTIFY_MQTT_PASSWORD_<ID>` | パスワード |
| `PINION_NOTIFY_MQTT_KEEP_ALIVE_INTERVAL_<ID>` | `MINIO_NOTIFY_MQTT_KEEP_ALIVE_INTERVAL_<ID>` | キープアライブの間隔（例：`30s`。既定は 60 秒） |

MQTT 3.1.1 で、クリーンセッションを使います。QoS 1 では、ブローカーが受け取りを返したとき（PUBACK）に配送済みとします。接続が切れたあとは、同じイベントが 2 回届くことがあります。

### AMQP（RabbitMQ）

```sh
export PINION_NOTIFY_AMQP_ENABLE_MQ=on
export PINION_NOTIFY_AMQP_URL_MQ=amqp://pinion:change-me@rabbitmq:5672/
export PINION_NOTIFY_AMQP_EXCHANGE_MQ=bucketevents
export PINION_NOTIFY_AMQP_EXCHANGE_TYPE_MQ=fanout
export PINION_NOTIFY_AMQP_PUBLISHER_CONFIRMS_MQ=on
pinion events add local/docs arn:pinion:sqs::mq:amqp --event put,delete
```

| 環境変数 | MinIO の名前 | 意味 |
|---|---|---|
| `PINION_NOTIFY_AMQP_ENABLE_<ID>` | `MINIO_NOTIFY_AMQP_ENABLE_<ID>` | `on` で有効にします |
| `PINION_NOTIFY_AMQP_URL_<ID>` | `MINIO_NOTIFY_AMQP_URL_<ID>` | `amqp://user:pass@host:5672/vhost` か `amqps://...`。必須 |
| `PINION_NOTIFY_AMQP_EXCHANGE_<ID>` | `MINIO_NOTIFY_AMQP_EXCHANGE_<ID>` | エクスチェンジ（空なら既定のエクスチェンジで、キュー名で振り分けます） |
| `PINION_NOTIFY_AMQP_EXCHANGE_TYPE_<ID>` | `MINIO_NOTIFY_AMQP_EXCHANGE_TYPE_<ID>` | `direct`・`fanout`・`topic`・`headers`。設定するとエクスチェンジを宣言します |
| `PINION_NOTIFY_AMQP_ROUTING_KEY_<ID>` | `MINIO_NOTIFY_AMQP_ROUTING_KEY_<ID>` | ルーティングキー |
| `PINION_NOTIFY_AMQP_MANDATORY_<ID>` | `MINIO_NOTIFY_AMQP_MANDATORY_<ID>` | `on`：どのキューにも届かないイベントを失敗にします |
| `PINION_NOTIFY_AMQP_DURABLE_<ID>` | `MINIO_NOTIFY_AMQP_DURABLE_<ID>` | `on`：永続（durable）のエクスチェンジとして宣言します |
| `PINION_NOTIFY_AMQP_AUTO_DELETED_<ID>` | `MINIO_NOTIFY_AMQP_AUTO_DELETED_<ID>` | `on`：自動削除のエクスチェンジとして宣言します |
| `PINION_NOTIFY_AMQP_INTERNAL_<ID>` | `MINIO_NOTIFY_AMQP_INTERNAL_<ID>` | `on`：内部（internal）のエクスチェンジとして宣言します |
| `PINION_NOTIFY_AMQP_NO_WAIT_<ID>` | `MINIO_NOTIFY_AMQP_NO_WAIT_<ID>` | `on`：宣言の応答を待ちません |
| `PINION_NOTIFY_AMQP_DELIVERY_MODE_<ID>` | `MINIO_NOTIFY_AMQP_DELIVERY_MODE_<ID>` | `2` 永続（既定）か `1` 非永続 |
| `PINION_NOTIFY_AMQP_PUBLISHER_CONFIRMS_<ID>` | `MINIO_NOTIFY_AMQP_PUBLISHER_CONFIRMS_<ID>` | `on`：イベントごとにブローカーの確認を待ちます |

AMQP 0-9-1 です。`EXCHANGE_TYPE` を設定すると、接続したときにエクスチェンジを宣言します。パブリッシャー確認（publisher confirms）を有効にすると、ブローカーが確認を返したときに配送済みとします。否定の確認や、（`MANDATORY` のとき）どのキューにも届かなかったイベントは失敗として送り直します。

### 形式：namespace と access

Elasticsearch・Redis・PostgreSQL では、イベントの残し方を `FORMAT` で 2 つから選べます。

- `namespace`（既定）：オブジェクト（`bucket/key`）ごとに 1 件だけ、最新のイベントを残します。作成・上書き・タグの変更で置き換え、削除（ライフサイクルによる期限切れと削除マーカーを含む）で消します。保存先が、バケットの今の中身の写しになります。
- `access`：すべてのイベントを時刻付きで追加します。保存先が、起きたことすべての記録になります。

### ID についての注意

- 名前の最後に `_<ID>` を付けない場合（`PINION_NOTIFY_WEBHOOK_ENABLE=on` など）、ID は `_` になり、ARN は `arn:pinion:sqs::_:webhook` です。
- ID は、すべての種類の通知先をまとめて重複できません。重複するとサーバーは起動しません。
- Webhook で `ENDPOINT` がない通知先は、黙って無視されます。URL の形が正しくないときや、Kafka のブローカー・トピック、NATS のアドレス・サブジェクトが欠けているときは、サーバーが起動しません。起動したら `pinion events targets` で確認してください。
- ブローカー・データベース・検索サーバーに接続できなくても、サーバーは起動します。イベントはキューにたまり、つながったときに送ります。
- `PINION_EVENT_LOG=1` を設定すると、すべてのイベントをサーバーのログにも書きます。通知先がなくても使えます。

## バケットにルールを追加する

通知先を用意したら、バケットごとに、どのイベントを送るかを決めます。

1. ルールを追加します。2 つ目の引数は ID か ARN です。ID だけを書くと Webhook の ARN（`arn:pinion:sqs::<ID>:webhook`）になります。Kafka・NATS・プラグインは ARN で書きます。

   ```sh
   pinion events add local/media ci --event put --suffix .jpg
   ```

   ```text
   Notifications for `local/media` (s3:ObjectCreated:*) -> arn:pinion:sqs::ci:webhook [id pinion-231639500]
   ```

2. ルールの一覧を見ます。

   ```sh
   pinion events ls local/media
   ```

   ```text
   pinion-231639500     arn:pinion:sqs::ci:webhook           s3:ObjectCreated:* suffix=.jpg
   ```

3. 要らなくなったルールを消します。`--id` で 1 つ、`--all` ですべて消します。

   ```sh
   pinion events rm local/media --id pinion-231639500
   ```

   ```text
   Removed 1 notification rule(s) from `local/media`.
   ```

| フラグ | 既定値 | 意味 |
|---|---|---|
| `--event` | `put,delete` | 送るイベント（カンマ区切り）。`put`・`delete`・`tag`・`lifecycle` の短い名前か、`s3:ObjectCreated:Put` のような正式な名前 |
| `--prefix` | なし | この文字列で始まるキーだけを送ります |
| `--suffix` | なし | この文字列で終わるキーだけを送ります |
| `--id` | 自動（`pinion-<数字>`） | `add` ではルールの ID、`rm` では消すルールの ID |
| `--all` | なし | `rm` で、バケットのルールをすべて消します |

ルールの設定には `s3:PutBucketNotification`、一覧には `s3:GetBucketNotification` の権限が必要です。存在しない通知先を指定すると、次のように拒否されます。

```text
pinion: InvalidArgument: A specified destination ARN does not exist or is not well-formed: arn:pinion:sqs::nosuch:webhook
  hint: Configure the target on the server (PINION_NOTIFY_WEBHOOK_ENABLE_<ID>=on, ..._ENDPOINT_<ID>) and use arn:pinion:sqs::<ID>:webhook.
```

### S3 API で設定する

S3 の PutBucketNotificationConfiguration と GetBucketNotificationConfiguration にも対応しています。`QueueConfiguration`・`TopicConfiguration`・`CloudFunctionConfiguration` のどれで書いても同じ意味で、`prefix` と `suffix` の絞り込みが使えます。aws CLI では次のようにします。

```json
{
  "QueueConfigurations": [
    {
      "Id": "images",
      "QueueArn": "arn:pinion:sqs::ci:webhook",
      "Events": ["s3:ObjectCreated:*"],
      "Filter": {"Key": {"FilterRules": [{"Name": "prefix", "Value": "images/"}, {"Name": "suffix", "Value": ".jpg"}]}}
    }
  ]
}
```

```sh
aws --endpoint-url http://127.0.0.1:9000 s3api put-bucket-notification-configuration \
  --bucket media --notification-configuration file://notification.json
```

> [!NOTE]
> PutBucketNotificationConfiguration は、バケットのルールをまとめて置き換えます。`pinion events add` は、今のルールを読み込んで 1 つ足してから書き戻します。

## イベントの種類

| イベント | 起きるとき |
|---|---|
| `s3:ObjectCreated:Put` | PutObject、HTML フォームからのアップロード（POST Object） |
| `s3:ObjectCreated:Copy` | CopyObject |
| `s3:ObjectCreated:CompleteMultipartUpload` | マルチパートアップロードの完了 |
| `s3:ObjectRemoved:Delete` | DeleteObject、DeleteObjects（次の行の削除を除く） |
| `s3:ObjectRemoved:DeleteMarkerCreated` | バージョニングが有効なバケットで、DeleteObject か DeleteObjects がバージョンを指定せずに削除マーカーを作ったとき |
| `s3:ObjectTagging:Put` / `s3:ObjectTagging:Delete` | タグの設定・削除 |
| `s3:LifecycleExpiration:Delete` / `s3:LifecycleExpiration:DeleteMarkerCreated` | ライフサイクルのルールによる削除 |

ルールには、`s3:ObjectCreated:*` のように `*` で終わる名前も書けます。`s3:ObjectCreated:Post` もルールには書けますが、フォームからのアップロードは `s3:ObjectCreated:Put` として届きます。

## 送られる内容

1 つのメッセージに 1 つのイベントが入ります。S3 と同じ `Records[]` の形で、MinIO と同じく先頭に `EventName` と `Key`（`バケット/キー`）が付きます。

```json
{
  "EventName": "s3:ObjectCreated:Put",
  "Key": "media/photos/cat.jpg",
  "Records": [
    {
      "eventVersion": "2.1",
      "eventSource": "pinion:s3",
      "awsRegion": "us-east-1",
      "eventTime": "2026-11-30T01:23:45.678Z",
      "eventName": "ObjectCreated:Put",
      "userIdentity": {"principalId": "alice"},
      "requestParameters": {"sourceIPAddress": "192.0.2.10"},
      "responseElements": {"x-amz-request-id": "88FCC99DD98F8161"},
      "s3": {
        "s3SchemaVersion": "1.0",
        "configurationId": "pinion-231639500",
        "bucket": {"name": "media", "ownerIdentity": {"principalId": "pinion"}, "arn": "arn:aws:s3:::media"},
        "object": {"key": "photos/cat.jpg", "size": 182000, "eTag": "764efa883dda1e11db47671c4a3bbd9e", "versionId": "null", "sequencer": "18EC9C1A21EA2785"}
      }
    }
  ]
}
```

- `Records[0].eventName` には `s3:` が付きません。先頭の `EventName` には付きます。
- `s3.object.key` は S3 と同じく URL エンコードされています（`/` はそのまま、空白は `+`）。先頭の `Key` はエンコードしていません。
- `userIdentity.principalId` は、操作したアクセスキーです。
- `configurationId` は、イベントを送ったルールの ID です。

## 配送と再送

イベントはまず、データディレクトリの中の `.pinion.sys/events/<ID>/queue` にファイルとして書かれます。そのため、サーバーを再起動しても、送っていないイベントは失われません。通知先ごとに 1 つの送信係が、届いた順に送ります。

- 送れなかったときは、先頭のイベントから送り直します（順番を保つため、後ろのイベントは待ちます）。
- 待ち時間は 1 秒から始めて倍々に延ばし、最大 1 分です。
- 8 回続けて失敗したイベントは DLQ（デッドレターキュー。送るのをあきらめたイベントの置き場）に移し、次のイベントに進みます。
- 送ったイベントは、送り直しのために 24 時間分のログ（1 時間ごとのファイル）に残ります。

> [!WARNING]
> dev モードで一時ディレクトリを使っていると、キュー・DLQ・ログもサーバーの終了と一緒に消えます。

### 配送の状況を見る

```sh
pinion events targets local
```

```text
ci         arn:pinion:sqs::ci:webhook           queued 0, dead-letter 0, delivered 1, failures 0
k1         arn:pinion:sqs::k1:kafka             queued 1, dead-letter 0, delivered 0, failures 3  last error: kafka: no broker reachable: dial tcp 127.0.0.1:9092: connect: connection refused
```

| 項目 | 意味 |
|---|---|
| `queued` | 送る順番を待っているイベントの数 |
| `dead-letter` | DLQ にあるイベントの数 |
| `delivered` | 起動してから送れた数 |
| `failures` | 起動してから失敗した回数 |
| `last error` | 最後の失敗の内容 |

### DLQ から送り直す

通知先が直ったら、DLQ のイベントをキューに戻します。`--target ID` で通知先を 1 つに絞れます。

```sh
pinion events retry local
```

```text
3 event(s) queued for delivery again.
```

### 過去のイベントをもう一度送る

受け取った側の処理が失敗したときは、ログから過去のイベントを送り直せます。`--since` には `1h` のような期間か、`2026-11-30T09:00` のような日時を書きます。`--since` は必須です。

```sh
pinion events replay local --since 1h
pinion events replay local --since 2026-11-30T09:00 --target ci
```

```text
12 event(s) queued for delivery again.
```

> [!NOTE]
> `replay` は、ログにある期間内のイベントを、すでに届いたものも含めてもう一度送ります。受け取る側は、同じイベントを 2 回受け取っても困らないようにしてください（`sequencer` や `x-amz-request-id` で重複を見分けられます）。さかのぼれるのは 24 時間までです。

`events targets`・`events replay`・`events retry` には、管理 API の `admin:Notify` の権限が必要です。

## 書き込み前のフック

書き込み前のフックは、オブジェクトを書き込む前に外部の HTTP サーバーへ問い合わせて、許可されたときだけ書き込む仕組みです。命名規則、ファイルの種類、サイズ、タグの付け忘れなどを、サーバー側で強制できます。

対象の操作は PutObject（HTML フォームからのアップロードを含む）、CopyObject、CreateMultipartUpload です。

### 設定

| 環境変数 | 既定値 | 意味 |
|---|---|---|
| `PINION_HOOK_PUT_ENDPOINT` | なし | 問い合わせ先の URL。設定するとフックが有効になります |
| `PINION_HOOK_PUT_AUTH_TOKEN` | なし | 設定すると `Authorization: Bearer <トークン>` を付けて問い合わせます |
| `PINION_HOOK_PUT_BUCKETS` | すべて | 対象のバケット（カンマ区切り、`*` が使えます。例：`uploads,media-*`） |
| `PINION_HOOK_PUT_PREFIX` | すべて | この文字列で始まるキーだけを対象にします |
| `PINION_HOOK_TIMEOUT` | `2s` | 応答を待つ時間（Go の期間の書き方） |
| `PINION_HOOK_FAIL` | `closed` | フックが答えないときの動き。`closed` は拒否、`open` は許可 |

これらに MinIO の別名はありません。

### リクエストとレスポンス

Pinion は、次の JSON を `POST` します（`Content-Type: application/json`、`User-Agent: Pinion-Hook/1`）。

```json
{
  "version": 1,
  "operation": "PutObject",
  "bucket": "uploads",
  "key": "reports/2026-11.pdf",
  "size": 182000,
  "contentType": "application/pdf",
  "metadata": {"owner": "alice"},
  "tags": {"project": "x"},
  "principal": "alice",
  "sourceIp": "192.0.2.10"
}
```

| フィールド | 意味 |
|---|---|
| `operation` | `PutObject`、`CopyObject`、`CreateMultipartUpload` のどれか |
| `size` | バイト数。マルチパートの開始ではまだわからないので `-1` |
| `metadata` / `tags` | ユーザーメタデータ（`x-amz-meta-*`）とタグ。ないときは省略 |
| `principal` | 書き込むユーザーの名前 |

フックは、2xx で次の JSON を返します。

```json
{"allow": false, "reason": "executables are not allowed"}
```

`allow` が `false` なら、クライアントには `AccessDenied` が返り、`reason` がメッセージと `hint` に入ります。

```text
pinion: AccessDenied: The write was rejected by the policy hook webhook:put: executables are not allowed
  hint: executables are not allowed
```

### 例：フックのサーバー

Go の標準ライブラリだけで書いた、`.exe` を拒否するフックです。

```go
package main

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strings"
)

type writeRequest struct {
	Operation string `json:"operation"`
	Bucket    string `json:"bucket"`
	Key       string `json:"key"`
	Size      int64  `json:"size"`
}

type decision struct {
	Allow  bool   `json:"allow"`
	Reason string `json:"reason,omitempty"`
}

func main() {
	token := os.Getenv("HOOK_TOKEN")
	http.HandleFunc("/hook", func(w http.ResponseWriter, r *http.Request) {
		if token != "" && r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req writeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		d := decision{Allow: true}
		if strings.HasSuffix(strings.ToLower(req.Key), ".exe") {
			d = decision{Allow: false, Reason: "executables are not allowed"}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(d)
	})
	log.Fatal(http.ListenAndServe("127.0.0.1:8080", nil))
}
```

```sh
HOOK_TOKEN=change-me go run ./hook &
PINION_HOOK_PUT_ENDPOINT=http://127.0.0.1:8080/hook PINION_HOOK_PUT_AUTH_TOKEN=change-me pinion server /data
pinion cp ./setup.exe local/uploads/     # AccessDenied になる
```

Node.js では、TypeScript の SDK の `webhookHook` でも同じものが書けます（[プラグイン](/plugins/)）。

### フックが失敗したとき

接続できない、時間切れ、2xx 以外の応答、JSON として読めない応答は、フックの失敗として扱います。

- `PINION_HOOK_FAIL=closed`（既定）：書き込みを `AccessDenied` で拒否します。メッセージは `The write was rejected because the policy hook webhook:put is unavailable.` です。
- `PINION_HOOK_FAIL=open`：警告をログに書いて、書き込みを許可します。

> [!CAUTION]
> `open` にすると、フックが止まっている間は検査なしで書き込めます。フックで安全上の決まりを守らせているときは `closed` のままにしてください。

## トラブルシューティング

- **イベントが届かない**：`pinion events ls` でルールのイベントと絞り込みを、`pinion events targets` で `queued` と `last error` を確認します。`PINION_EVENT_LOG=1` で、イベントが起きているかをログで確かめられます。
- **`queued` が減らない**：先頭のイベントが失敗し続けています。`last error` の原因を直すと、続きから送ります。8 回失敗したものは DLQ に移るので、直したあとに `pinion events retry` を実行します。
- **`no notification targets are configured`**：サーバーに通知先の環境変数が渡っていません。サービスの設定やコンテナの `-e` を確認します。
- **Kafka で失敗する**：ブローカーに届くか、トピックがあるか、SASL の方式（`plain`・`sha256`・`sha512`）が合っているかを確認します。

## 関連

- [プラグイン](/plugins/)：`hook/v1` と `event-target/v1` のプラグインで、フックや通知先を自分で書けます。
- [CI とテスト](/ci/)
- [本番での運用](/operations/)
- [CLI リファレンス](/reference/cli/)
- [環境変数](/reference/environment/)
- [エラーコード](/reference/errors/)
