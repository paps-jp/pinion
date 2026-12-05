---
title: データを守る
description: バージョニング、ゴミ箱、時刻を指定した復元、ライフサイクル、保護レベル、破損の検査、設定のバックアップで、消えたデータを取り戻せるようにします。
---

オブジェクトストレージで多い事故は、ディスクの故障よりも「消してしまった」「上書きしてしまった」です。Pinion は、削除・上書きした内容を一定期間残すゴミ箱、ある時刻の状態にまとめて戻す `pinion restore`、古いデータを自動で片付けるライフサイクルルールを備えています。このページでは、それぞれの設定方法と、今の守りの強さを確かめる `pinion status`・`pinion verify` の使い方を説明します。書き換えできないコピー（Object Lock）、暗号化、別拠点へのコピーは、それぞれ [Object Lock](/object-lock/)、[暗号化](/encryption/)、[レプリケーション](/replication/) で扱います。

## 機能の一覧

| 機能 | 防げること | 主なコマンド |
|---|---|---|
| バージョニング | 上書き・削除で前の内容がなくなること | `pinion version enable` |
| ゴミ箱 | 誤って消したデータが戻せないこと（N 日間残す） | `pinion mb --trash 7d`、`pinion trash enable` |
| 時刻を指定した復元 | 多数のオブジェクトを壊した操作（パイプラインの失敗など） | `pinion restore --at` / `--ago` |
| ライフサイクルルール | 古いデータや中断したアップロードがたまり続けること | `pinion lifecycle set` |
| Object Lock | ランサムウェアや漏れた鍵による削除 | `pinion mb --lock`（[Object Lock](/object-lock/)） |
| レプリケーション | 拠点やサーバーごとの喪失 | `pinion replicate add`（[レプリケーション](/replication/)） |
| 破損の検査 | ディスク上の静かな破損（ビットロット）に気づかないこと | `pinion verify` |
| 設定のバックアップ | ユーザー・ポリシー・バケット設定の喪失 | `pinion admin backup-config` |

以下の例では、[クイックスタート](/quickstart/)で登録した接続先の別名（alias）`local` を使います。

## バージョニング

バージョニングを有効にしたバケットでは、PUT のたびに新しいバージョンができ、前の内容も残ります。削除すると、データを消す代わりに「削除マーカー」という目印のバージョンが最新になります。前のバージョンはそのまま残るので、あとから取り出せます。ゴミ箱・時刻を指定した復元・Object Lock・レプリケーションは、どれもバージョニングを土台にしています。

### 有効にする

1. バケットのバージョニングを有効にします。

   ```sh
   pinion version enable local/docs
   ```

   ```text
   Versioning of `local/docs` is now Enabled.
   ```

2. 状態を確かめます。

   ```sh
   pinion version info local/docs
   ```

   ```text
   `local/docs` versioning: Enabled
   ```

新しいバージョンを作るのを止めたいときは `pinion version suspend` を使います。一時停止すると、新しい書き込みは `null` というバージョン ID で上書きされます。それまでのバージョンは消えません。

> [!NOTE]
> 一度バージョニングを有効にしたバケットは、バージョニングなしの状態には戻せません（S3 と同じ規則です）。選べるのは有効（Enabled）と一時停止（Suspended）だけです。Object Lock を有効にしたバケットでは、一時停止もできません。MFA Delete には対応していません。

### バージョンを一覧する

`pinion ls --versions` は、キーごとに新しい順でバージョンを表示します。`PUT` は内容のあるバージョン、`DEL` は削除マーカーです。

```sh
pinion ls --versions local/docs
```

```text
[2026-11-30 10:02:00 JST]        0B DEL d3097a4ec50a32badbc1b16e99e93256 report.txt (latest)
[2026-11-30 10:01:00 JST]       12B PUT 32182a7bafe2506096e7f1e8554b2578 report.txt
[2026-11-30 10:00:00 JST]       10B PUT c1f78e568da1fa1ee85abed2dde98617 report.txt
```

`--output json` を付けると、1 行に 1 つの JSON（`versionId`、`isLatest`、`deleteMarker` など）で出力します。スクリプトでバージョン ID を取り出すときに使います。

### 特定のバージョンを操作する

