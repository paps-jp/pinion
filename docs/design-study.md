# Pinion：ぱっぷすの S3 互換オブジェクトストレージ 検討書

作成日: 2026-11-28 / 改訂: 2026-11-28（方針反映） / ステータス: 検討ドラフト v2

## 0. 決定事項（v4）

| 項目 | 決定 |
|---|---|
| 目的 | **両方**。まず社内インフラを置き換え、その後に製品・OSS として公開する |
| 想定ユーザー | **初心者**でも迷わず使えること |
| 規模 | 1台から始め、**分散構成へ移行できる**こと（最初から分散を前提に設計する） |
| 重点用途 | **パイプライン**：CI/CD とデータパイプラインの両方。特に**バックアップと冗長性**の課題を製品として解決する（§7.4） |
| 実装方式 | 新規にクリーンルーム実装（MinIO のコードは参照しない）、Go（v1 の推奨を継続） |
| 設計方針 | **AI にも優しく**（AI エージェントの操作、AI ワークロード、AI との共同開発）、**将来を見据えた拡張性**（§8・§9）、**プラグインを作りやすく**（§10） |
| 製品名 | **Pinion（ピニオン）**。英語で「小歯車」。CLI は `pinion`、環境変数は `PINION_*`、設定ファイルは `pinion.yaml`（§17） |
| ライセンス | **`MIT OR Apache-2.0` のデュアルライセンスに決定**（誰でも自由に使えて、フォークしてよい）。本体、SDK、周辺の部品すべて共通（§12） |

## 1. 背景

| 時期 | MinIO の動き |
|---|---|
| 2025-05 | Community 版の Web Console から管理機能を削除 |
| 2025-10 | Community 版のバイナリと Docker イメージの配布を停止（ソースのみ） |
| 2025-12 | GitHub で maintenance mode を宣言 |
| 2026-02 / 04 | リポジトリをアーカイブ（4/25 に再アーカイブされ read-only） |
| 2026 | 最終版に CVE が出ているが、修正は商用版 AIStor にしか入っていない |

MinIO が担っていた「**単一バイナリで手軽に使える S3**」の枠が空いた。Ceph は大規模で汎用的な基盤で、この枠を埋める道具ではない（§3）。

## 2. 製品の位置づけ

> **「1 台で 1 分で動き、そのまま分散構成へ育てられる S3。CI でも本番でも同じバイナリ」**

- MinIO の手軽さと互換性（環境変数・CLI・`mc`）を引き継ぐ。
- MinIO の弱点を製品の売りにする。
  - 分散構成を最初から台数込みで決めなければならない → 後からノードを追加できる
  - 運用の情報が英語しかない → 日本語の UI とドキュメント
  - CI 向けの機能が少ない → パイプライン向け機能を標準搭載
- Ceph とは競わない。PB 級の基盤や、ブロック・ファイルが必要な用途は Ceph に任せる。

## 3. 参考：MinIO と Ceph の違い（要約）

| 観点 | MinIO | Ceph |
|---|---|---|
| 提供するもの | オブジェクト（S3）専用 | ブロック・ファイル・オブジェクトを一つの基盤で |
| 構成 | Go の単一バイナリで、全ノードが同じ役割 | MON、MGR、OSD、MDS、RGW など複数のデーモン |
| 拡張 | サーバープール単位で追加 | OSD 単位で追加し、自動で再配置 |
| 運用の難しさ | 低い | 高い（専任者が必要） |
| 最小構成 | 1 ノード、1 ディスク | 実用には 3 ノード以上 |
| 現状 | Community 版はアーカイブ済み | Ceph Foundation のもとで開発が活発 |

**Pinion は MinIO の側（手軽さ）に立ちつつ、拡張のしやすさは Ceph の良いところを取り入れる。**

## 4. 「MinIO 互換」の範囲

| 層 | 内容 | 対応 |
|---|---|---|
| L1 S3 API | SigV4、Object と Bucket の基本操作、ListObjectsV2、Multipart、Presigned、Versioning、Lifecycle、CORS、Policy、Object Lock、SSE | 必須 |
| L2 運用インターフェース | `MINIO_ROOT_USER` などの環境変数、`server /data{1...4}` 形式の引数、health と metrics の URL、ポート 9000/9001 | 必須。`MINIO_*` は `PINION_*` の別名として受け付ける |
| L3 管理 API | `mc admin`（`/minio/admin/v3/*`）の主要部分 | 段階的に対応 |
| L4 ディスク上の形式 | `xl.meta` など | 対応しない。移行は `pinion migrate`（mirror のラッパー）で行う |

## 5. 初心者向けの設計

### 5.1 最初の 1 分

```console
$ pinion server
✔ データディレクトリ: ~/.pinion/data
✔ 管理者ユーザーを生成しました: admin / <ランダム>（~/.pinion/credentials に保存）
✔ S3 API   : http://localhost:9000
✔ Console  : http://localhost:9001  ← ブラウザで開いてください
次のステップ: pinion mb local/my-bucket
```

- **引数なしで起動できる**。安全な初期値を使い、認証情報は自動生成する。固定の既定パスワードは使わない（CI 用の dev モードだけは例外）。
- **サーバーとクライアントを 1 つのバイナリにする**：`pinion server` / `pinion mb` / `pinion cp` / `pinion ls` / `pinion admin` など。別のツールを入れなくても、一通りの操作ができる。
- **Windows・macOS・Linux でネイティブに動く**。インストールは winget、Homebrew、apt、Docker から選べる。

### 5.2 わかりやすい操作支援

