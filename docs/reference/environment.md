# Environment variables

`PINION_*` variables are the primary names. MinIO names in the right column are accepted as aliases so existing deployments keep working.

| Variable | MinIO alias | Purpose |
|---|---|---|
| `PINION_ROOT_USER` / `PINION_ROOT_PASSWORD` | `MINIO_ROOT_USER` / `MINIO_ROOT_PASSWORD` (`MINIO_ACCESS_KEY` / `MINIO_SECRET_KEY`) | Root credentials (user ≥ 3, password ≥ 8 characters). Without them a key is generated into `~/.pinion/credentials.json`. |
| `PINION_ROOT_PASSWORD_OLD` | `MINIO_ROOT_PASSWORD_OLD` | Previous root password, set once after a change to re-encrypt IAM data. |
| `PINION_VOLUMES` | `MINIO_VOLUMES` | Data directory (space or comma separated; `{1...N}` expansion). |
| `PINION_ADDRESS` | `MINIO_ADDRESS` | Listen address (default `:9000`). |
| `PINION_CONSOLE_ADDRESS` | `MINIO_CONSOLE_ADDRESS` | Web console listen address (default `:9001`; skipped with a warning when that port is busy, `off` disables). |
| `PINION_BROWSER` | `MINIO_BROWSER` | `off` disables the web console. |
| `PINION_REGION` | `MINIO_REGION`, `MINIO_SITE_REGION` | Region name (default `us-east-1`). |
| `PINION_DOMAIN` | `MINIO_DOMAIN` | Domains for virtual-host style requests (`bucket.domain`). |
| `PINION_CERTS_DIR` | `MINIO_CERTS_DIR` | Directory with `public.crt` and `private.key`. |
| `PINION_TLS_CERT` / `PINION_TLS_KEY` | | Certificate and key files (override the certs directory). |
| `PINION_BUCKETS` | | Buckets to create at startup (comma separated). |
| `PINION_SEED` | | Directory to load at startup: `<dir>/<bucket>/<key...>`. |
| `PINION_DEV` | | `1` behaves like `--dev` (temporary data, fixed dev credentials, no fsync). |
| `PINION_FSYNC` | | `1`/`0` overrides fsync (on by default outside dev mode). |
| `PINION_INLINE_MAX` | | Largest object stored inside `meta.json` instead of a data file (a size such as `16KiB`, up to `1MiB`; default 128 KiB ÷ the drives of a set, between 4 KiB and 32 KiB). `0` stores every object in data files, which keeps the metadata readable by builds before inline data. |
| `PINION_BITROT_HASH` | | Block hash of new shard files on erasure sets: `crc32c` (default) or `sha256`, which keeps them and their metadata readable by builds before CRC-32C (meta.json v2 instead of v4). Existing objects keep their hash. |
| `PINION_META_LOG` | | `off` syncs each `meta.json` on its own instead of logging it in the key index's WAL (single drive, Linux, with fsync). The log is on by default; a log left by a crash is replayed either way. |
| `PINION_PACK` | | `on` keeps the metadata of new small keys (every version inline or a delete marker, `meta.json` at most 256 KiB) in the key index's log instead of a directory and `meta.json` each (single drive). Off by default. The first start with `on` makes the drive format v5 for good, which builds before the pack store refuse; existing keys stay as they are. `off` on a v5 drive only stops making new pack keys. See `docs/disk-format.md`. |
| `PINION_CLUSTER_DIR` | | Cluster directory created by `pinion cluster init/join` or `pinion join` (default `~/.pinion/cluster`); `pinion server` takes the pools, port, node certificates and, for a node that joined with `pinion join`, the root credentials from it. |
| `PINION_JOIN` | | A token from `pinion cluster add`: `pinion server` without a cluster directory joins the cluster as a node of a new pool first (containers). |
| `PINION_JOIN_DRIVES` | | Drives of a node joining with `pinion join` or `PINION_JOIN` (default: the drive paths of the existing nodes). |
| `PINION_ADVERTISE` | | URL of a node joining with `pinion join` (`https://HOST:PORT`; default: the address its request comes from). |
| `PINION_KMS_SECRET_KEY` | `MINIO_KMS_SECRET_KEY` | Master key for SSE-S3 / SSE-KMS: `name:base64-of-32-bytes` (e.g. `my-key:$(openssl rand -base64 32)`). Use the same value on every node. |
| `PINION_SSEC_INSECURE` | | `1` accepts SSE-C keys over plain HTTP (tests only; always allowed with `--dev`). |
| `PINION_HEAL_INTERVAL` | | Period of the background integrity check of erasure pools (Go duration, default `24h`; `0` disables it — partial writes are still healed). |
| `PINION_CHAOS` | | `1` allows fault injection with `pinion chaos` (always allowed with `--dev`). Never enable it in production. |
| `PINION_STORAGE_CLASS_STANDARD` | `MINIO_STORAGE_CLASS_STANDARD` | Erasure parity for new objects on multi-drive servers, `EC:N` (default: EC:1 for 2-3 drives per set, EC:2 for 4-5, EC:3 for 6-7, EC:4 for 8 or more). |
| `PINION_TRASH_DEFAULT` | | Enable the trash (e.g. `7d`) on every new bucket. |
| `PINION_MINIO_TAKEOVER` | | Drives of a stopped MinIO deployment to serve in place (`--minio-takeover`; ellipses such as `/minio{1...4}` allowed). Changes go to the Pinion data directory; the MinIO files are only read. |
| `PINION_SCANNER_INTERVAL` | | Lifecycle scan period (Go duration, default `1h`). |
| `PINION_REPLICATION_WORKERS` | | Senders per replication target, 1 to 256 (default `16`). Versions of one key always use the same sender, so they arrive in order. Raise it when `pinion replicate status` shows the queue growing. |
| `PINION_REPLICATION_QUEUE_LIMIT` | | Most replications kept queued per target (default `1000000`). Beyond it new versions stay `PENDING` and are replicated by `pinion replicate resync`. |
| `PINION_SERVER_NAME` | | The name the server gives itself on the Console's Topology page and to the servers it pairs with for backups (at most 63 characters; default: the host name). Set it in a container, where the host name is the id the runtime gave the container (or start the container with `--hostname`). |
| `PINION_SERVER_URL` | | The S3 endpoint other machines reach the server by (`http://HOST[:PORT]` or `https://HOST[:PORT]`), shown on the Topology page instead of the listen addresses. Set it in a container, which only knows its inner addresses, or behind a reverse proxy. It is only shown: it changes neither what the server listens on nor the URLs it signs. |
| `PINION_LAN_DISCOVERY` | | `on` (default) or `off`. With `on` the server answers Pinion servers that ask who is on the network (UDP 9079: its name, version, the ports of its S3 API and Console, and the number of its servers; nothing secret), so the Console's Topology page of another server shows it. With `off` it answers only for a receiving code while one is valid. |
| `PINION_CORS_ALLOW_ALL` | | `1` answers every cross-origin request (development only). |
| `PINION_PROMETHEUS_TOKEN` | | Bearer token required by the metrics endpoints. |
| `PINION_PROMETHEUS_AUTH_TYPE` | `MINIO_PROMETHEUS_AUTH_TYPE` | `public` disables metrics authentication. |
| `PINION_NOTIFY_KAFKA_ENABLE_<ID>` | `MINIO_NOTIFY_KAFKA_ENABLE_<ID>` | `on` enables Kafka target `<ID>` (ARN `arn:pinion:sqs::<id>:kafka`). Also `_BROKERS_<ID>` (comma-separated), `_TOPIC_<ID>`, `_SASL_<ID>` (`on`), `_SASL_USERNAME_<ID>`, `_SASL_PASSWORD_<ID>`, `_SASL_MECHANISM_<ID>` (`plain`, `sha256`, `sha512`), `_TLS_<ID>`, `_TLS_SKIP_VERIFY_<ID>`. |
| `PINION_NOTIFY_NATS_ENABLE_<ID>` | `MINIO_NOTIFY_NATS_ENABLE_<ID>` | `on` enables NATS target `<ID>` (ARN `arn:pinion:sqs::<id>:nats`). Also `_ADDRESS_<ID>`, `_SUBJECT_<ID>`, `_USERNAME_<ID>`, `_PASSWORD_<ID>`, `_TOKEN_<ID>`, `_TLS_<ID>`, `_TLS_SKIP_VERIFY_<ID>`, `_JETSTREAM_<ID>` (`on`: wait for the stream's acknowledgement). |
| `PINION_NOTIFY_ELASTICSEARCH_ENABLE_<ID>` | `MINIO_NOTIFY_ELASTICSEARCH_ENABLE_<ID>` | `on` enables Elasticsearch/OpenSearch target `<ID>` (ARN `arn:pinion:sqs::<id>:elasticsearch`). Also `_URL_<ID>`, `_INDEX_<ID>`, `_FORMAT_<ID>` (`namespace` or `access`), `_USERNAME_<ID>`, `_PASSWORD_<ID>`. |
| `PINION_NOTIFY_REDIS_ENABLE_<ID>` | `MINIO_NOTIFY_REDIS_ENABLE_<ID>` | `on` enables Redis target `<ID>` (ARN `...:redis`). Also `_ADDRESS_<ID>`, `_KEY_<ID>`, `_FORMAT_<ID>`, `_USER_<ID>`, `_PASSWORD_<ID>`, `_TLS_<ID>`. |
| `PINION_NOTIFY_POSTGRES_ENABLE_<ID>` | `MINIO_NOTIFY_POSTGRES_ENABLE_<ID>` | `on` enables PostgreSQL target `<ID>` (ARN `...:postgresql`). Also `_CONNECTION_STRING_<ID>`, `_TABLE_<ID>`, `_FORMAT_<ID>`. |
| `PINION_NOTIFY_MQTT_ENABLE_<ID>` | `MINIO_NOTIFY_MQTT_ENABLE_<ID>` | `on` enables MQTT target `<ID>` (ARN `...:mqtt`). Also `_BROKER_<ID>`, `_TOPIC_<ID>`, `_QOS_<ID>`, `_USERNAME_<ID>`, `_PASSWORD_<ID>`, `_KEEP_ALIVE_INTERVAL_<ID>`. |
| `PINION_NOTIFY_AMQP_ENABLE_<ID>` | `MINIO_NOTIFY_AMQP_ENABLE_<ID>` | `on` enables AMQP target `<ID>` (ARN `...:amqp`). Also `_URL_<ID>`, `_EXCHANGE_<ID>`, `_EXCHANGE_TYPE_<ID>`, `_ROUTING_KEY_<ID>`, `_MANDATORY_<ID>`, `_DURABLE_<ID>`, `_AUTO_DELETED_<ID>`, `_INTERNAL_<ID>`, `_NO_WAIT_<ID>`, `_DELIVERY_MODE_<ID>`, `_PUBLISHER_CONFIRMS_<ID>`. |
| `PINION_IDENTITY_OPENID_CONFIG_URL` | `MINIO_IDENTITY_OPENID_CONFIG_URL` | OpenID Connect discovery URL (`https://idp/.well-known/openid-configuration`); enables STS `AssumeRoleWithWebIdentity` and console single sign-on. |
| `PINION_IDENTITY_OPENID_CLIENT_ID` | `MINIO_IDENTITY_OPENID_CLIENT_ID` | Client ID; ID tokens must name it in `aud` (or `azp`). |
| `PINION_IDENTITY_OPENID_CLIENT_SECRET` | `MINIO_IDENTITY_OPENID_CLIENT_SECRET` | Client secret for the console's authorization code exchange (optional for public clients; PKCE is always used). |
| `PINION_IDENTITY_OPENID_CLAIM_NAME` | `MINIO_IDENTITY_OPENID_CLAIM_NAME` | Claim holding policy names (a list or a comma-separated string; default `policy`). Unknown names are ignored; a token with no known policy is refused. |
| `PINION_IDENTITY_OPENID_ROLE_POLICY` | `MINIO_IDENTITY_OPENID_ROLE_POLICY` | Policies (comma-separated) granted to every valid token instead of reading the claim. |
| `PINION_IDENTITY_OPENID_SCOPES` | `MINIO_IDENTITY_OPENID_SCOPES` | Scopes the console requests (default `openid,profile,email`). |
| `PINION_IDENTITY_OPENID_REDIRECT_URI` | `MINIO_IDENTITY_OPENID_REDIRECT_URI` | Console callback URL to register at the provider (default: `<console URL>/api/oidc/callback` from the request). |
| `PINION_IDENTITY_OPENID_USERNAME_CLAIM` | | Claim used as the session name and `${aws:username}` (default `preferred_username`, then `email`, then `sub`). |
| `PINION_PLUGINS_DIR` | | Directory of WASM and gRPC plugins (one sub-directory per plugin with a `pinion-plugin.yaml`); also `--plugins-dir`. See docs/plugins/abi-v1.md. |
| `PINION_KMS_PLUGIN` | | Name of a loaded `kms/v1` plugin that issues the keys of new SSE-S3 and SSE-KMS objects (an external key manager). |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | | OpenTelemetry collector base URL (OTLP/HTTP, e.g. `http://collector:4318`); traces, metrics and the audit log are exported. The standard `OTEL_EXPORTER_OTLP_{TRACES,METRICS,LOGS}_ENDPOINT`, `OTEL_EXPORTER_OTLP_HEADERS`, `OTEL_SERVICE_NAME`, `OTEL_RESOURCE_ATTRIBUTES`, `OTEL_{TRACES,METRICS,LOGS}_EXPORTER=none`, `OTEL_TRACES_SAMPLER(_ARG)` and `OTEL_METRIC_EXPORT_INTERVAL` apply. |
| `PINION_NOTIFY_WEBHOOK_ENABLE_<ID>` | `MINIO_NOTIFY_WEBHOOK_ENABLE_<ID>` | `on` enables webhook target `<ID>` (ARN `arn:pinion:sqs::<id>:webhook`). |
| `PINION_NOTIFY_WEBHOOK_ENDPOINT_<ID>` | `MINIO_NOTIFY_WEBHOOK_ENDPOINT_<ID>` | Webhook URL. |
| `PINION_NOTIFY_WEBHOOK_AUTH_TOKEN_<ID>` | `MINIO_NOTIFY_WEBHOOK_AUTH_TOKEN_<ID>` | Sent as `Authorization: Bearer <token>`. |
| `PINION_HOOK_PUT_ENDPOINT` | | Write hook asked before PUT / copy / multipart create. |
| `PINION_HOOK_PUT_AUTH_TOKEN` | | Bearer token for the hook. |
| `PINION_HOOK_PUT_BUCKETS` / `PINION_HOOK_PUT_PREFIX` | | Limit the hook to bucket patterns / a key prefix. |
| `PINION_HOOK_TIMEOUT` / `PINION_HOOK_FAIL` | | Hook timeout (default `2s`) and `open`/`closed` (default) on failure. |
| `PINION_EVENT_LOG` | | `1` logs every bucket event. |
| `PINION_LOG_LEVEL` / `PINION_LOG_FORMAT` | | `debug`/`info`/`warn`/`error`; `json` for JSON logs. |
| `PINION_CONFIG_DIR` | | CLI configuration directory (default `~/.pinion`). |
| `PINION_HOST_<alias>` | `MC_HOST_<alias>` | Alias as `http(s)://ACCESS_KEY:SECRET_KEY@host:port`. |