`pinion cat`・`pinion cp`・`pinion rm` は、いつも最新のバージョンを対象にします。特定のバージョンを読む・消す・戻すときは、aws CLI など S3 のクライアントで `versionId` を指定します。

```sh
# 古いバージョンを取り出す
aws --endpoint-url http://127.0.0.1:9000 s3api get-object \
  --bucket docs --key report.txt --version-id c1f78e568da1fa1ee85abed2dde98617 report-old.txt

# 古いバージョンを最新としてコピーし直す（元に戻す）
aws --endpoint-url http://127.0.0.1:9000 s3api copy-object \
  --bucket docs --key report.txt --copy-source "docs/report.txt?versionId=c1f78e568da1fa1ee85abed2dde98617"

# 削除マーカーを消す（直前のバージョンが最新に戻る）
aws --endpoint-url http://127.0.0.1:9000 s3api delete-object \
  --bucket docs --key report.txt --version-id d3097a4ec50a32badbc1b16e99e93256
```

> [!WARNING]
> `versionId` を指定した削除は、そのバージョンを完全に消します。ゴミ箱にも残りません。Object Lock で保護されたバージョンは消せません（[Object Lock](/object-lock/)）。

## ゴミ箱

ゴミ箱は、削除・上書きした内容を決めた日数だけ残し、過ぎたら自動で片付ける設定です。中身はバージョニングと 2 つのライフサイクルルールの組み合わせなので、S3 のどのクライアントから消した場合でも同じように働きます。

### ゴミ箱付きのバケットを作る

```sh
pinion mb --trash 7d local/photos
```

```text
Bucket created successfully `local/photos`. Trash enabled (7 days).
```

日数は `7d`、`7`、`168h`（24 時間の倍数）のどれでも書けます。

### 既存のバケットに付ける・外す

```sh
pinion trash enable local/docs --days 30d   # 30 日間残す（--days を省くと 7d）
pinion trash info local/docs                # 状態を見る
pinion trash disable local/docs             # 外す
```

```text
Trash enabled on `local/docs`: deleted and overwritten data is kept for 30 days (restore with `pinion restore`).
`local/docs`: trash on, 30 days
Trash disabled on `local/docs` (versioning stays enabled; old versions are no longer purged automatically).
```