- **エラーにヒントを付ける**。例：`SignatureDoesNotMatch` のときに「クライアントの時計が 5 分以上ずれています」「path-style の設定を確認してください」のような原因候補を返す（レスポンスヘッダーとログに出す）。
- **`pinion doctor`**：ディスク、時刻同期、ポート、TLS、権限、ノード間の通信をまとめて診断する。
- **Console**：
  - 日本語と英語に対応し、初回はセットアップウィザードを表示する
  - 「あと何台・何ディスク壊れても大丈夫か」を図で示す
  - バケット作成時に用途テンプレートを選べる：CI 成果物（30 日で自動削除）、バックアップ（バージョニングとロック）、静的配信、データレイク
- **ドキュメントは日本語を先に書く**。概念（バケット、ポリシー、イレイジャーコーディング）の図解を充実させる。

## 6. 分散を前提にした設計

### 6.1 原則：単一ノードは「1 ノードのクラスタ」

1 台構成と分散構成で**コードもデータ形式も同じ**にする。こうすれば、初心者が 1 台で始めた環境を、データを移行せずにそのままクラスタへ広げられる。

```console
# 1台目（既存の単一ノード）
$ pinion cluster init                # 参加用トークンを表示
# 2台目以降
$ pinion server --join https://node1:9000 --token <TOKEN>
# MinIO 形式の一括指定も互換のため受け付ける
$ pinion server http://node{1...4}/data{1...4}
```

### 6.2 構成要素

```
Cluster
 ├ クラスタのメタデータ（小規模・強い整合性）: 組み込み Raft
 │    ノードの参加状況、バケット設定、IAM、ポリシー、設定
 │    ※ 1ノードなら 1 メンバーの Raft。投票メンバーは 3〜5、それ以外は learner
 └ Pool（拡張の単位）
     └ Erasure Set（ドライブのグループ。1ドライブなら EC なし）
         ├ オブジェクトのデータとメタデータ（同じ Set に置き、一元的なメタデータ DB は持たない）
         └ ドライブごとの一覧用インデックス（Pebble。データから作り直せる）
```

| 設計判断 | 理由 |
|---|---|
| クラスタのメタデータだけ Raft で管理する | IAM やバケット設定は強い整合性が必要だが量は少ない。オブジェクトのメタデータまで Raft に載せると性能が頭打ちになる |
| 置き場所は `hash(bucket/key)` で Set を決める | 中央のメタデータサーバーが不要で、そこがボトルネックにも単一障害点にもならない |
| Pool を追加したら重み付きで配置し、裏で再配置する | MinIO の「追加しても既存データは移らない」問題を解消する |
| ノード間は内部 RPC（gRPC）で通信し、参加時に mTLS 証明書を自動発行する | 初心者が証明書を手作業で配らなくて済む |
| 一覧取得は Set ごとのインデックスをマージする | ディレクトリを走査する方式より ListObjectsV2 が速く安定する |

### 6.3 分散を学べる・試せる仕組み

- **`pinion dev --nodes 4 --drives 4`**：1 プロセスの中で仮想的な 4 ノード × 4 ドライブのクラスタを立ち上げる。
- **`pinion chaos kill-drive node2/d3`**：障害を注入し、Heal（自動修復）の様子を Console で見られる。
- CI での耐障害テストと、初心者の学習の両方に使える。

## 7. パイプライン向けの設計

### 7.1 CI/CD 用途（テスト用ストレージ、成果物置き場）

| 機能 | 内容 |
|---|---|
| **dev モード** | `pinion server --dev`。インメモリまたは一時ディレクトリを使い、終了時に破棄する。起動は 100ms 未満が目標 |
| **起動時の初期化** | `PINION_BUCKETS=artifacts,cache` でバケットを自動作成し、`--seed ./fixtures` でテストデータを投入する |
| **起動待ち** | `pinion wait --ready http://localhost:9000`。`/minio/health/ready` 互換のエンドポイントも用意する |
| **小さいイメージ** | distroless ベースで 30MB 未満を目標。マルチアーキテクチャ（amd64/arm64） |
| **CI 連携** | GitHub Actions の `setup-pinion` アクションと service container の例、GitLab CI のテンプレート |
| **Testcontainers** | Go、Java、Python、Node 向けのモジュールを公式に提供する |
| **成果物の保持** | ライフサイクルのテンプレート（例：`ci/` 配下は 14 日で削除）、マルチパートの中断分を自動で掃除 |
| **キャッシュとしての利用** | 条件付き書き込み（`If-None-Match: *`）で重複アップロードを避け、Presigned URL でジョブ間に受け渡す |

### 7.2 データパイプライン用途（ETL、取り込み）

| 機能 | 内容 |
|---|---|
| **バケット通知** | S3 と MinIO の両方と互換のイベント JSON を Webhook、NATS、Kafka、Redis、AMQP に送る。確実に届けるための再送キューと DLQ を持つ |
| **イベントの再送** | `pinion events replay --since 1h`。失敗した下流処理をやり直せる |
| **整合性** | 強い read-after-write 整合性、チェックサム（CRC32C/SHA256）、ETag の保証 |
| **大きなファイル** | 並列マルチパート、Range GET、`pinion cp --parallel` |
| **連携** | DuckDB、Spark、Trino、Iceberg、Airflow、dbt など S3 クライアント経由の動作確認を、互換テストの対象に入れる |

### 7.3 宣言的な設定（GitOps）

```yaml
# pinion.yaml
buckets:
  - name: artifacts
    lifecycle: { expire_days: 14, prefix: "ci/" }
  - name: datalake
    versioning: true
    notify: [{ target: kafka-main, events: ["s3:ObjectCreated:*"] }]
users:
  - name: ci-bot
    policy: readwrite:artifacts
```

- `pinion apply -f pinion.yaml` を冪等にし、`pinion diff` で差分を事前に確認できるようにする。
- CI でも本番でも同じ設定ファイルで再現できる。初心者にとっての「正解の設定例」の役割も持つ。
- 将来は Terraform プロバイダーと Helm チャートも用意する。

### 7.4 パイプラインの課題：バックアップと冗長性

#### 前提：冗長性はバックアップの代わりにならない

