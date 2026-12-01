---
title: Event notifications and hooks
description: Send object events such as creations and deletions to webhooks, Kafka, NATS, Elasticsearch/OpenSearch, Redis, PostgreSQL, MQTT and AMQP, and ask an external server before every write with a pre-write hook.
---

Event notifications send a message to another system whenever objects in a bucket are created, deleted or tagged. Use them to make thumbnails, scan for viruses, update a search index or start a CI pipeline as objects change. Pinion sends events in the S3 format (`Records[]`) and keeps undelivered events in a queue on disk until they can be delivered. The second half of this page covers pre-write hooks, which ask an external server whether a write may proceed before Pinion accepts it.

## How it works

Notifications combine two settings:

1. **Targets**: where events go. You configure them with environment variables when the server starts. Webhooks, Kafka, NATS, Elasticsearch and OpenSearch, Redis, PostgreSQL, MQTT, AMQP (RabbitMQ) and `event-target/v1` [plugins](/plugins/) are available.
2. **Bucket rules**: which events of which bucket go to which target. You set them with `pinion events add` or the S3 PutBucketNotificationConfiguration call.

A rule names its target by ARN (a name for the target) in the form `arn:pinion:sqs::<ID>:<type>`, where the type is `webhook`, `kafka`, `nats`, `elasticsearch`, `redis`, `postgresql`, `mqtt`, `amqp` or `plugin`. The MinIO form `arn:minio:sqs::<ID>:<type>` is accepted too.

## Configure targets

Targets are environment variables named `PINION_NOTIFY_<TYPE>_<FIELD>_<ID>`. The MinIO names `MINIO_NOTIFY_<TYPE>_<FIELD>_<ID>` mean the same. `<ID>` tells targets apart and is lowercased (`_CI` becomes the ID `ci`).

### Webhook

1. Configure the target and start the server.

   ```sh
   export PINION_NOTIFY_WEBHOOK_ENABLE_CI=on
   export PINION_NOTIFY_WEBHOOK_ENDPOINT_CI=https://ci.example.com/hook
   export PINION_NOTIFY_WEBHOOK_AUTH_TOKEN_CI=change-me
   pinion server /data
   ```

2. Check that the target is loaded.

   ```sh
   pinion events targets local
   ```

   ```text
   ci         arn:pinion:sqs::ci:webhook           queued 0, dead-letter 0, delivered 0, failures 0
   ```

| Variable | MinIO name | Meaning |
|---|---|---|
| `PINION_NOTIFY_WEBHOOK_ENABLE_<ID>` | `MINIO_NOTIFY_WEBHOOK_ENABLE_<ID>` | `on` (or `true`, `1`) enables the target |
| `PINION_NOTIFY_WEBHOOK_ENDPOINT_<ID>` | `MINIO_NOTIFY_WEBHOOK_ENDPOINT_<ID>` | URL that receives each event as a `POST` |
| `PINION_NOTIFY_WEBHOOK_AUTH_TOKEN_<ID>` | `MINIO_NOTIFY_WEBHOOK_AUTH_TOKEN_<ID>` | When set, sent as `Authorization: Bearer <token>` |

Webhook requests carry `Content-Type: application/json` and `User-Agent: Pinion-Notify/1`. A 2xx answer is a success; any other status, a connection error or the 10-second timeout counts as a failure and is retried.

### Kafka

Pinion sends to Kafka with its own built-in client (Kafka 2.1 or later). It produces with acks=all (every in-sync replica must have the record) and uses `bucket/key` as the record key, so the events of one object land in one partition.

```sh
export PINION_NOTIFY_KAFKA_ENABLE_K1=on
export PINION_NOTIFY_KAFKA_BROKERS_K1=kafka1:9092,kafka2:9092
export PINION_NOTIFY_KAFKA_TOPIC_K1=s3-events
pinion server /data
pinion events add local/media arn:pinion:sqs::k1:kafka --event put
```

