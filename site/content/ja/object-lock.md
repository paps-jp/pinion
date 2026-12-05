---
title: Object Lock
description: 保持期間とリーガルホールドで、バージョンを書き換えも削除もできない状態（WORM）にし、ランサムウェアや漏れた鍵からバックアップを守ります。
---

Object Lock は、オブジェクトのバージョンを決めた期限まで削除も上書きもできなくする機能です。一度書いたら変えられない保存のしかたを WORM（Write Once, Read Many）と呼びます。ランサムウェアや漏れたアクセスキーでバックアップまで消される事故を防ぐほか、法令で一定期間の保存が求められる記録にも使えます。Pinion の Object Lock は S3 と同じ API と規則で動くので、aws CLI や各言語の SDK からもそのまま使えます。

## 2 つのモード

保持期間（retention）には 2 つのモードがあります。

| | GOVERNANCE（ガバナンス） | COMPLIANCE（コンプライアンス） |
|---|---|---|
| 保持期間中のバージョンの削除 | 解除の権限を持つ人だけができる | 誰にもできない（root も） |
| 保持期間の延長 | できる | できる |
| 保持期間の短縮・解除・モードの変更 | 解除の権限を持つ人だけができる | できない |
| 向いている用途 | 誤操作やランサムウェアへの備え。管理者が例外を作れる | 法令や監査で求められる保存。例外を作れない |

どちらのモードでも、保持期間が過ぎれば普通のバージョンに戻り、削除できるようになります。

リーガルホールド（legal hold）は、保持期間とは別の「解除するまで消せない」印です。期限はありません。訴訟や調査のために、期限に関係なく残したいときに使います。

> [!WARNING]
> COMPLIANCE モードで保存したバージョンは、期限が来るまで誰にも消せません。容量も期限まで使い続けます。最初は短い期間か GOVERNANCE モードで試してください。

## バケットに Object Lock を設定する

Object Lock は、バケットの設定（既定の保持期間）と、バージョンごとの保持期間・リーガルホールドの 2 段階で働きます。バケットに既定の保持期間を設定すると、新しく書いたバージョンにはすべて自動でその期間が付きます。

### 新しいバケットで有効にする

`pinion mb --lock MODE:期間` でバケットを作ります。期間は日数（`30d`）か年数（`1y`）で書きます。バージョニングも自動で有効になります。

```sh
pinion mb --lock governance:30d local/backups    # 30 日間は消せない（解除の権限で例外を作れる）
pinion mb --lock compliance:1y local/ledger      # 1 年間は root を含めて誰も消せない
```

```text
Bucket created successfully `local/backups`. Object Lock: GOVERNANCE 30d.
Bucket created successfully `local/ledger`. Object Lock: COMPLIANCE 1y.
```

`--trash` と組み合わせることもできます（`pinion mb --lock governance:30d --trash 30d local/backups`）。Web Console のセットアップウィザードの「バックアップ」テンプレートは、ゴミ箱に加えて GOVERNANCE・30 日の Object Lock を有効にします。

### 既存のバケットで有効にする