| 起きること | 冗長性（EC・複数ノード）で守れるか | バックアップ（別の場所・別の世代）で守れるか |
|---|---|---|
| ディスクやノードの故障 | ○ | ○ |
| 誤削除、パイプラインのバグによる上書き | ×（壊れた状態がそのまま全コピーに広がる） | ○ |
| ランサムウェア、認証情報の漏洩 | × | ○（書き換えできないコピーがある場合） |
| 拠点の障害（火災、停電） | × | ○（別の拠点にコピーがある場合） |

初心者はこの 2 つを混同しやすい。**Pinion は製品側でこの違いを見せて、足りない対策を案内する**。

#### 課題と対策

| # | 課題 | Pinion の対策 |
|---|---|---|
| 1 | **単一ノードには冗長性がない**ことに気づかない | `pinion status` と Console に**保護レベル**を常に表示する（下表）。レベル 0 なら警告を出し、次に取るべき手順を案内する |
| 2 | **誤削除や ETL の失敗で壊れたデータが残る** | **ゴミ箱**：Versioning と、古いバージョンを N 日後に消すライフサイクルを組み合わせたプリセット。バケット作成時は既定で有効にする。`pinion restore <bucket> --at 2026-11-01T09:00` で**指定した時刻の状態に巻き戻す**（パイプライン 1 回分のやり直しに使える） |
| 3 | **別拠点へのバックアップが面倒** | `pinion replicate add <bucket> --to s3://...`：任意の S3（別の Pinion、R2、AWS S3、MinIO）へ一方向の非同期レプリケーションを行う。遅延と失敗件数を metrics とアラートで監視する |
| 4 | **ランサムウェアや認証情報の漏洩でバックアップまで消される** | Object Lock（Governance/Compliance）のプリセットを用意する。バックアップジョブ用の**書き込み専用ポリシー**（削除権限なし）をテンプレートとして提供する |
| 5 | **Pinion 自体の設定（IAM、ポリシー、バケット設定）を失う** | クラスタのメタデータを定期的に自動エクスポートする（`pinion admin backup-config`。暗号化して別のバケットか外部 S3 に保存）。`pinion.yaml` で設定そのものも再現できる |
| 6 | **バックアップから戻せるか確かめていない** | `pinion verify`：bitrot を検出するスクラブと、レプリカの整合性確認。`pinion restore --dry-run` で復元の予行演習ができるようにする |
| 7 | **パイプラインが途中で失敗して、書きかけのデータが混ざる** | 推奨パターンを文書にまとめる：一時 prefix に書き、最後にマニフェストを書いて確定する。Iceberg や Delta を使うならそちらに任せる。条件付き書き込みで二重実行を防ぎ、中断されたマルチパートは自動で掃除する |
| 8 | **バックアップ先として使うツールとの相性** | restic、Velero、pgBackRest、WAL-G、Kopia、rclone、Veeam（S3 互換）を互換テストの対象にする |

#### 保護レベルの表示

| レベル | 構成 | 守れるもの | 表示 |
|---|---|---|---|
| 0 | 1 ノード、1 ドライブ | なし | ⚠ 赤 |
| 1 | 1 ノード、複数ドライブの EC | ディスクの故障 | 黄 |
| 2 | 複数ノードの EC | ディスクとノードの故障 | 緑 |
| 3 | レベル 1〜2 + ゴミ箱 + 別拠点へのレプリケーション | 上記 + 誤削除 + 拠点の障害 | 緑 ✔ |
| 4 | レベル 3 + 書き換えできないコピー（Object Lock） | 上記 + ランサムウェア | 緑 ✔✔（3-2-1 ルールを満たす） |

Console では「今のレベル → 次のレベルに上げる手順」を 1 画面で案内する。初心者向けの目玉機能にする。

## 8. AI にも優しい設計

「AI に優しい」には 3 つの方向がある。**(A) AI エージェントが安全に操作できること**、**(B) AI ワークロードを快適に処理できること**、**(C) AI と一緒に開発しやすいコードベースであること**。

### 8.1 (A) AI エージェントが安全に操作できる

AI エージェントがストレージを操作するのが当たり前になりつつある。**人間向けの使いやすさと機械向けの扱いやすさを両立させる**。

| 機能 | 内容 |
|---|---|
| **組み込み MCP サーバー** | `pinion mcp`（stdio）と `/mcp`（Streamable HTTP）。提供するツールの例：バケット一覧、オブジェクトの情報取得、メタデータ検索、Presigned URL の発行、保護レベルの確認、`doctor`。**既定は読み取り専用**で、書き込み系は管理者が明示的に有効にした場合だけ使える |
| **機械が読める出力** | すべての CLI に `--output json` を付ける。JSON の形は互換性を守り、終了コードも文書化する |
| **構造化エラー** | エラーコードを固定し、`hint`（原因の候補）と `docs_url` を付ける。S3 の XML エラーに加えて `x-pinion-hint` ヘッダーでも返す。AI でも人間でも自力で対処しやすくなる |
| **実行前の確認** | 破壊的な操作には必ず `--dry-run` と `--plan` を用意する。`pinion apply` は plan を確認してから apply する 2 段階方式（Terraform と同じ考え方） |
| **エージェント専用の認証情報** | 有効期限の短いトークン（STS）。ポリシーのテンプレートを用意する：`agent-readonly`、`agent-sandbox`（特定 prefix にだけ書ける、削除はできない）。レート制限も付ける |
| **取り消せる操作** | ゴミ箱と `pinion restore --at`（§7.4）で、AI が誤操作しても元に戻せる |
| **監査** | どのエージェントのどのセッションが何をしたかを記録する（User-Agent や `x-pinion-agent-session` で識別）。OpenTelemetry で出力する |
| **AI が読みやすいドキュメント** | `llms.txt` を公開し、全ドキュメントを Markdown で配信する。Admin API は OpenAPI 3.1、`pinion.yaml` は JSON Schema で定義する（エディタや AI の補完にも効く） |