| Variable | MinIO name | Meaning |
|---|---|---|
| `PINION_NOTIFY_KAFKA_ENABLE_<ID>` | `MINIO_NOTIFY_KAFKA_ENABLE_<ID>` | `on` enables the target |
| `PINION_NOTIFY_KAFKA_BROKERS_<ID>` | `MINIO_NOTIFY_KAFKA_BROKERS_<ID>` | Broker `host:port` list (comma-separated); required |
| `PINION_NOTIFY_KAFKA_TOPIC_<ID>` | `MINIO_NOTIFY_KAFKA_TOPIC_<ID>` | Topic; required |
| `PINION_NOTIFY_KAFKA_TLS_<ID>` | `MINIO_NOTIFY_KAFKA_TLS_<ID>` | `on` uses TLS (1.2 or later) |
| `PINION_NOTIFY_KAFKA_TLS_SKIP_VERIFY_<ID>` | `MINIO_NOTIFY_KAFKA_TLS_SKIP_VERIFY_<ID>` | `on` skips certificate verification (tests only) |
| `PINION_NOTIFY_KAFKA_SASL_<ID>` | `MINIO_NOTIFY_KAFKA_SASL_<ID>` | `on` enables SASL authentication; setting a user name enables it too |
| `PINION_NOTIFY_KAFKA_SASL_USERNAME_<ID>` | `MINIO_NOTIFY_KAFKA_SASL_USERNAME_<ID>` | SASL user name |
| `PINION_NOTIFY_KAFKA_SASL_PASSWORD_<ID>` | `MINIO_NOTIFY_KAFKA_SASL_PASSWORD_<ID>` | SASL password |
| `PINION_NOTIFY_KAFKA_SASL_MECHANISM_<ID>` | `MINIO_NOTIFY_KAFKA_SASL_MECHANISM_<ID>` | `plain` (default), `sha256` (SCRAM-SHA-256) or `sha512` (SCRAM-SHA-512) |

Records carry the headers `content-type: application/json` and `producer: pinion`. Create the topic before you send to it.

### NATS

```sh
export PINION_NOTIFY_NATS_ENABLE_N1=on
export PINION_NOTIFY_NATS_ADDRESS_N1=nats:4222
export PINION_NOTIFY_NATS_SUBJECT_N1=s3.events
export PINION_NOTIFY_NATS_JETSTREAM_N1=on
pinion server /data
pinion events add local/media arn:pinion:sqs::n1:nats --event put,delete
```

| Variable | MinIO name | Meaning |
|---|---|---|
| `PINION_NOTIFY_NATS_ENABLE_<ID>` | `MINIO_NOTIFY_NATS_ENABLE_<ID>` | `on` enables the target |
| `PINION_NOTIFY_NATS_ADDRESS_<ID>` | `MINIO_NOTIFY_NATS_ADDRESS_<ID>` | Server `host:port`; required |
| `PINION_NOTIFY_NATS_SUBJECT_<ID>` | `MINIO_NOTIFY_NATS_SUBJECT_<ID>` | Subject; required |
| `PINION_NOTIFY_NATS_USERNAME_<ID>` | `MINIO_NOTIFY_NATS_USERNAME_<ID>` | User name |
| `PINION_NOTIFY_NATS_PASSWORD_<ID>` | `MINIO_NOTIFY_NATS_PASSWORD_<ID>` | Password |
| `PINION_NOTIFY_NATS_TOKEN_<ID>` | `MINIO_NOTIFY_NATS_TOKEN_<ID>` | Token for token authentication |
| `PINION_NOTIFY_NATS_TLS_<ID>` | `MINIO_NOTIFY_NATS_TLS_<ID>` | `on` uses TLS (1.2 or later) |
| `PINION_NOTIFY_NATS_TLS_SKIP_VERIFY_<ID>` | `MINIO_NOTIFY_NATS_TLS_SKIP_VERIFY_<ID>` | `on` skips certificate verification (tests only) |
| `PINION_NOTIFY_NATS_JETSTREAM_<ID>` | `MINIO_NOTIFY_NATS_JETSTREAM_<ID>` | `on` waits for the JetStream acknowledgement of each message; publishing fails when no stream captures the subject |

### Elasticsearch and OpenSearch

```sh
export PINION_NOTIFY_ELASTICSEARCH_ENABLE_ES=on
export PINION_NOTIFY_ELASTICSEARCH_URL_ES=http://opensearch:9200
export PINION_NOTIFY_ELASTICSEARCH_INDEX_ES=bucketevents
export PINION_NOTIFY_ELASTICSEARCH_FORMAT_ES=namespace
pinion events add local/docs arn:pinion:sqs::es:elasticsearch --event put,delete
```