バージョニングが有効なバケットなら、あとから Object Lock を有効にできます。Console では、バケットの「設定」タブの「Object Lock」欄で設定できます（[Console](/console/#バケットの設定)）。このときバージョニングも有効になります。

1. バージョニングを有効にします（ゴミ箱を使っているバケットはすでに有効です）。

   ```sh
   pinion version enable local/docs
   ```

2. 既定の保持期間を設定します。これでバケットの Object Lock が有効になります。

   ```sh
   pinion lock set local/docs governance:30d
   ```

   ```text
   New objects in `local/docs` are locked: GOVERNANCE 30d.
   ```

保護されるのは、このあと書いたバージョンだけです。すでにあるバージョンを守るには、[オブジェクトごとの保持期間](#オブジェクトごとの保持期間)を設定します。

> [!CAUTION]
> バケットの Object Lock は、一度有効にすると無効に戻せません。バージョニングも一時停止できなくなります。`pinion lock clear` で外せるのは既定の保持期間だけです。

### 既定の保持期間を確かめる・変える

```sh
pinion lock info local/backups                  # 今の設定
pinion lock set local/backups compliance:90d    # 変える（このあと書くバージョンから）
pinion lock clear local/backups                 # 既定の保持期間を外す
```

```text
Object Lock on `local/backups`: GOVERNANCE 30d
New objects in `local/backups` are locked: COMPLIANCE 90d.
Default retention removed from `local/backups` (existing locks stay until they expire).
```

既定の保持期間を変えたり外したりしても、すでにバージョンに付いた保持期間は変わりません。既定の保持期間を外したバケットでも、バージョンごとに保持期間とリーガルホールドを付けられます（`lock info` は `enabled (no default retention)` と表示します）。

## オブジェクトごとの保持期間

`pinion retention` で、1 つのバージョンの保持期間を見たり変えたりします。`--version-id` を省くと最新のバージョンが対象です。バージョン ID は `pinion ls --versions` で調べます。

1. 今の保持期間を確かめます。

   ```sh
   pinion retention info local/backups/db.dump
   ```

   ```text
   `local/backups/db.dump`: GOVERNANCE until 2026-12-30T01:00:00Z
   ```

2. 保持期間を設定するか延ばします。`--until` で期限の時刻を、`--days` で今からの日数を指定します。

   ```sh
   pinion retention set local/ledger/2026.csv compliance --until 2028-01-01T00:00:00Z
   pinion retention set local/backups/db.dump governance --days 90 --version-id 91458813fa4308e58117072f6b4f3b44
   ```

   ```text
   `local/ledger/2026.csv` locked: COMPLIANCE until 2028-01-01T00:00:00Z
   ```

3. GOVERNANCE の保持期間を短くするか外すときは、`--bypass` を付けます（解除の権限が必要です）。

   ```sh
   pinion retention clear local/backups/db.dump --version-id 91458813fa4308e58117072f6b4f3b44 --bypass
   ```

   ```text
   Retention removed from `local/backups/db.dump`.
   ```

| オプション | 意味 |
|---|---|
| `governance` / `compliance` | `set` のときのモード |
| `--until TIME` | 期限の時刻。RFC 3339 か、タイムゾーンなしの現地時刻（`2028-01-01`、`2028-01-01T09:00`） |
| `--days N` | 今から N 日後を期限にします（`90`、`90d`） |
| `--version-id V` | 対象のバージョン。省くと最新のバージョン |
| `--bypass` | `x-amz-bypass-governance-retention: true` を送り、GOVERNANCE の保持期間を短縮・解除します |

延長は、同じモードならいつでもできます。短縮・解除・モードの変更（GOVERNANCE から COMPLIANCE への変更を含む）は、GOVERNANCE で解除の権限があるときだけできます。COMPLIANCE は延ばすことしかできません。

> [!NOTE]
> タイムゾーンを書かない時刻は、CLI を動かしている PC の現地時刻として扱います。例えば日本で `--until 2028-01-01` と書くと、期限は `2027-12-31T15:00:00Z` になります。保持期間はサーバーの時計で判定するので、サーバーの時刻は NTP で合わせておいてください。

## リーガルホールド

```sh
pinion legalhold on local/backups/db.dump      # 解除するまで消せなくする
pinion legalhold info local/backups/db.dump    # 状態を見る
pinion legalhold off local/backups/db.dump     # 解除する
```

```text
Legal hold ON on `local/backups/db.dump`.
Legal hold on `local/backups/db.dump`: ON
Legal hold OFF on `local/backups/db.dump`.
```

`--version-id V` で特定のバージョンを指定できます。リーガルホールドは保持期間と別に働きます。保持期間が切れていても、リーガルホールドが付いている間は消せません。解除の権限（`s3:BypassGovernanceRetention`）でもリーガルホールドは越えられないので、先に `off` にします。リーガルホールドを付け外しするには `s3:PutObjectLegalHold` の権限が必要です。

`pinion retention info` は、保持期間とリーガルホールドをまとめて表示します。

```text
`local/backups/db.dump`: GOVERNANCE until 2026-12-30T01:00:00Z, legal hold ON
```

## 保護されたバージョンを消す

GOVERNANCE の保持期間中のバージョンを消すには、次の 2 つがそろっている必要があります。

- 利用者が `s3:BypassGovernanceRetention` の権限を持っていること。
- リクエストに `x-amz-bypass-governance-retention: true` のヘッダーが付いていること。

```sh
aws --endpoint-url http://127.0.0.1:9000 s3api delete-object \
  --bucket backups --key db.dump --version-id 91458813fa4308e58117072f6b4f3b44 \
  --bypass-governance-retention
```

権限やヘッダーがないと、次のエラーになります。

```text
pinion: AccessDenied: Access Denied because object protected by object lock: GOVERNANCE retention until 2026-12-30T01:00:00Z
  hint: The version is under Object Lock retention or legal hold. GOVERNANCE retention can be bypassed with x-amz-bypass-governance-retention: true and s3:BypassGovernanceRetention; COMPLIANCE cannot.
```

root と、組み込みポリシー `readwrite`・`consoleAdmin`（どちらも `s3:*` を許可）を持つユーザーは、解除の権限を持っています。バックアップを書き込むアプリケーションの鍵からは、明示的な拒否で解除の権限を外しておくと安全です。明示的な拒否は、ほかの許可より優先されます。

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {"Effect": "Allow", "Action": ["s3:*"], "Resource": ["arn:aws:s3:::backups", "arn:aws:s3:::backups/*"]},
    {"Effect": "Deny", "Action": ["s3:BypassGovernanceRetention"], "Resource": ["arn:aws:s3:::backups/*"]}
  ]
}
```

```sh
pinion admin policy create local backup-writer ./backup-writer.json
pinion admin user add local backup-agent --policy backup-writer
```

ユーザーとポリシーの詳しい使い方は[ユーザーと権限](/iam/)を見てください。

## ほかの機能との関係

| 機能 | Object Lock との関係 |
|---|---|
| `pinion rm`・バージョンを指定しない削除 | 保持期間中でも成功します。削除マーカーが置かれるだけで、保護されたバージョンは残ります |
| `versionId` を指定した削除 | 保持期間中・リーガルホールド中は `AccessDenied` になります |
| 上書き（PUT） | 新しいバージョンができるだけで、前のバージョンは保護されたまま残ります |
| ライフサイクルルール・ゴミ箱 | 保護されたバージョンは、ルールに合っても消しません（`pinion lifecycle run --output json` の `locked` に数が出ます）。期限が過ぎたあとの走査で消えます |
| `pinion restore` | 新しいバージョンを足すだけなので使えます。戻したバージョンにも、バケットの既定の保持期間が付きます |
| バージョニング | Object Lock のあるバケットでは、一時停止できません |
| レプリケーション | 複製先には普通の書き込みとして届きます。元のバージョンの保持期間とリーガルホールドは複製されません。複製先も守るには、複製先のバケットで Object Lock を有効にし、既定の保持期間を設定してください（[レプリケーション](/replication/)） |
| 保護レベル | 全バケットで Object Lock を有効にすると、ゴミ箱とレプリケーションに加えて保護レベル 4 になります（[データを守る](/data-protection/#保護レベル)） |

## aws CLI から使う

Object Lock は S3 の API なので、aws CLI からも操作できます。

```sh
export AWS_ENDPOINT_URL=http://127.0.0.1:9000