### 8.2 (B) AI ワークロードに強い

| 用途 | 対応 |
|---|---|
| 学習データ、チェックポイント | 大きなオブジェクトの読み書きを速くする（並列マルチパート、Range 読み込み）。チェックポイントのように一度に大量に書き込む処理にも耐えるようにする。古い世代はライフサイクルで自動整理する |
| モデルの成果物 | 将来は、同じ内容のブロックを重複して保存しない仕組み（コンテンツアドレス）を入れる。同じ重みを持つモデルの派生版が多くても容量を食わない |
| RAG、データ準備 | イベント通知で埋め込み生成のパイプラインを起動する（§7.2）。オブジェクトのタグとメタデータを充実させる |
| **メタデータ検索** | `pinion search 'tag.project=x AND size>1GB AND modified>7d'` のように検索できるようにする。Set ごとの一覧用インデックスを拡張して実現する |
| ベクトル | 将来は **AWS S3 Vectors 互換の API** に対応する。インデックス部分は差し替えられる設計にしておく |
| テーブル | 将来は **Iceberg REST Catalog**（S3 Tables 相当）に対応する |
| 分析 | AWS が新規受付を止めた S3 Select は実装しない。代わりに DuckDB、Trino、Spark との連携を互換テストの対象にする |

### 8.3 (C) AI と一緒に開発しやすいコードベース

- リポジトリに `AGENTS.md` と `CLAUDE.md` を置き、設計の原則、モジュールの境界、テストの実行方法を書いておく。
- API ごとに仕様を `docs/spec/*.md` に置く（AWS の公開ドキュメントを根拠にする）。s3-tests を実行できる仕様書として CI で回す。
- ユニットテストは 1 分以内に終わるようにする。golden テストで、XML レスポンスとエラー形式が変わっていないことを確かめる。
- **クリーンルームの原則は AI にも適用する**：AI のコーディングエージェントに MinIO のソース（AGPL）を読ませない。設定でアクセスを遮断し、レビューで確認する。

## 9. 将来を見据えた設計

| 領域 | 方針 |
|---|---|
| **データ形式の版管理** | ディスク上の形式すべてに版番号を付ける。古い版も読めるようにし、ローリングアップグレード（無停止での更新）を保証する。形式の仕様は公開する（ロックインしない） |
| **API の層を分ける** | Pinion 独自の管理 API は `/pinion/admin/v1`。MinIO 互換（`/minio/admin/v3`）は**別の互換層**として実装し、本体と切り離して保守する |
| **拡張点** | 主要な機能を差し替えられる拡張点として設計し、プラグインで機能を足せるようにする（詳細は §10） |
| **S3 の進化への追従** | AWS の更新履歴を定期的に追う（条件付き書き込み、既定のチェックサム、Vectors、Tables など）。リリースごとに互換表を公開する |
| **ハードウェア** | arm64 を正式にサポートする。NVMe と HDD の階層化に加え、外部 S3 を低温層（ほとんど使わないデータの置き場）として使えるようにする。将来は RDMA と GPUDirect Storage を検討する |
| **セキュリティ** | TLS 1.3、耐量子暗号を組み合わせた鍵交換（Go 標準の X25519MLKEM768）。SBOM、Sigstore（cosign）による署名付きリリース、SLSA の来歴証明、再現可能なビルド |
| **観測性** | OpenTelemetry（トレース、メトリクス、ログ）を標準にする。Prometheus 互換の出力も続ける |
| **設定** | `pinion.yaml` に版番号を付け、JSON Schema で定義する。`pinion migrate-config` で新しい版へ自動変換する |
| **ガバナンス** | 寛容型ライセンスにし、ライセンスを変えないことを明記する。将来は財団への移管も選択肢に入れる（§12） |

## 10. プラグインを作りやすい設計

### 10.1 原則

1. **本体は小さく、標準機能もプラグインの仕組みの上に作る**。Webhook や Kafka への通知、OIDC、ディスクへの保存なども、外部の開発者と同じ拡張 API の上に実装する（自分たちで使って API の質を確かめる）。
2. **作り方は 4 段階から選べる**。初心者は HTTP だけで作れ、上級者は高速な方式も選べる。
3. **契約（インターフェース）を先に決める**。拡張点ごとに Protocol Buffers（WASM 向けには WIT）で版付きの契約を定義し、どの方式で作っても同じ契約に従う。
4. **安全が既定**。権限を宣言し、サンドボックスで動かし、タイムアウトを設ける。署名も検証する。

### 10.2 拡張点

| 拡張点 | 例 | 主な作り方 |
|---|---|---|
| **フック**（リクエストの前後） | 入力の検証、容量制限、命名規則のチェック、独自の監査 | WASM / Webhook |
| **オブジェクトの変換**（S3 Object Lambda 相当） | 画像のサムネイル、個人情報のマスク、圧縮、形式の変換、ウイルス検査 | WASM / Webhook |
| **イベントの送り先** | Slack、Teams、独自のキュー、SaaS | WASM / gRPC / Webhook |
| **メタデータの抽出とインデックス** | EXIF、PDF のテキスト、RAG 用の埋め込み生成 → `pinion search` の対象にする | WASM / gRPC |
| **認証・認可** | 独自の IdP、OPA などの外部ポリシー判定 | gRPC / Webhook |
| **KMS** | Vault、クラウドの KMS、HSM | gRPC |
| **保存先（バックエンド）** | 外部 S3、NAS、テープ、独自のハードウェア | gRPC / Go に組み込み |
| **CLI のサブコマンド** | `pinion foo`（PATH にある `pinion-foo` を呼ぶ。git や kubectl と同じ方式） | 任意の実行ファイル |
| **MCP ツール** | AI エージェント向けの独自ツール（§8.1） | WASM / gRPC |
| **Console の拡張** | 独自の画面やパネル | Web Components |
| **定期ジョブ** | レポート作成、独自のライフサイクル処理 | WASM / gRPC |