| Variable | MinIO name | Meaning |
|---|---|---|
| `PINION_NOTIFY_ELASTICSEARCH_ENABLE_<ID>` | `MINIO_NOTIFY_ELASTICSEARCH_ENABLE_<ID>` | `on` enables the target |
| `PINION_NOTIFY_ELASTICSEARCH_URL_<ID>` | `MINIO_NOTIFY_ELASTICSEARCH_URL_<ID>` | Server URL, `http://host:9200` or `https://...`; required |
| `PINION_NOTIFY_ELASTICSEARCH_INDEX_<ID>` | `MINIO_NOTIFY_ELASTICSEARCH_INDEX_<ID>` | Index name (lowercase); required |
| `PINION_NOTIFY_ELASTICSEARCH_FORMAT_<ID>` | `MINIO_NOTIFY_ELASTICSEARCH_FORMAT_<ID>` | `namespace` (default) or `access` (see "Formats" below) |
| `PINION_NOTIFY_ELASTICSEARCH_USERNAME_<ID>` | `MINIO_NOTIFY_ELASTICSEARCH_USERNAME_<ID>` | User name for basic authentication |
| `PINION_NOTIFY_ELASTICSEARCH_PASSWORD_<ID>` | `MINIO_NOTIFY_ELASTICSEARCH_PASSWORD_<ID>` | Password for basic authentication |

The index is created by the server on the first write (as Elasticsearch and OpenSearch do by default). In `namespace` format the document ID is `bucket/key` (its SHA-256 when longer than 512 bytes); a removal deletes the document, and a document that is already gone is not an error. In `access` format every event is a new document with an `event_time` field.

### Redis

```sh
export PINION_NOTIFY_REDIS_ENABLE_R1=on
export PINION_NOTIFY_REDIS_ADDRESS_R1=redis:6379
export PINION_NOTIFY_REDIS_KEY_R1=bucketevents
pinion events add local/docs arn:pinion:sqs::r1:redis --event put,delete
```

| Variable | MinIO name | Meaning |
|---|---|---|
| `PINION_NOTIFY_REDIS_ENABLE_<ID>` | `MINIO_NOTIFY_REDIS_ENABLE_<ID>` | `on` enables the target |
| `PINION_NOTIFY_REDIS_ADDRESS_<ID>` | `MINIO_NOTIFY_REDIS_ADDRESS_<ID>` | `host:port`, or `redis://user:pass@host:port/db` / `rediss://...`; required |
| `PINION_NOTIFY_REDIS_KEY_<ID>` | `MINIO_NOTIFY_REDIS_KEY_<ID>` | Key of the hash or list; required |
| `PINION_NOTIFY_REDIS_FORMAT_<ID>` | `MINIO_NOTIFY_REDIS_FORMAT_<ID>` | `namespace` (default) or `access` |
| `PINION_NOTIFY_REDIS_USER_<ID>` | `MINIO_NOTIFY_REDIS_USER_<ID>` | ACL user (Redis 6 or later) |
| `PINION_NOTIFY_REDIS_PASSWORD_<ID>` | `MINIO_NOTIFY_REDIS_PASSWORD_<ID>` | Password (`AUTH`) |
| `PINION_NOTIFY_REDIS_TLS_<ID>` | `MINIO_NOTIFY_REDIS_TLS_<ID>` | `on` uses TLS (Pinion only) |

In `namespace` format the key is a hash: the field is `bucket/key` and the value the event (`HSET`, and `HDEL` on removal). In `access` format the key is a list, and each event is appended (`RPUSH`) as the JSON array `[time, event]`.

### PostgreSQL

```sh
export PINION_NOTIFY_POSTGRES_ENABLE_PG=on
export PINION_NOTIFY_POSTGRES_CONNECTION_STRING_PG="host=db port=5432 user=pinion password=change-me dbname=events sslmode=disable"
export PINION_NOTIFY_POSTGRES_TABLE_PG=bucketevents
pinion events add local/docs arn:pinion:sqs::pg:postgresql --event put,delete
```