`trash enable` はバージョニングも有効にします。`trash disable` はゴミ箱のルールだけを外し、バージョニングは有効のまま残します。そのため外したあとは古いバージョンが自動では消えず、使う容量が増え続けます。不要になったら[ライフサイクルルール](#ライフサイクルルール)で片付けてください。

### すべての新しいバケットで有効にする

サーバーを `--trash-default` 付き（または環境変数 `PINION_TRASH_DEFAULT`）で起動すると、それ以降に作るバケットすべてでゴミ箱が有効になります。`pinion mb` だけでなく、aws CLI や SDK、Web Console から作ったバケットも対象です。

```sh
pinion server --trash-default 7d /data
# または
PINION_TRASH_DEFAULT=7d pinion server /data
```

すでにあるバケットは変わりません。`pinion mb --trash 30d` のように日数を指定して作ったバケットは、指定した日数になります。

### ゴミ箱から戻す

ゴミ箱に入ったデータは、古いバージョンとして残っています。戻し方は 2 つあります。

- まとめて戻す：[時刻を指定して戻す](#時刻を指定して戻す)の `pinion restore` を使います。
- 1 つずつ戻す：`pinion ls --versions` でバージョン ID を調べ、[特定のバージョンを操作する](#特定のバージョンを操作する)の方法でコピーし直すか、削除マーカーを消します。

### ゴミ箱の仕組み

ゴミ箱を有効にすると、次の 2 つのルールがバケットのライフサイクル設定に入ります。

| ルール ID | 内容 |
|---|---|
| `pinion-trash` | 最新でなくなったバージョンを、N 日たったら消す（NoncurrentVersionExpiration） |
| `pinion-trash-markers` | 下にバージョンが残っていない削除マーカーを消す（ExpiredObjectDeleteMarker） |

日数は、そのバージョンが最新でなくなった時刻（上書き・削除された時刻）から数えます。S3 と同じく、期限は次の UTC の午前 0 時に切り上げます。実際に消えるのは、その後のライフサイクルの走査のときです（既定では 1 時間ごと）。

> [!CAUTION]
> `pinion lifecycle set` や S3 の PutBucketLifecycleConfiguration は、バケットのライフサイクル設定を丸ごと置き換えます。ゴミ箱のルールも消えるので、自分のルールを設定したあとに `pinion trash enable` をもう一度実行してください。`trash enable` は、ほかのルールを残したままゴミ箱のルールを足します。

## 時刻を指定して戻す

`pinion restore` は、バケット（またはその中のプレフィックス）を、指定した時刻の状態に戻します。間違ったデータを大量に書き込んだときや、パイプラインをやり直したいときに使います。

戻し方は、キーごとに次のとおりです。

- その時刻に存在したバージョンが最新と違うとき：そのバージョンを新しい最新のバージョンとしてコピーします。
- その時刻にはまだなかったキー：削除マーカーを置きます。
- すでに同じ状態のキー：何もしません。

どれも新しいバージョンを足すだけで、既存のバージョンは消しません。戻した操作自体も、もう一度 `pinion restore` で取り消せます。

1. `--dry-run` で、何が変わるかを確かめます。

   ```sh
   pinion restore local/docs --at 2026-11-28T09:00 --dry-run
   ```

   ```text
   would delete  local/docs/new.txt (created after 2026-11-28T09:00:00+09:00)
   would restore local/docs/report.txt to version c1f78e568da1fa1ee85abed2dde98617 (2026-11-28T00:00:40.864Z)

   2 keys would be restored to 2026-11-28T09:00:00+09:00, 0 already matched.
   ```

2. 問題なければ `--dry-run` を外して実行します。

   ```sh
   pinion restore local/docs --at 2026-11-28T09:00
   ```

   ```text
   deleted  local/docs/new.txt
   restored local/docs/report.txt

   2 keys restored to 2026-11-28T09:00:00+09:00, 0 already matched.
   ```

3. 「1 時間前」のように相対的に指定することもできます。プレフィックスを付けると、その下だけを戻します。

   ```sh
   pinion restore local/docs/reports/ --ago 1h
   ```

| オプション | 書き方 | 例 |
|---|---|---|
| `--at TIME` | RFC 3339（タイムゾーン付き）、またはタイムゾーンなしの現地時刻 `YYYY-MM-DDTHH:MM[:SS]`・`YYYY-MM-DD HH:MM[:SS]`・`YYYY-MM-DD` | `2026-11-28T09:00`、`2026-11-28T00:00:00Z` |
| `--ago DURATION` | Go の時間の書き方（`h`・`m`・`s`）。日を表す `d` は使えません | `1h`、`90m`、`48h` |
| `--dry-run` | 変更せずに、行う操作だけを表示します | |

`--at` と `--ago` はどちらか一方だけを指定します。

> [!NOTE]
> 戻せるのは、残っているバージョンの範囲だけです。バージョニングのないバケットでは `pinion restore` はエラーになります。ゴミ箱の日数より前の時刻に戻そうとしても、消えたバージョンは戻りません。

## ライフサイクルルール

ライフサイクルルールは、条件に合うオブジェクトを自動で期限切れにする S3 の仕組みです。ログを 30 日で消す、古いバージョンを 3 つまで残す、途中で止まったマルチパートアップロードを片付ける、といった用途に使います。

### ルールを設定する

1. S3 と同じ形式の XML でルールを書きます。

   ```text
   <LifecycleConfiguration>
     <Rule>
       <ID>expire-logs</ID>
       <Status>Enabled</Status>
       <Filter><Prefix>logs/</Prefix></Filter>
       <Expiration><Days>30</Days></Expiration>
     </Rule>
     <Rule>
       <ID>old-versions</ID>
       <Status>Enabled</Status>
       <Filter><Prefix></Prefix></Filter>
       <NoncurrentVersionExpiration>
         <NoncurrentDays>14</NoncurrentDays>
         <NewerNoncurrentVersions>3</NewerNoncurrentVersions>
       </NoncurrentVersionExpiration>
     </Rule>
     <Rule>
       <ID>abort-uploads</ID>
       <Status>Enabled</Status>
       <Filter><Prefix></Prefix></Filter>
       <AbortIncompleteMultipartUpload><DaysAfterInitiation>7</DaysAfterInitiation></AbortIncompleteMultipartUpload>
     </Rule>
   </LifecycleConfiguration>
   ```

2. バケットに設定します。送る前に CLI が XML を検査します。

   ```sh
   pinion lifecycle set local/app lifecycle.xml
   ```

   ```text
   Lifecycle configuration of `local/app` updated.
   ```

3. 設定を確かめます。外すときは `pinion lifecycle rm` です。

   ```sh
   pinion lifecycle get local/app
   pinion lifecycle rm local/app
   ```

aws CLI からは `aws s3api put-bucket-lifecycle-configuration --bucket app --lifecycle-configuration file://lifecycle.json`（JSON 形式）で同じ設定ができます。

### 対応している要素

| 要素 | 意味 |
|---|---|
| `Expiration` / `Days` | 作成から N 日たった最新のバージョンを期限切れにします |
| `Expiration` / `Date` | 指定した日（UTC の午前 0 時、例 `2027-01-01T00:00:00Z`）以降に期限切れにします |
| `Expiration` / `ExpiredObjectDeleteMarker` | 下にバージョンが残っていない削除マーカーを消します |
| `NoncurrentVersionExpiration` / `NoncurrentDays` | 最新でなくなってから N 日たったバージョンを消します |
| `NoncurrentVersionExpiration` / `NewerNoncurrentVersions` | 新しい方から N 個の古いバージョンは、日数に関係なく残します |
| `AbortIncompleteMultipartUpload` / `DaysAfterInitiation` | 開始から N 日たっても完了していないマルチパートアップロードを中止します |
| `Filter` / `Prefix` | キーの先頭が一致するものだけを対象にします |
| `Filter` / `Tag` | タグが一致するものだけを対象にします |
| `Filter` / `ObjectSizeGreaterThan`・`ObjectSizeLessThan` | サイズで絞り込みます（バイト） |
| `Filter` / `And` | Prefix・複数の Tag・サイズを組み合わせます |
| `Status` | `Enabled` か `Disabled` |

1 つの `Expiration` には、`Days`・`Date`・`ExpiredObjectDeleteMarker` のどれか 1 つだけを書きます。ルールは 1 バケットに 1〜1000 個まで、ID は重複できません。

期限切れの扱いは S3 と同じです。

- バージョニングのあるバケットで最新のバージョンが期限切れになると、削除マーカーが置かれます。前の内容は古いバージョンとして残り、`NoncurrentVersionExpiration`（またはゴミ箱）で消えます。
- バージョニングのないバケットでは、オブジェクトがそのまま消えます。
- 日数は、次の UTC の午前 0 時に切り上げて数えます。
- タグとサイズの条件は、キーの最新のバージョンで判定します。
- Object Lock で保護されたバージョンは、ルールに合っても消しません。

> [!NOTE]
> `Transition` は、キーをすべての版ごと `COLD`（cold のプール、HDD など）へ移します（[SSD と HDD を組み合わせる](/distributed/#ssd-と-hdd-を組み合わせる)）。ほかのストレージクラスと `NoncurrentVersionTransition` はエラーになります。

### 走査のタイミング

サーバーは、`PINION_SCANNER_INTERVAL`（既定は `1h`）ごとに全バケットを走査し、ルールを適用します。値は Go の時間の書き方（`30m`、`6h` など）です。期限を過ぎてから実際に消えるまで、最大でこの間隔だけ遅れます。

すぐに走査したいときは `pinion lifecycle run` を使います。

```sh
pinion lifecycle run local
```

```text
Lifecycle scan: 3 buckets, 1 expired objects, 3 old versions purged, 0 delete markers removed, 0 uploads aborted.
```

`--output json` を付けると、Object Lock のために残したバージョンの数（`locked`）も表示します。

> [!WARNING]
> `pinion lifecycle run local --at 2027-01-01` は、指定した時刻を「今」とみなして走査します。ルールの確かめに便利ですが、試しではなく**実際に削除します**。テスト用のサーバーだけで使ってください。

走査の結果はメトリクス（`pinion_lifecycle_expired_objects_total`、`pinion_lifecycle_expired_noncurrent_total`、`pinion_lifecycle_delete_markers_removed_total`、`pinion_lifecycle_aborted_uploads_total`、`pinion_lifecycle_errors_total`）と、バケット通知の `s3:LifecycleExpiration:*` イベントでも確認できます（[イベント通知](/events/)）。

## 保護レベル

`pinion status` は、サーバー全体の保護レベル（0〜4）と、バケットごとの設定、次に取るべき手順を表示します。サーバーの起動時の表示と Web Console にも同じレベルが出ます。

```sh
pinion status local
```

```text
Server local: protection level 0 - single drive, no redundancy: a disk failure loses data

BUCKET                       VERSIONING   TRASH      LOCK                   PUBLIC
docs                         Enabled      7d         off                    false
scratch                      off          off        off                    false

Next steps:
  - pinion lock set local/docs governance:30d   (versions cannot be deleted for 30 days: ransomware protection)
  - pinion trash enable local/scratch --days 7d   (keeps deleted/overwritten data recoverable)
  - run the server on 4 or more drives for erasure coding (pinion server /data{1...4}), or keep an offsite copy: pinion migrate run local OTHER --versions all
  - back up IAM and bucket settings: pinion admin backup-config local --out backup.json --passphrase-env BACKUP_PASS
```

| レベル | 条件 | 守れるもの |
|---|---|---|
| 0 | ドライブが 1 台 | なし。ディスクが壊れるとデータを失います |
| 1 | 1 台のサーバーで、複数のドライブにイレイジャーコーディング（データを分割し、復元用のパリティを足して保存する方式）で保存 | パリティの数までのドライブの故障 |
| 2 | 複数のノードにイレイジャーコーディングで保存 | パリティの数までのドライブ・ノードの故障 |
| 3 | レベル 1 以上で、全バケットにゴミ箱とレプリケーション | 加えて、誤操作と拠点の喪失 |
| 4 | レベル 3 に加えて、全バケットで Object Lock | 加えて、ランサムウェアや漏れた鍵による削除（いわゆる 3-2-1 ルール） |

レベル 3 と 4 には、ドライブ側の冗長化（レベル 1 以上）が必要です。1 ドライブのサーバーで全バケットにゴミ箱とレプリケーションを設定しても、レベルは 0 のままで、説明に「add drives for level 3」と出ます。複数ドライブの構成は[分散構成](/distributed/)を見てください。

## 破損を検査する

`pinion verify` は、保存したデータをすべて読み直し、ビットロット（ディスク上で気づかないうちに起きる破損）や欠けたファイルを探します。読むだけで、何も書き換えません。

```sh
pinion verify local                  # サーバー全体
pinion verify local/docs             # 1 つのバケット
pinion verify local/docs/2026/       # プレフィックスの下だけ
pinion verify local --no-deep        # 中身を読まず、ファイルの有無とサイズだけを確かめる（速い）
```

```text
verify finished: 3 objects checked (ok=3)
All checked data is intact.
```

| 構成 | 検査の内容 | 壊れていたとき |
|---|---|---|
| 1 ドライブ | 各バージョンのファイルの有無とサイズ。既定（deep）では MD5 を計算し直して ETag と比べます。暗号化したオブジェクトはサイズだけを確かめます（中身は読み出すときに AES-GCM で検証されます） | 直せません。別の場所のコピーから戻してください |
| 複数ドライブ | ブロックごとの CRC-32C（古いオブジェクトは SHA-256）と、欠けたシャード | `pinion admin heal` で、残りのドライブから作り直せます |

壊れたオブジェクトが見つかると、その一覧を表示して終了コード 1 で終わります。定期的に実行し、監視に組み込むことをおすすめします。複数ドライブの構成では、`PINION_HEAL_INTERVAL`（既定は `24h`）ごとにサーバー自身も検査と修復をします（[分散構成](/distributed/)）。レプリケーション先との突き合わせ（`pinion verify --replica`）は[レプリケーション](/replication/)で説明します。

## 設定をバックアップする

オブジェクトのデータとは別に、ユーザー・ポリシー・バケットの設定もバックアップしておきます。`pinion admin backup-config` は、これらをパスフレーズで暗号化した 1 つのファイルに書き出します。

1. パスフレーズ（12 文字以上）を環境変数に入れます。コマンドラインに直接書かないのは、シェルの履歴やプロセスの一覧に残さないためです。

   ```sh
   export BACKUP_PASS='a long passphrase here'
   ```

2. バックアップを書き出します。

   ```sh
   pinion admin backup-config local --out backup.json --passphrase-env BACKUP_PASS
   ```

   ```text
   Wrote an encrypted configuration backup (IAM and bucket settings) to backup.json.
   ```

3. 戻すときは `restore-config` を使います。ないバケットは作り、あるバケットは設定を上書きします。

   ```sh
   pinion admin restore-config local backup.json --passphrase-env BACKUP_PASS
   ```

ファイルは PBKDF2-SHA256（60 万回）で作った鍵と AES-256-GCM で暗号化されています。パスフレーズを忘れると開けません。

| 含まれるもの | 含まれないもの |
|---|---|
| ユーザー、グループ、ポリシー、サービスアカウント | オブジェクトのデータ |
| バケットごとの設定：バージョニング、バケットポリシー、ライフサイクル（ゴミ箱を含む）、CORS、通知、タグ、Object Lock、既定の暗号化、レプリケーションのルール | root の認証情報、KMS のマスター鍵（`PINION_KMS_SECRET_KEY`）、`pinion admin kms key create` で作った鍵の名前、レプリケーションの送り先（認証情報） |

含まれないものは、別に控えておいてください。特に KMS のマスター鍵をなくすと、暗号化したオブジェクトは二度と読めません（[暗号化](/encryption/)）。オブジェクトのデータのコピーには、[レプリケーション](/replication/)か `pinion migrate run local OTHER --versions all`（[移行](/migration/)）を使います。

## 設定の一覧

| フラグ | 環境変数 | 既定値 | 意味 |
|---|---|---|---|
| `pinion server --trash-default 7d` | `PINION_TRASH_DEFAULT` | なし | 新しく作るすべてのバケットでゴミ箱を有効にします |
| | `PINION_SCANNER_INTERVAL` | `1h` | ライフサイクルの走査の間隔（Go の時間の書き方） |
| | `PINION_HEAL_INTERVAL` | `24h` | 複数ドライブの構成で、全体の検査と修復をする間隔。`0` で無効 |
| `pinion mb --trash 7d` | | なし | バケットを作るときにゴミ箱を有効にします |
| `pinion trash enable --days 7d` | | `7d` | ゴミ箱に残す日数 |

## トラブルシューティング

| 症状 | 原因と対処 |
|---|---|
| `pinion restore` が `is not versioned, so there is nothing to restore from` で失敗する | バケットのバージョニングが無効です。`pinion trash enable` で有効にしてください。有効にする前のデータは戻せません |
| `--ago: time: unknown unit "d"` | `--ago` に日（`d`）は使えません。`48h` のように時間で書いてください |
| 期限を過ぎたのに古いバージョンが消えない | 走査は `PINION_SCANNER_INTERVAL` ごとです。すぐ消すなら `pinion lifecycle run`。Object Lock の保持期間内やリーガルホールドのバージョンは消えません |
| ゴミ箱が `trash off` になった | `pinion lifecycle set` などでライフサイクル設定を置き換えると、ゴミ箱のルールも消えます。`pinion trash enable` をもう一度実行してください |
| `storage class "GLACIER" is not available` | Transition の移し先は `COLD`（cold のプール）だけです。HDD のプールを `pinion admin pool tier ALIAS N cold` で cold にします |
| `pinion verify` が `damaged` を報告する | 1 ドライブでは修復できないため、コピーから戻します。複数ドライブなら `pinion admin heal local --deep` を実行します |

## 関連

- [Object Lock](/object-lock/)：保持期間の間、誰にも消せないようにします。
- [暗号化](/encryption/)：保存するデータを暗号化します。
- [レプリケーション](/replication/)：別の S3 にコピーを持ちます。
- [分散構成](/distributed/)：ドライブの故障に備えます（保護レベル 1・2）。
- [CLI リファレンス](/reference/cli/)、[環境変数](/reference/environment/)