### 10.3 4 段階の作り方

| 方式 | 向いている用途 | 長所 | 短所 |
|---|---|---|---|
| **① Webhook（HTTP）** | まず試したいとき、既存のサーバーとつなぐとき | SDK がいらない。どの言語でも作れる。初心者向け | ネットワークの遅延がかかる。別にサーバーを運用する必要がある |
| **② WASM（推奨）** | フック、変換、イベント処理 | **Pinion のプロセス内で安全に動く**（wazero を使うので cgo は不要）。同じ `.wasm` が Windows、Linux、arm64 で動く。Rust、Go、TypeScript、Python で書ける | 重いネイティブライブラリは使えない |
| **③ gRPC（別プロセス）** | 保存先、KMS、IdP、重い処理 | 任意の言語とライブラリが使える。プラグインが落ちても Pinion 本体は落ちない | 配布と運用がやや重い |
| **④ Go に組み込み** | 本体の開発、独自ディストリビューション | 最も速い。`pinion build --with github.com/foo/bar` で独自のバイナリを作れる（Caddy の xcaddy と同じ方式） | Go 限定で、ビルドが必要 |

### 10.4 開発者体験

```console
$ pinion plugin new thumbnail --type transform --lang rust   # ひな形を生成（AGENTS.md 付き）
$ pinion plugin dev                                          # pinion dev に読み込み、保存するたびに再読み込み
$ pinion plugin test                                         # 拡張点ごとの適合テストとサンプルデータで検証
$ pinion plugin publish ghcr.io/me/thumbnail:1.0.0           # OCI レジストリに署名付きで公開
```

- **SDK**：Go、Rust、TypeScript、Python。ライセンスは本体と同じ（§12）。
- **適合テスト**：拡張点ごとに用意し、通ればその拡張点の契約を満たしていると保証できる。
- **AI でも作りやすくする**：ひな形に `AGENTS.md`、マニフェストの JSON Schema、サンプルを含める。「AI に頼めばプラグインができる」状態を目指す（§8.3）。
- **サンプル集**：サムネイル、個人情報のマスク、Slack 通知、ウイルス検査、埋め込み生成など、公式の例を 10 個程度用意する。

### 10.5 マニフェストと権限

```yaml
# pinion-plugin.yaml
name: thumbnail
version: 1.0.0
api: transform/v1            # 拡張点と契約の版
runtime: wasm
permissions:
  buckets: ["images/*"]      # 触れてよい範囲
  network: []                # 外部通信は禁止（許可する場合はホストを列挙）
  secrets: []
limits: { memory: 64MiB, timeout: 2s }
on_error: fail-open          # 失敗したとき：fail-open（処理を続ける）か fail-closed（拒否する）
```

### 10.6 配布と運用

| 項目 | 方針 |
|---|---|
| 配布 | **OCI レジストリ**（ghcr.io など）に置き、cosign で署名する。`pinion plugin install` で署名を検証してから入れる |
| 導入 | `pinion.yaml` に digest を固定して書き、GitOps で再現できるようにする（§7.3） |
| 分散構成 | プラグインの設定はクラスタのメタデータ（Raft）で管理し、**全ノードへ自動で配る**。ノードごとに版がずれていれば検出する |
| 観測 | プラグインごとのメトリクス、トレース、エラー率。連続して失敗したら一時的に呼び出しを止める |
| 互換性 | 契約は semver で版を管理する。古い版も、少なくとも 2 メジャーバージョンの間は動かす。新しい拡張点はまず `experimental` として出す |
| カタログ | 将来は公式のプラグインカタログを作る。Console から検索して導入できるようにする |

## 11. アーキテクチャ全体

```
                 ┌──────────────── Pinion（単一バイナリ）────────────────┐
 aws-cli / SDK ─►│ S3 API :9000                                      │
 mc / pinion CLI│  ├ ルーター（path / virtual-host）                  │
 DuckDB/Spark   │  ├ 認証：SigV4 / Presigned / aws-chunked / checksum │
                │  ├ 認可：IAM ポリシー評価                           │
                │  ├ Admin API（mc admin 互換層 + pinion 独自 v1）        │
                │  ├ Agent API：MCP サーバー（stdio / HTTP）/ OpenAPI │
                │  ├ STS（AssumeRole / WebIdentity）・OIDC           │
                │  └ health / metrics（Prometheus・OTLP）/ events    │
                │ Plugin Host：WASM（自作インタプリタ）/ gRPC / Webhook / CLI │
                │ Cluster 層：Raft（自作。メンバー・IAM・設定・承認） │
                │ Object 層：Pool → Erasure Set → Drive               │
                │  └ backend：disk（1 ドライブ）/ EC（Reed–Solomon）  │
                │ 内部 RPC：gRPC 互換（HTTP/2 + 自作 protobuf）+ 自動 mTLS │
                └──────────── Console :9001（日本語 / 英語）──────────┘
```

**本体は標準ライブラリだけで作る（P2 で決定）。** 当初は wazero（WASM）、hashicorp/raft または etcd/raft、grpc-go を使う想定だったが、依存を持たない方針（AGENTS.md）を守るため、次の部品を自作した。いずれも公開仕様に基づき、外部の実装と相互に通信できることを確かめている。