| Variable | MinIO name | Meaning |
|---|---|---|
| `PINION_NOTIFY_POSTGRES_ENABLE_<ID>` | `MINIO_NOTIFY_POSTGRES_ENABLE_<ID>` | `on` enables the target |
| `PINION_NOTIFY_POSTGRES_CONNECTION_STRING_<ID>` | `MINIO_NOTIFY_POSTGRES_CONNECTION_STRING_<ID>` | `host=... port=... user=... password=... dbname=... sslmode=...` or `postgres://user:pass@host:5432/db?sslmode=...`; required |
| `PINION_NOTIFY_POSTGRES_TABLE_<ID>` | `MINIO_NOTIFY_POSTGRES_TABLE_<ID>` | Table name (letters, digits and `_`, optionally `schema.table`); required |
| `PINION_NOTIFY_POSTGRES_FORMAT_<ID>` | `MINIO_NOTIFY_POSTGRES_FORMAT_<ID>` | `namespace` (default) or `access` |

The table is created when it does not exist: `(key VARCHAR PRIMARY KEY, value JSONB)` in `namespace` format, where a creation upserts the row of `bucket/key` and a removal deletes it, and `(event_time TIMESTAMP WITH TIME ZONE NOT NULL, event_data JSONB)` in `access` format, where every event is a new row. Authentication by password (SCRAM-SHA-256, MD5 or plain) and TLS (`sslmode=require`, `verify-ca`, `verify-full`) are supported. Values are sent as query parameters, never spliced into SQL.

### MQTT

```sh
export PINION_NOTIFY_MQTT_ENABLE_M1=on
export PINION_NOTIFY_MQTT_BROKER_M1=tcp://mosquitto:1883
export PINION_NOTIFY_MQTT_TOPIC_M1=pinion/events
export PINION_NOTIFY_MQTT_QOS_M1=1
pinion events add local/sensors arn:pinion:sqs::m1:mqtt --event put
```

| Variable | MinIO name | Meaning |
|---|---|---|
| `PINION_NOTIFY_MQTT_ENABLE_<ID>` | `MINIO_NOTIFY_MQTT_ENABLE_<ID>` | `on` enables the target |
| `PINION_NOTIFY_MQTT_BROKER_<ID>` | `MINIO_NOTIFY_MQTT_BROKER_<ID>` | `tcp://host:1883` or `ssl://host:8883` (`tls://` too); required |
| `PINION_NOTIFY_MQTT_TOPIC_<ID>` | `MINIO_NOTIFY_MQTT_TOPIC_<ID>` | Topic; required |
| `PINION_NOTIFY_MQTT_QOS_<ID>` | `MINIO_NOTIFY_MQTT_QOS_<ID>` | `0` (default) or `1` |
| `PINION_NOTIFY_MQTT_USERNAME_<ID>` | `MINIO_NOTIFY_MQTT_USERNAME_<ID>` | User name |
| `PINION_NOTIFY_MQTT_PASSWORD_<ID>` | `MINIO_NOTIFY_MQTT_PASSWORD_<ID>` | Password |
| `PINION_NOTIFY_MQTT_KEEP_ALIVE_INTERVAL_<ID>` | `MINIO_NOTIFY_MQTT_KEEP_ALIVE_INTERVAL_<ID>` | Keep-alive interval, for example `30s` (default 60s) |

MQTT 3.1.1 with a clean session. With QoS 1, an event counts as delivered when the broker acknowledges it (PUBACK); after a lost connection it may arrive twice.

### AMQP (RabbitMQ)

```sh
export PINION_NOTIFY_AMQP_ENABLE_MQ=on
export PINION_NOTIFY_AMQP_URL_MQ=amqp://pinion:change-me@rabbitmq:5672/
export PINION_NOTIFY_AMQP_EXCHANGE_MQ=bucketevents
export PINION_NOTIFY_AMQP_EXCHANGE_TYPE_MQ=fanout
export PINION_NOTIFY_AMQP_PUBLISHER_CONFIRMS_MQ=on
pinion events add local/docs arn:pinion:sqs::mq:amqp --event put,delete
```