# Object Lock 付きでバケットを作り、既定の保持期間を設定する
aws s3api create-bucket --bucket backups --object-lock-enabled-for-bucket
aws s3api put-object-lock-configuration --bucket backups \
  --object-lock-configuration '{"ObjectLockEnabled":"Enabled","Rule":{"DefaultRetention":{"Mode":"GOVERNANCE","Days":30}}}'
aws s3api get-object-lock-configuration --bucket backups

# 書き込むときに保持期間とリーガルホールドを指定する
aws s3api put-object --bucket backups --key db.dump --body db.dump \
  --object-lock-mode COMPLIANCE --object-lock-retain-until-date 2027-12-31T00:00:00Z \
  --object-lock-legal-hold-status ON

# バージョンごとの保持期間とリーガルホールド
aws s3api get-object-retention --bucket backups --key db.dump
aws s3api put-object-retention --bucket backups --key db.dump \
  --retention '{"Mode":"GOVERNANCE","RetainUntilDate":"2027-06-30T00:00:00Z"}'
aws s3api put-object-legal-hold --bucket backups --key db.dump --legal-hold Status=OFF
```

`x-amz-object-lock-mode` と `x-amz-object-lock-retain-until-date` は、必ず 2 つ一緒に送ります。期限は未来の時刻でなければなりません。

## 対応している S3 API

| API・ヘッダー | 内容 |
|---|---|
| CreateBucket（`x-amz-bucket-object-lock-enabled: true`） | Object Lock 付きでバケットを作ります。バージョニングも有効になります |
| PutObjectLockConfiguration・GetObjectLockConfiguration | バケットの Object Lock と既定の保持期間（`Days` か `Years`） |
| PutObjectRetention・GetObjectRetention | バージョンごとの保持期間 |
| PutObjectLegalHold・GetObjectLegalHold | バージョンごとのリーガルホールド |
| `x-amz-object-lock-mode`・`x-amz-object-lock-retain-until-date`・`x-amz-object-lock-legal-hold` | PutObject・CopyObject・CreateMultipartUpload で、書き込むときに指定します。GetObject・HeadObject の応答にも付きます |
| `x-amz-bypass-governance-retention: true` | DeleteObject・DeleteObjects・PutObjectRetention で GOVERNANCE を越えます（`s3:BypassGovernanceRetention` が必要） |

書き込むときに保持期間を指定するには `s3:PutObjectRetention`、リーガルホールドを指定するには `s3:PutObjectLegalHold` の権限が必要です。

## 制限と注意

- Object Lock はバケット単位で有効にし、無効には戻せません。
- 既定の保持期間は `Days` か `Years` のどちらか一方で、1 以上の整数です。
- 保持期間の判定はサーバーの時計で行います。
- 保持期間中のバージョンが残っているバケットは空にできないので、削除できません。
- Object Lock はデータの削除を防ぎますが、ディスクの故障からは守りません。複数ドライブの構成（[分散構成](/distributed/)）や[レプリケーション](/replication/)と組み合わせてください。

## トラブルシューティング

| エラー | 原因と対処 |
|---|---|
| `InvalidRequest: Bucket is missing Object Lock Configuration.` | Object Lock のないバケットに保持期間やリーガルホールドを付けようとしました。`pinion lock set` で有効にしてください |
| `InvalidBucketState: Versioning must be 'Enabled' on the bucket to apply a Object Lock configuration.` | バージョニングが無効か一時停止中です。`pinion version enable` を先に実行します |
| `InvalidBucketState: An Object Lock configuration is present on this bucket, so the versioning state cannot be changed.` | Object Lock のあるバケットではバージョニングを一時停止できません |
| `AccessDenied: ... cannot be shortened, removed or changed to another mode` | COMPLIANCE の短縮・解除か、`--bypass` なしで GOVERNANCE を弱めようとしました |
| `AccessDenied: ... a legal hold is set (remove it first)` | リーガルホールドを `pinion legalhold off` で外してから削除します |
| `InvalidArgument: The retain until date must be in the future!` | 期限には未来の時刻を指定します |

## 関連

- [データを守る](/data-protection/)：バージョニング、ゴミ箱、時刻を指定した復元。
- [ユーザーと権限](/iam/)：解除の権限を持たないユーザーを作ります。
- [レプリケーション](/replication/)：別の拠点にもコピーを持ちます。
- [CLI リファレンス](/reference/cli/)、[エラーコード](/reference/errors/)