| 部品 | 中身 | 検証 |
|---|---|---|
| Reed–Solomon（`internal/erasure`） | GF(2^8)、系統化した Vandermonde 行列、ブロックごとの SHA-256 | 欠けるシャードの全組み合わせの性質テスト |
| Raft（`internal/raft`） | PreVote、CheckQuorum、1 台ずつのメンバー変更、learner、スナップショット | 分断・再起動を混ぜた決定的なシミュレーション、複数プロセスのクラスタ |
| protobuf と gRPC（`internal/proto`・`internal/rpc`） | 手書きの符号化、HTTP/2（h2c / TLS）上の gRPC フレームと trailers | Node.js の `http2`（SDK）とのプラグイン通信 |
| WASM（`internal/wasm`） | WebAssembly 2.0 のデコーダー・検証・インタプリタ、WASI preview 1 の一部 | 公式の core テストスイート、Go（wasip1）・Rust・AssemblyScript のモジュール |
| Kafka・NATS・OTLP のクライアント | RecordBatch v2・SASL／JetStream の受領確認／OTLP/HTTP protobuf | Docker の本物の Kafka 3.9、NATS 2.10、OpenTelemetry Collector |
| OIDC と STS | JWKS、JWS（RSA・ECDSA・Ed25519）、ステートレスな一時的な鍵 | テスト用の IdP、minio-go と AWS SDK の STS クライアント |

## 12. ライセンスと公開方針

| 選択肢 | 長所 | 短所 |
|---|---|---|
| **`MIT OR Apache-2.0`（推奨）** | 利用者が好きな方を選べる。MIT の単純さと Apache-2.0 の特許許諾を両立できる。Rust の世界で標準的に使われる形式 | ライセンスファイルが 2 つになる |
| Apache-2.0 | 企業の CI に導入されやすい。法務で止まらず、初心者や中小企業に広まりやすい | クラウド事業者にそのまま使われうる |
| MIT | 最も短く単純。GPLv2 とも組み合わせられる | 特許の許諾と商標についての条項がない。周辺の小さな部品向き |
| AGPLv3 | ただ乗りを防げる | 企業の法務で導入が止まりやすい。MinIO と同じ問題を抱える |

- **方針：誰でも自由に使えて、フォークしてよい。** **`MIT OR Apache-2.0` に決定**。本体も周辺の部品（SDK、GitHub Action、Testcontainers モジュール）も同じ形式にそろえる。リポジトリには `LICENSE-MIT` と `LICENSE-APACHE` を置き、各ファイルの冒頭には `SPDX-License-Identifier: MIT OR Apache-2.0` を書く。貢献も両方のライセンスで受け付ける（DCO）。
- **すべての機能を OSS にする**（有料版だけの機能は作らない）。収益は商用サポート、長期サポート版、マネージドサービスで得る。クラウド事業者がそのまま使うことも許容する。
- **フォークは歓迎するが、名前は守る**。製品名とロゴは商標とし、商標の使用方針を公開する。フォークを配布する場合は別の名前にしてもらう（Apache-2.0 も商標の使用は許諾していない）。
- **MinIO の教訓を活かす**：「後からライセンスを変えない・機能を削らない」とガバナンス文書に明記して信頼を得る。貢献は CLA ではなく DCO で受け付ける。
- 実装では MinIO の AGPL コードを参照しない。根拠は AWS の公開仕様と外から見た挙動に限る。
- 製品名に「MinIO」は使わない。

## 13. フェーズ計画（目安。2〜3 名で開発する想定）

> **進捗（2026-11-29）**：P0・P1・P2 を実装し、テストが通過済み（`v1.0.0-rc.1`）。対応している範囲は README.md、S3 互換性の詳細は docs/compat.md を参照。
> - **P2 で実装したもの**：マルチドライブの EC（形式 v3）、heal・`verify`・chaos、分散構成（内部 RPC、分散ロック、Raft、`cluster init/join`、`dev --nodes`）、Object Lock、SSE（SSE-S3・SSE-KMS・SSE-C と組み込み KMS）、外部 S3 への一方向レプリケーションと保護レベル 3・4、Kafka・NATS への通知と OpenTelemetry、OIDC と STS、メタデータ検索、MCP の書き込み操作（人の承認付き）と MCP over HTTP、WASM と gRPC のプラグイン（外部 KMS を含む）、Go・TypeScript・Rust の SDK と `pinion plugin new/dev/test`、POST Object。
> - **P2 で計画から変えたこと**：Raft・gRPC・WASM などを外部ライブラリではなく自作した（§11）。`mc admin` 互換は引き続き法務の確認待ち。IAM の複製は、ノードをまたいだ同時の変更を検出して再実行する方式にした。
> - **P1 で実装したもの**：Versioning（メタデータ v2、`migrate --versions all`）、IAM（ユーザー・グループ・ポリシー・サービスアカウント、暗号化保存）とバケットポリシー、Pinion 独自の管理 API（`/pinion/admin/v1`、OpenAPI 3.1）と `pinion admin`、`backup-config`、Lifecycle とゴミ箱・`pinion restore --at`・保護レベル、CORS、TLS、Prometheus メトリクス、`pinion doctor`、`pinion apply`/`diff`、Webhook 通知（永続キュー・DLQ・replay）、Webhook フック、CLI プラグインとマニフェスト、MCP サーバー（既定は読み取り専用）、llms.txt とリファレンス、Web Console（日本語・英語、ウィザード付き）、Testcontainers モジュール、リリース用ワークフロー。
> - **計画から変えたこと**：`mc admin` 互換は法務の確認後に回し、Pinion 独自の管理 API を先に作った。`pinion restore --at` は P2 の予定だったが P1 で実装した。
> - **まだできていないこと**：コンテナイメージと GitHub リリースの公開（タグを打つと `release.yml` が実行される。公開はリポジトリの公開設定と合わせて判断する）、インメモリ方式のバックエンド、Lifecycle の Transition。