| Variable | MinIO name | Meaning |
|---|---|---|
| `PINION_NOTIFY_AMQP_ENABLE_<ID>` | `MINIO_NOTIFY_AMQP_ENABLE_<ID>` | `on` enables the target |
| `PINION_NOTIFY_AMQP_URL_<ID>` | `MINIO_NOTIFY_AMQP_URL_<ID>` | `amqp://user:pass@host:5672/vhost` or `amqps://...`; required |
| `PINION_NOTIFY_AMQP_EXCHANGE_<ID>` | `MINIO_NOTIFY_AMQP_EXCHANGE_<ID>` | Exchange (empty: the default exchange, which routes by queue name) |
| `PINION_NOTIFY_AMQP_EXCHANGE_TYPE_<ID>` | `MINIO_NOTIFY_AMQP_EXCHANGE_TYPE_<ID>` | `direct`, `fanout`, `topic` or `headers`: declares the exchange |
| `PINION_NOTIFY_AMQP_ROUTING_KEY_<ID>` | `MINIO_NOTIFY_AMQP_ROUTING_KEY_<ID>` | Routing key |
| `PINION_NOTIFY_AMQP_MANDATORY_<ID>` | `MINIO_NOTIFY_AMQP_MANDATORY_<ID>` | `on`: an event no queue receives is a failure |
| `PINION_NOTIFY_AMQP_DURABLE_<ID>` | `MINIO_NOTIFY_AMQP_DURABLE_<ID>` | `on`: declare a durable exchange |
| `PINION_NOTIFY_AMQP_AUTO_DELETED_<ID>` | `MINIO_NOTIFY_AMQP_AUTO_DELETED_<ID>` | `on`: declare an auto-delete exchange |
| `PINION_NOTIFY_AMQP_INTERNAL_<ID>` | `MINIO_NOTIFY_AMQP_INTERNAL_<ID>` | `on`: declare an internal exchange |
| `PINION_NOTIFY_AMQP_NO_WAIT_<ID>` | `MINIO_NOTIFY_AMQP_NO_WAIT_<ID>` | `on`: declare without waiting for the reply |
| `PINION_NOTIFY_AMQP_DELIVERY_MODE_<ID>` | `MINIO_NOTIFY_AMQP_DELIVERY_MODE_<ID>` | `2` persistent (default) or `1` transient |
| `PINION_NOTIFY_AMQP_PUBLISHER_CONFIRMS_<ID>` | `MINIO_NOTIFY_AMQP_PUBLISHER_CONFIRMS_<ID>` | `on`: wait for the broker to confirm each event |

AMQP 0-9-1. With `EXCHANGE_TYPE` set, the exchange is declared when Pinion connects. With publisher confirms on, an event counts as delivered when the broker confirms it; a negative confirm or (with `MANDATORY`) an unroutable message is a failure and is retried.

### Formats: namespace and access

Elasticsearch, Redis and PostgreSQL keep events in one of two shapes, chosen with `FORMAT`:

- `namespace` (the default) keeps one entry per object, `bucket/key`, holding its latest event: creations, overwrites and tag changes replace it, and removals (including lifecycle expirations and delete markers) delete it. The store then mirrors the bucket's current contents.
- `access` appends every event with its time. The store then is a log of everything that happened.

### Notes on IDs

- Without a `_<ID>` suffix (for example `PINION_NOTIFY_WEBHOOK_ENABLE=on`), the ID is `_` and the ARN is `arn:pinion:sqs::_:webhook`.
- IDs must be unique across all target types; a duplicate stops the server from starting.
- A webhook without `ENDPOINT` is silently ignored. A malformed URL, or Kafka without brokers or topic, or NATS without address or subject, stops the server from starting. After startup, check the result with `pinion events targets`.
- The server starts even when a broker, database or search server cannot be reached. Events wait in the queue and go out once the connection works.
- `PINION_EVENT_LOG=1` also writes every event to the server log, with or without targets.

## Add rules to a bucket

With a target in place, decide per bucket which events it receives.

1. Add a rule. The second argument is an ID or an ARN; an ID alone means the webhook ARN `arn:pinion:sqs::<ID>:webhook`. Write Kafka, NATS and plugin targets as ARNs.

   ```sh
   pinion events add local/media ci --event put --suffix .jpg
   ```

   ```text
   Notifications for `local/media` (s3:ObjectCreated:*) -> arn:pinion:sqs::ci:webhook [id pinion-231639500]
   ```

2. List the rules.

   ```sh
   pinion events ls local/media
   ```

   ```text
   pinion-231639500     arn:pinion:sqs::ci:webhook           s3:ObjectCreated:* suffix=.jpg
   ```

3. Remove a rule you no longer need: `--id` removes one, `--all` removes every rule of the bucket.

   ```sh
   pinion events rm local/media --id pinion-231639500
   ```

   ```text
   Removed 1 notification rule(s) from `local/media`.
   ```

| Flag | Default | Meaning |
|---|---|---|
| `--event` | `put,delete` | Events to send (comma-separated): the short names `put`, `delete`, `tag`, `lifecycle`, or full names such as `s3:ObjectCreated:Put` |
| `--prefix` | none | Only keys that start with this string |
| `--suffix` | none | Only keys that end with this string |
| `--id` | generated (`pinion-<number>`) | With `add`, the rule ID; with `rm`, the rule to remove |
| `--all` | none | With `rm`, remove every rule of the bucket |

Setting rules needs `s3:PutBucketNotification`; listing them needs `s3:GetBucketNotification`. A target that does not exist is refused:

```text
pinion: InvalidArgument: A specified destination ARN does not exist or is not well-formed: arn:pinion:sqs::nosuch:webhook
  hint: Configure the target on the server (PINION_NOTIFY_WEBHOOK_ENABLE_<ID>=on, ..._ENDPOINT_<ID>) and use arn:pinion:sqs::<ID>:webhook.
```

### Use the S3 API

Pinion supports the S3 calls PutBucketNotificationConfiguration and GetBucketNotificationConfiguration. `QueueConfiguration`, `TopicConfiguration` and `CloudFunctionConfiguration` all mean the same, and `prefix` and `suffix` filters work. With the aws CLI:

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
> PutBucketNotificationConfiguration replaces all the rules of the bucket. `pinion events add` reads the current rules, appends one and writes them back.

## Event types

| Event | When |
|---|---|
| `s3:ObjectCreated:Put` | PutObject, HTML form uploads (POST Object) |
| `s3:ObjectCreated:Copy` | CopyObject |
| `s3:ObjectCreated:CompleteMultipartUpload` | A completed multipart upload |
| `s3:ObjectRemoved:Delete` | DeleteObject, DeleteObjects (except the deletes below) |
| `s3:ObjectRemoved:DeleteMarkerCreated` | DeleteObject or DeleteObjects without a version creates a delete marker in a versioned bucket |
| `s3:ObjectTagging:Put` / `s3:ObjectTagging:Delete` | Tags are set or removed |
| `s3:LifecycleExpiration:Delete` / `s3:LifecycleExpiration:DeleteMarkerCreated` | A lifecycle rule deletes an object |

Rules can use names ending in `*`, such as `s3:ObjectCreated:*`. `s3:ObjectCreated:Post` is accepted in rules too, but form uploads arrive as `s3:ObjectCreated:Put`.

## Payload

Each message holds one event in the S3 `Records[]` format. Like MinIO, Pinion adds the top-level fields `EventName` and `Key` (`bucket/key`).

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

- `Records[0].eventName` has no `s3:` prefix; the top-level `EventName` has one.
- `s3.object.key` is URL-encoded as in S3 (`/` kept, spaces as `+`). The top-level `Key` is not encoded.
- `userIdentity.principalId` is the access key that made the change.
- `configurationId` is the ID of the rule that matched.

## Delivery and retries

Each event is first written as a file to `.pinion.sys/events/<ID>/queue` in the data directory, so undelivered events survive a restart. One sender per target delivers events in the order they happened.

- After a failure, the sender retries the event at the head of the queue (the events behind it wait, which keeps the order).
- The delay starts at 1 second and doubles up to 1 minute.
- After 8 failed attempts an event moves to the DLQ (dead-letter queue, where events go when delivery gives up) and the sender moves on.
- Every event is also kept in a 24-hour log (one file per hour) for replays.

> [!WARNING]
> In dev mode with a temporary directory, the queue, the DLQ and the log are deleted together with the data when the server exits.

### Check delivery

```sh
pinion events targets local
```

```text
ci         arn:pinion:sqs::ci:webhook           queued 0, dead-letter 0, delivered 1, failures 0
k1         arn:pinion:sqs::k1:kafka             queued 1, dead-letter 0, delivered 0, failures 3  last error: kafka: no broker reachable: dial tcp 127.0.0.1:9092: connect: connection refused
```

| Field | Meaning |
|---|---|
| `queued` | Events waiting to be delivered |
| `dead-letter` | Events in the DLQ |
| `delivered` | Deliveries since the server started |
| `failures` | Failed attempts since the server started |
| `last error` | The most recent failure |

### Retry the DLQ

Once the target works again, move the DLQ back into the queue. `--target ID` limits it to one target.

```sh
pinion events retry local
```