| Phase | 期間 | 範囲 | 到達点 |
|---|---|---|---|
| **P0** | 約 2 ヶ月 | 単一ノード、S3 の基本操作、Multipart、Presigned、SigV4（chunked とチェックサムを含む）、**dev モードとバケット自動作成、`pinion` CLI の基本、`pinion wait`、Docker イメージ、GitHub Action**。**Cluster/Pool/Set のデータモデルはこの段階で確定する**。**`--output json` と構造化エラー、データ形式の版管理、AGENTS.md**、**拡張点の interface を定義し、標準機能もその上に実装する** | **社内 CI の MinIO を置き換えられる** |
| **P1** | +3 ヶ月 | IAM、`mc admin` の主要部分、Versioning、Lifecycle、CORS、Policy、TLS、metrics、**Console（日本語・ウィザード）、Webhook 通知、`pinion apply`、Testcontainers、`pinion doctor`**、**ゴミ箱、保護レベルの表示、`backup-config`**、**MCP サーバー（読み取り専用）、OpenAPI、llms.txt、エージェント用ポリシー**、**Webhook フック、CLI プラグイン（`pinion-xxx`）、マニフェスト形式** | 社内本番（単一ノード）に導入、**OSS α 版を公開** |
| **P2** | +4〜6 ヶ月 | マルチドライブの EC、Heal、**`cluster init/join`（Raft）、`pinion dev --nodes`、chaos 機能**、Object Lock、SSE、Kafka と NATS への通知、OIDC、**外部 S3 への一方向レプリケーション、`pinion restore --at`、`pinion verify`**、**メタデータ検索、MCP の書き込み操作（承認付き）、OpenTelemetry**、**WASM ランタイム、gRPC プラグイン、SDK（Go/Rust/TS）、`pinion plugin new/dev/test`** | **OSS 1.0**、社内で分散構成を運用、保護レベル 4 に到達 |
| P3 | 未定 | Pool の追加と再配置、双方向のバケットレプリケーション、サイトレプリケーション、Terraform プロバイダー、商用サポート、**S3 Vectors 互換、Iceberg REST Catalog、階層化、重複排除、OCI でのプラグイン配布と署名、プラグインカタログ、Console の拡張、カスタムビルド（`pinion build --with`）** | 製品化 |

## 14. 互換性と品質の検証

- **ceph/s3-tests** の通過率を KPI にする。**minio/mint** でクライアント互換を確認する。
- MinIO と Pinion に同じリクエストを送ってレスポンスを比べる差分テストを CI に入れる。
- パイプラインのシナリオテスト：GitHub Actions、GitLab CI、Testcontainers、DuckDB、Spark、Airflow、Velero、Loki、Thanos。
- 分散の品質：`pinion chaos` による障害注入、電源断の再現試験、Jepsen 的な整合性検証。
- 性能：`minio/warp` で比較する。

## 15. リスク

| リスク | 対策 |
|---|---|
| S3 互換の細部に終わりがない | 対象のクライアントと用途を固定し、s3-tests の通過率で範囲を管理する |
| 分散の実装が難しい（Raft、再配置） | P0 で分散対応のデータモデルだけ確定し、実装は P2 以降。依存を持たない方針のため Raft は自作し（§11）、分断・再起動を混ぜた決定的なシミュレーション、複数ノードの障害シナリオ（CI）、同時の IAM 変更の試験で守る。再配置（Pool の追加）は P3 |
| 自作した部品（Raft、WASM、各種プロトコル）の不具合 | 公開仕様の公式テスト（WebAssembly の core テストスイート、AWS の SigV4 テストベクター）と、本物の実装（Kafka、NATS、OpenTelemetry Collector、Node.js の http2、minio-go、AWS SDK）との相互接続試験を CI と手順書に入れる |
| データ破損 | bitrot ハッシュ、fsync の方針、クラッシュ試験 |
| 利用者が冗長性をバックアップと誤解する | 保護レベルを常に表示し、レベル 0〜1 では警告して手順を案内する（§7.4） |
| ゴミ箱を既定で有効にすると容量が増える | 保持日数の既定値を短めにし（例：7 日）、Console に容量の内訳（現行版と旧版）を表示する |
| AI エージェントが誤操作する、または暴走する | MCP は既定で読み取り専用にする。エージェント用の認証情報では削除できないようにし、レート制限を付ける。dry-run と plan を必須にし、ゴミ箱で元に戻せるようにする |
| AI のコーディングエージェントを通じて AGPL のコードが混入する | エージェントから MinIO のソースへのアクセスを遮断する。生成されたコードにライセンススキャンをかける |
| 新しい AI 機能（Vectors、Tables）を追いかけすぎる | 本体（S3 互換と堅牢性）を優先する。AI 向けの機能は拡張点の裏に実装し、需要が見えてから着手する |
| 拡張 API の互換性を保ち続ける負担 | 拡張点の数を絞り、新しいものは `experimental` から始める。契約を先に定義して適合テストで守る |
| 第三者のプラグインが悪さをする、脆弱性を持ち込む | 署名を検証し、権限は宣言制にする。WASM のサンドボックス、メモリと時間の上限、外部通信は既定で禁止 |
| プラグインで性能が落ちる | フックや変換はバケットや prefix の単位で明示的に有効にした場合だけ動かす。ストリーミング処理の API を用意し、失敗が続いたら呼び出しを止める |
| 初心者向けを優先して安全性が落ちる | 既定値は安全側に倒し、dev モードだけを例外として明示する |
| OSS 運営の負担 | ガバナンス文書を整え、Issue テンプレートと日本語・英語のコミュニティを用意する |

## 16. 未決事項

1. **商標などの正式な調査**：製品名は Pinion に決定（§17）。公開する前に、商標、パッケージ名、ドメイン、GitHub の組織名を正式に調べて押さえる。
2. **体制**：開発人数と、P0 の着手時期。
3. **社内の現状把握**：今の MinIO の使い方（台数、容量、`mc admin` のどのコマンドを使っているか、CI での使い方）を洗い出す。

## 17. 製品名（決定：Pinion）

### 17.0 決定