```text
3 event(s) queued for delivery again.
```

### Replay past events

When the receiving side lost work, re-send past events from the log. `--since` takes a duration such as `1h` or a time such as `2026-11-30T09:00`, and is required.

```sh
pinion events replay local --since 1h
pinion events replay local --since 2026-11-30T09:00 --target ci
```

```text
12 event(s) queued for delivery again.
```

> [!NOTE]
> `replay` re-sends every logged event in the period, including events that were delivered already. Make consumers tolerate duplicates (`sequencer` and `x-amz-request-id` identify an event). The log covers the last 24 hours.

`events targets`, `events replay` and `events retry` need the admin permission `admin:Notify`.

## Pre-write hooks

A pre-write hook asks an external HTTP server before an object is written and lets the write through only when the server allows it. Use it to enforce naming rules, file types, sizes or required tags on the server side.

The hook covers PutObject (including HTML form uploads), CopyObject and CreateMultipartUpload.

### Settings

| Variable | Default | Meaning |
|---|---|---|
| `PINION_HOOK_PUT_ENDPOINT` | none | URL to ask; setting it turns the hook on |
| `PINION_HOOK_PUT_AUTH_TOKEN` | none | When set, sent as `Authorization: Bearer <token>` |
| `PINION_HOOK_PUT_BUCKETS` | all | Buckets the hook covers (comma-separated, `*` wildcards, e.g. `uploads,media-*`) |
| `PINION_HOOK_PUT_PREFIX` | all | Only keys that start with this string |
| `PINION_HOOK_TIMEOUT` | `2s` | How long to wait for an answer (Go duration) |
| `PINION_HOOK_FAIL` | `closed` | What happens when the hook does not answer: `closed` denies, `open` allows |

These variables have no MinIO aliases.

### Request and response

Pinion `POST`s this JSON (`Content-Type: application/json`, `User-Agent: Pinion-Hook/1`):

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

| Field | Meaning |
|---|---|
| `operation` | `PutObject`, `CopyObject` or `CreateMultipartUpload` |
| `size` | Size in bytes; `-1` when a multipart upload starts and the size is not known yet |
| `metadata` / `tags` | User metadata (`x-amz-meta-*`) and tags; omitted when empty |
| `principal` | Name of the user who writes |

The hook answers with a 2xx status and this JSON:

```json
{"allow": false, "reason": "executables are not allowed"}
```

When `allow` is `false`, the client gets `AccessDenied` with the `reason` in the message and the `hint`:

```text
pinion: AccessDenied: The write was rejected by the policy hook webhook:put: executables are not allowed
  hint: executables are not allowed
```

### Example hook server

This hook uses only the Go standard library and refuses `.exe` files.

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
pinion cp ./setup.exe local/uploads/     # fails with AccessDenied
```

In Node.js, the TypeScript SDK's `webhookHook` builds the same kind of server (see [Plugins](/plugins/)).

### When the hook fails

A connection error, a timeout, a non-2xx status or an answer that is not valid JSON counts as a hook failure.

- `PINION_HOOK_FAIL=closed` (default): the write is denied with `AccessDenied` and the message `The write was rejected because the policy hook webhook:put is unavailable.`
- `PINION_HOOK_FAIL=open`: Pinion logs a warning and lets the write through.

> [!CAUTION]
> With `open`, writes skip the check while the hook is down. Keep `closed` when the hook enforces a security rule.

## Troubleshooting

- **No events arrive**: check the rule's events and filters with `pinion events ls`, and `queued` and `last error` with `pinion events targets`. `PINION_EVENT_LOG=1` shows in the log whether events happen at all.
- **`queued` does not go down**: the event at the head keeps failing. Fix the cause shown in `last error` and delivery continues. Events that failed 8 times are in the DLQ; run `pinion events retry` after the fix.
- **`no notification targets are configured`**: the server did not get the target variables. Check the service definition or the container's `-e` options.
- **Kafka deliveries fail**: check that the brokers are reachable, the topic exists and the SASL mechanism (`plain`, `sha256`, `sha512`) matches.

## Related

- [Plugins](/plugins/): write your own hooks and targets as `hook/v1` and `event-target/v1` plugins.
- [CI and tests](/ci/)
- [Running in production](/operations/)
- [CLI reference](/reference/cli/)
- [Environment variables](/reference/environment/)
- [Error codes](/reference/errors/)