| 項目 | 内容 |
|---|---|
| 名前 | **Pinion（ピニオン）**。英語で「小歯車」 |
| 由来 | ぱっぷすの「P」で始まる。響きは MinIO（ミニオ）に近いが、それ自体に意味のある英単語なので MinIO と混同されにくい |
| 物語 | **小さな歯車が、システム全体を回す**。1 台の小さな歯車から始まり、かみ合う歯車（ノード）を増やすと大きな仕組みになる（§6 の方針と同じ）。ロゴは歯車にできる |
| 表記 | 製品名は `Pinion`。CLI は `pinion`、環境変数は `PINION_*`（`MINIO_*` も別名として受け付ける）、設定ファイルは `pinion.yaml` |
| 同じ名前の既存のもの（2026-11 に簡易検索） | IPFS 用のピン留めサービス JoinColony/pinion（npm `@colony/pinion`、2018 年〜）。自転車用ギアボックスの会社 Pinion GmbH（分野は別）。**S3 やオブジェクトストレージの分野では見つからなかった** |
| 公開前にやること | 商標の正式調査（J-PlatPat、USPTO、EUIPO。ソフトウェアの区分 9 類と 42 類）、GitHub の組織名、ドメイン、パッケージ名（Go、npm、PyPI、crates.io）、Docker Hub と ghcr の名前を押さえる |

以下は名前を決めるまでに検討した候補（経緯として残す）。

### 17.0.1 検討した候補（ぱっぷすの「P」から始まる名前）

### 17.1 MinIO に似た響きの名前（「P」＋「IO」）

MinIO という名前は「Min（最小）+ IO（入出力）」でできている。同じ作り方で、「P」で始まり「IO」で終わる名前を考えた。

| 候補 | 読み | CLI | 由来と物語 | 同じ分野での名前の重なり（2026-11 に簡易検索） |
|---|---|---|---|---|
| **PicoIO（推奨）** | ピコアイオー | `picoio` | **mini（ミニ）より小さい pico（ピコ）**。MinIO より軽く、1 台から動く。pico（10⁻¹²）から peta（10¹⁵）まで育つ。キャッチコピー案：*From pico to peta.* | ストレージの分野では見つからなかった。CLI を `pico` にすると昔からある pico エディタと重なるので `picoio` にする |
| **Papio** | パピオ | `papio` | **パ(ッ)プス + IO**。響きは MinIO と同じ「〜イオ」。Papio はヒヒ（バブーン）の学名なので、マスコットにできる | ストレージの分野では見つからなかった。GitHub に同名の文献管理ツールがある（分野は別）。ファイル共有の Pydio と響きが少し近い |
| PetaIO | ペタアイオー | `petaio` | peta + IO。大容量を連想させる | 見つからなかった。ただ「初心者向け・小さく始める」という方針とは印象が合わない |
| Pio（旧仮称） | ピオ | `pio` | P + IO。最も短い | **PlatformIO の CLI コマンド名 `pio` と重なる** |
| PinIO | ピニオ | `pinio` | MinIO の M を P に変えただけ | **MinIO と 1 文字違いで、商標の上で混同を主張されるおそれが高い。使わない** |

注意：MinIO に似せすぎると、商標の上での混同や「MinIO の公式フォーク」という誤解につながる。**「〜IO」の形だけを借り、語の中身は自分たちの言葉にする**（PicoIO、Papio）のが安全。

### 17.2 その他の候補

| 候補 | 読み | CLI | 由来と物語 | 同じ分野での名前の重なり（2026-11 に簡易検索） |
|---|---|---|---|---|
| **Puddle（推奨）** | パドル | `puddle` | 英語で「水たまり」。**データレイク（湖）の小さい版**。1 台の水たまりから始まり、分散構成で湖へ育つ（§6 の方針と同じ）。初心者に親しみやすく、マスコットは水滴にできる。キャッチコピー案：*Start with a puddle, grow into a lake.* | 目立つ同名の製品は見つからなかった |
| Pail | ペイル | `pail` | 英語で「手桶」。S3 の bucket（バケツ）の言い換え。4 文字で短い | **S3 用のデスクトップクライアント「Pail」と、Go のライブラリ evergreen-ci/pail がある**。紛らわしい |
| Petabin | ペタビン | `petabin` | peta（PB 級）+ bin（収納箱） | 見つからなかった。ただし英語の bin には「ゴミ箱」の意味もある |
| Pakko | パッコ | `pakko` | pack（詰める）+「〜っこ」の親しみ。日本発らしさがある | 未調査 |
| Pithos | ピトス | `pithos` | 古代ギリシャの大きな貯蔵壺。何千年も中身を守る器 | 同名のストレージサービスや音楽クライアントが過去にあったはず（要確認） |
| PapS3 | パプスリー | `paps3` | ぱっぷす + S3。会社名とのつながりが一目でわかる | **「S3」は AWS の商標に関わるおそれがある**。フォークした人が名前を変えるときにも扱いにくい |

確定する前に確認すること：J-PlatPat、USPTO、EUIPO での商標、GitHub の組織名、ドメイン、パッケージ名（Go、npm、PyPI、crates.io）、Docker Hub と ghcr、CLI のコマンド名が他の有名ツールと重ならないこと。

## 参考資料

- [MinIO CE in 2026: Retired Upstream, Source-Only, and What to Use](https://glukhov.org/data-infrastructure/object-storage/minio-dead/)
- [MinIO Support After Project Archival | TuxCare](https://tuxcare.com/blog/minio-els/)
- [MinIO Is Dead, Long Live MinIO (pgsty/minio)](https://blog.vonng.com/en/db/minio-resurrect/)
- [InfoQ: MinIO S3 API alternatives](https://www.infoq.com/news/2025/12/minio-s3-api-alternatives)
- [Self-Hosted S3 Alternatives in 2026](https://glukhov.org/data-infrastructure/object-storage/self-hosted-s3-alternatives/)
- [github.com/minio/minio](https://github.com/minio/minio)
