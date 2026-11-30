# MinIO から Pinion への移行ガイド

移行には 2 つの方法があります。

- **S3 API 経由でコピーする**（`pinion migrate run` / `sync`）：MinIO を動かしたまま移せます。移行元は MinIO に限らず、S3 互換のサーバーならどれでも使えます。
- **止めた MinIO のドライブを直接読む**（`pinion migrate import`）：MinIO のプロセスなしで、ディスクの速度で読み出します。ドライブが何台か欠けていても、パリティから復元して読めます（後述の「7. ドライブから直接取り込む」）。

どちらも、コピーした 1 件ごとに中身の一致を確かめ、途中で止まっても再実行で続きから進みます。

## 1. 何が引き継げるか

| 項目 | 結果 | 補足 |
|---|---|---|
| バケット | ○ | 移行先に同じ名前で作成します |
| オブジェクト（最新版） | ○ | 1件ずつ、コピー元とコピー先の中身が一致することを確認します（後述） |
| Content-Type、`x-amz-meta-*` | ○ | |
| Cache-Control、Content-Disposition、Content-Encoding、Content-Language、Expires | ○ | gzip で保存されたオブジェクトも、展開せずにそのままコピーします |
| オブジェクトのタグ | ○ | |
| root の認証情報 | ○ | Pinion を同じ `MINIO_ROOT_USER` / `MINIO_ROOT_PASSWORD` で起動します |
| 接続先 URL、ポート、ヘルスチェック URL | ○ | 同じ書き方のまま使えます |
| 最終更新日時（Last-Modified） | × | コピーした時刻になります（S3 の仕様上、変更できません） |
| マルチパートで上げたオブジェクトの ETag | △ | 中身は同じですが、分割サイズが変わるため ETag の値が変わることがあります |
| 古いバージョン、削除マーカー | ○ | `--versions all` を付けると、古い順に再現します。バージョン ID は新しく振り直されますが、順番と中身はそのまま引き継がれます。付けない場合は最新版だけが移ります |
| IAM ユーザー、グループ、ポリシー、サービスアカウント | △ | 自動では移りません（MinIO の管理 API は使いません）。Pinion 側で `pinion admin user add`・`pinion admin policy create` か、`pinion apply -f pinion.yaml` で作り直します。アクセスキーとシークレットキーは MinIO と同じ値を指定できるので、アプリの設定は変えずに済みます。組み込みポリシー（`readwrite`、`readonly`、`writeonly`、`consoleAdmin`、`diagnostics`）は同じ名前です |
| バケットポリシー、バケットのタグ、ライフサイクル、CORS | ○ | オブジェクトをコピーしたあとに、S3 の設定文書をそのまま移します。移行先のバケットにすでに設定があれば、そちらを残します。ライフサイクルの経過日数は、コピーした時刻から数え直しになります |
| 通知の設定 | △ | 通知先が移行元にしかないため移りません。`pinion events add` で設定し直します。Webhook の通知先は `MINIO_NOTIFY_WEBHOOK_*` をそのまま使えます |
| バージョニングの状態 | ○ | 移行元が Enabled・Suspended なら、移行先も同じにします |
| Object Lock | ○ | 移行元で有効なバケットは、移行先でも Object Lock を有効にして作り、既定の保持期間も移します。オブジェクトごとの保持期限（期限切れでないもの）とリーガルホールドも引き継ぎます |
| SSE（バケットの既定の暗号化） | ○ | 既定の暗号化の設定を移します（移行先に KMS の鍵が必要です。`MINIO_KMS_SECRET_KEY` はそのまま使えます）。設定はオブジェクトのあとに移すため、移したオブジェクトを暗号化したいときは、先に `pinion encrypt set` で既定を設定しておきます。MinIO で暗号化したデータは、S3 API 経由で平文として読み出して移します |
| バケットのレプリケーション | ○ | 一方向・非同期のレプリケーションに対応しています。`pinion replicate add` で設定し直します（MinIO のサイトレプリケーションと双方向レプリケーションは P3 の予定です） |
| OpenID Connect（SSO）と STS | ○ | `MINIO_IDENTITY_OPENID_CONFIG_URL`・`CLIENT_ID`・`CLIENT_SECRET`・`CLAIM_NAME`・`ROLE_POLICY`・`REDIRECT_URI` をそのまま使えます。`AssumeRole` と `AssumeRoleWithWebIdentity` に対応しています（LDAP と `AssumeRoleWithClientGrants` は未対応）。発行済みの一時的な鍵は移りません |
| Web Console | ○ | 同じ `:9001`（`--console-address`）で Pinion の Console が開きます。画面は MinIO と異なります |
| 暗号化されたオブジェクト | △ | SSE-S3 / SSE-KMS は復号した状態でコピーされます。SSE-C は鍵がないと読めないため失敗します |

## 2. 手順

```sh
# 0) 接続先の別名を登録する（mc の MC_HOST_* 環境変数もそのまま使える）
pinion alias set minio http://old-minio:9000 ACCESS_KEY SECRET_KEY
pinion server /data &               # 移行先。起動すると別名 "local" が自動で登録される

# 1) 事前診断：何が移せて、何が失われるかを確認する
pinion migrate plan minio local

# 2) 初回のコピー（MinIO は動かしたままでよい。途中で止まっても再実行で続きから）
pinion migrate run minio local --workers 8            # バージョン履歴も移すなら --versions all

# 3) 切り替え：MinIO への書き込みを止めて、差分だけをコピーする
pinion migrate sync minio local --remove

# 4) アプリの接続先を Pinion に切り替える
```

- どのコマンドも `--dry-run` で、実際には何も変更せずに事前確認できます。
- `--output json` を付けると、1件ごとに JSON で出力します。CI や AI エージェントから扱いやすくなります。
- `migrate plan` は、オブジェクトの多いバケットでは時間がかかります。数えている途中の経過（バケット、件数、容量、経過時間）を 5 秒ごとに標準エラー出力に表示し、バケットごとに数え終わった件数も表示します。計画そのものは最後に標準出力に出ます（`--output json` のときは、経過も JSON の行で標準エラー出力に出します）。
- `ALIAS/BUCKET` の形で指定すると、1つのバケットだけを移行できます。複数を指定する場合は `--buckets a,b` を使います。

## 3. コピーした中身が正しいことの確認方法

`migrate run` と `migrate sync` は、オブジェクトを1件コピーするたびに次を確認します。
1. コピー元から読み出したバイト数が、Content-Length と一致すること。
2. 通常のアップロードで作られた（マルチパートでない）、暗号化されていないオブジェクトは、読み出したバイト列の MD5 が、コピー元の ETag と一致すること。
3. コピー元から読み出したバイト列の CRC64NVME が、Pinion が保存した後に計算した CRC64NVME と一致すること（末端から末端までの照合）。

一致しなかった場合は失敗として扱い、自動で最大3回まで再試行します。

## 4. 再実行したときのスキップ判定

移行先にすでにあるオブジェクトのうち、次の両方を満たすものはコピーせずにスキップします。
- サイズが同じであること
- ETag が同じ、または移行先のほうが更新日時が新しいこと

そのため、途中で止まっても同じコマンドを再実行すれば、続きからコピーできます。

## 5. `mc mirror` を使う場合

Pinion は minio-go（`mc` が内部で使うライブラリ）でテスト済みです。そのため `mc mirror minio/bucket local/bucket` でもコピーはできるはずです。ただし `pinion migrate` と違い、移行前の診断と、コピー後の中身の照合はありません。

## 6. 検証状況

- Pinion 同士の移行：自動テスト済み（`internal/migrate/migrate_test.go`）。
- **実際の MinIO からの移行：検証済み（2026-11-28、社内の MinIO・1台構成。応答の Server ヘッダーは `MinIO`）**
  - 移行前の診断（`plan`）で、次を正しく検出しました。
    - バケットポリシー
    - ライフサイクル
    - バージョニングが有効なこと（古いバージョン 3、削除マーカー 1）
    - マルチパートで上げたオブジェクト（1件）
    - タグ付きのオブジェクト
  - `run` で5件・17MB をコピーし、5件とも、コピー元から読んだ中身と Pinion に保存された中身の一致を確認しました。対象は次のとおりです。
    - マルチパートで上げた 17MB のオブジェクト
    - 日本語とスペースを含むキー
    - 空のオブジェクト
    - バージョニングが有効なバケットの最新版
  - Content-Type、`x-amz-meta-*`、Cache-Control、タグも、そのまま引き継がれました。
  - 2回目の `run` はすべてスキップされ、`sync --remove` では更新1件と削除1件が反映されました。
  - `mc mirror` での移行は未検証です（`mc` を用意できなかったため）。
- 検証テストは `internal/migrate/minio_e2e_test.go` にあります。移行元の MinIO に、ランダムな名前のバケットを2つだけ作り、最後に削除します。次のどちらかの方法で実行します。

```sh
pinion alias set minio http://<minio>:9000 ACCESS_KEY SECRET_KEY   # 鍵をコマンドに直接書かずに済む
PINION_E2E_MINIO_ALIAS=minio go test -tags e2e -run MinIO -v ./internal/migrate/
```

または、環境変数で接続先と鍵を直接渡す場合：

```sh
PINION_E2E_MINIO_URL=http://127.0.0.1:9000 PINION_E2E_MINIO_USER=... PINION_E2E_MINIO_PASSWORD=... \
  go test -tags e2e -run MinIO -v ./internal/migrate/
```

## 7. ドライブから直接取り込む（`migrate import`）

止めた MinIO のドライブ（データディレクトリ）を Pinion が直接読み、S3 API 経由で移行先に書き込みます。MinIO のプロセスは要りません。

```sh
# MinIO を止めてから（動いたままだと、読んでいる途中に変わったファイルが ETag の照合で失敗します）
pinion migrate import /mnt/minio/data local --plan                  # 事前診断
pinion migrate import /mnt/minio/data local --versions all          # 取り込み
pinion migrate import '/mnt/disk{1...4}/minio' local --versions all # 複数ドライブ（MinIO と同じ省略記法）
```

- **元のドライブには書き込みません。** 読み取り専用で開き、Pinion 自身の作業用の状態は一時ディレクトリに置きます。そのため、取り込んだあとも MinIO をそのまま起動し直せます（切り戻しができます）。
- **読める形式**：MinIO の `xl-single`（1 ドライブ）と `xl`（イレイジャーコーディング）の xl.meta 1.3 形式です。調べた内容は [minio-format.md](minio-format.md) にあります。形式は、MinIO が書き出したファイルの観察から割り出しています（ソースコードは読んでいません）。
- **ドライブが欠けている場合**：パリティの数までなら、欠けたドライブがあっても復元して読めます。
- **中身の確認**：
  - パリティを計算し直してシャードと突き合わせます。壊れたシャードが 1 つなら、それを特定して直したうえで読みます。
  - 全体を、ETag と照合します。マルチパートの ETag（パートごとの MD5 の MD5）も照合します。
  - そのうえで、`migrate run` と同じ照合を行います（上の 3.）。
- **移るもの**：`migrate run` と同じです（バージョン、タグ、メタデータ、バケットの設定、Object Lock）。
- **読めないもの**：
  - SSE で暗号化したオブジェクトと、圧縮したオブジェクトは読めません（失敗として報告します）。これらは MinIO を起動して `migrate run` で移します。
  - IAM は対象外です（上の表のとおり作り直します）。
- **ディスクの容量**：移行先には、移行元と同じだけの空きが必要です。
- **処理の流れ**：内部では、読み取り専用の S3 サーバーを `127.0.0.1` の空いているポートに一時的に立て、それを移行元として `migrate run` を実行しています。そのため、`--workers`、`--dry-run`、`--buckets`、`--output json` は `migrate run` と同じように使えます。

検証状況：`scripts/minio-observe.sh` で取得した 1・4・8 ドライブの MinIO のデータで、自動テストを行っています（`internal/minioformat`、`internal/cli` の `TestMigrateImport`）。ドライブを 2 台外した 4 ドライブ構成から、全バージョンとバケットの設定を取り込めることを確かめています。

## 8. オブジェクトが非常に多い場合（数千万〜数億件）

`migrate run`・`sync`・`import` は、件数がいくら多くても、メモリをほぼ一定のまま動きます。

- **逐次の突き合わせ**：移行元と移行先の一覧は、どちらもキーの順に並んでいます。それを前から順に突き合わせるので、全件の一覧をメモリに載せることはありません。10 万件を移したテストでは、ヒープの最大は数十 MiB でした（下の「計測」）。
- **プレフィックスごとの並列実行**：`--parallel N` を付けると、バケットを最上位のプレフィックス（`site001/`、`site002/` …）ごとに分けて、最大 N 個を同時に進めます。それぞれのプレフィックスの中で、`--workers` 件ずつコピーします（同時に動くコピーは N × workers 件）。
- **途中からの再開**：進み具合を、プレフィックスごとに「どのキーまで終わったか」としてファイルに保存します（既定では設定ディレクトリの `migrate/` の下。`--state FILE` で場所を指定、`--no-state` で保存しない）。止まったときに同じコマンドを実行し直すと、保存した位置から続けます。最初からやり直すときは `--fresh` を付けます。最後まで終わったあとの再実行は、全件を突き合わせ直します（最新のものはスキップします）。
- **自動での再開**：`--retry-until-done` を付けると、エラーで止まったとき（コピーに失敗した、通信が切れた、一覧の取得に失敗した）に、10 秒待ってから保存した位置から自動で再開します。待ち時間は 2 倍ずつ延ばし、最長 5 分です。1 時間続けて 1 件もコピーできなかったときと、待っても直らないエラー（`AccessDenied`、`InvalidAccessKeyId`、`SignatureDoesNotMatch`）のときは、そこで止まります。プロセスごと落ちる場合（停電や OS の再起動）に備えるなら、Docker の `--restart on-failure` か systemd の `Restart=on-failure` も併用します（完了すると終了コード 0 で止まるので、再起動はされません）。
- **事前診断を短くする**：`migrate plan` は全件を数えます。数が多いときは `--max-objects 1000000` のように上限を付けると、そこで数えるのをやめます（件数は「少なくともこれだけ」という下限になります）。数えている途中の経過は、5 秒ごとに標準エラー出力に出ます。

```sh
pinion migrate plan minio local --max-objects 1000000
pinion migrate run  minio local --parallel 16 --workers 16 --retry-until-done   # 止まっても自動で続きから
pinion migrate sync minio local --parallel 16 --workers 16 --remove
```

**計測**（Windows の 1 台で、移行元と移行先の Pinion を同じプロセスで動かしたもの。実際の環境では、ネットワークとディスクで変わります）：

| 件数 | コピー | 最新かどうかの突き合わせ（再開・sync） | ヒープの最大 |
|---|---|---|---|
| 2 万件（約 0.5KB〜1KB） | 1 秒に約 560 件 | 1 秒に約 76,000 件 | 46MiB |
| 10 万件（同じ） | 1 秒に約 74 件 | 1 秒に約 200,000 件 | 109MiB（2 台の Pinion を含む） |

10 万件でコピーが遅くなったのは、移行先の Pinion が、キーの一覧をメモリ上の並べた配列で持っているためです（件数が増えるほど、1 件の追加が遅くなります）。移行の処理自体のメモリは、件数によらずほぼ一定でした。

2 億件では、コピーそのものに日の単位の時間がかかります。初回のコピーは MinIO を動かしたまま `run` で進めます。最後の `sync` は差分だけを移し、ほとんどのオブジェクトは突き合わせでスキップされます。そのため、書き込みを止めておく時間を短くできます。

## 9. その場での引き継ぎ（`--minio-takeover`）

データをコピーせずに、止めた MinIO のデータの上で Pinion を動かします。コピー先の容量が足りないときや、件数が多すぎてコピーに時間がかかりすぎるときに使います。

```sh
# MinIO を止めてから。MinIO のデータは読み取り専用でマウントする
docker run -d --name pinion -p 9000:9000 -p 9001:9001 --env-file pinion.env \
  -v /srv/minio/data:/minio:ro -v /srv/pinion:/data \
  ghcr.io/paps-jp/pinion:<版> server /data --minio-takeover /minio --console-address :9001
```

- **読み出し**：MinIO が書いたオブジェクトを、その場で MinIO の形式のまま読みます。中身、ETag、バージョン ID、更新日時、メタデータ、タグ、Object Lock は、そのまま見えます。
- **書き込み**：新しい書き込み、上書き、削除は、すべて Pinion のデータディレクトリ（`/data`）に入ります。
  - MinIO のオブジェクトを変更するときは、そのキーの全バージョンを、まず Pinion の形式に写します（copy-up）。そのあとの処理は、Pinion の通常の規則（バージョン管理、Object Lock）に従います。
  - バージョン管理のないバケットで、保護のかかっていないオブジェクトを上書きまたは削除するときは、写さずに「隠す」印だけを残します。
- **一覧**：両方を、キーの順に重ねて見せます。全件をメモリに集めることはしません。
- **バケット**：最初の起動時に、MinIO のバケットを作成日時と設定（ポリシー、ライフサイクル、バージョン管理、タグ、Object Lock など）ごと取り込みます。
- **MinIO のファイルは書き換えません**（`:ro` でマウントできます）。Pinion を止めて MinIO を起動すれば、元の状態に戻ります。ただし、Pinion で受けた変更は MinIO には入っていないので、戻す必要があれば `pinion migrate run` で写します。
- **IAM**：起動のたびに、MinIO の IAM ユーザー（鍵・状態・ポリシーの名前）とサービスアカウント（鍵・親・名前・埋め込みのポリシー・有効期限・状態）を取り込みます。グループと独自のポリシーの中身は引き継がないので、作り直します（`pinion minio check` で件数が分かります）。root の鍵は、同じ値で起動します（root のサービスアカウントの親になるため）。
- **事前の確認**：`pinion minio check /srv/minio/data --sample 20000` で、Pinion が読めることを確かめます。MinIO を動かしたままでも実行できます（読み取りのみ）。

Pinion 側のキーの索引はディスクに持つので（[disk-format.md](disk-format.md)）、新しい書き込みが何億件になっても、メモリと起動時間はほぼ一定です。

### Pinion の形式への書き換え（`pinion admin convert`）

引き継いだあと、MinIO のオブジェクトを裏で 1 件ずつ Pinion の形式に写し、MinIO 側のファイルを消していきます。

```sh
pinion admin convert start local --rate 200 --workers 4   # 1 秒あたりの件数の上限と、同時に処理する件数
pinion admin convert status local                         # 進み具合（バケットごとの件数、速さ、失敗）
pinion admin convert pause local                          # 止める（start で続きから）
```

- **写し方**：キーの全バージョンを、そのまま写します。バージョン ID、更新日時、ETag、メタデータ、タグ、Object Lock は変わりません。
- **MinIO 側の削除**：写したキーの MinIO のファイルは、**30 秒後**に消します。写す前に読み始めていた読み出しを、最後まで読ませるためです。そのキーの下にある別のキーには触りません。
- **続きから進む**：進み具合は `.pinion.sys/convert.json` に保存します。サーバーを再起動しても、続きから進みます。
- **終わり方**：最後に、もう一度全体をたどります。何も残っていなければ、そのバケットは完了です。すべて完了したら、`--minio-takeover` を外して普通の Pinion として動かせます。
- **空き容量**：データディレクトリの空きが 5% を切ると、一時停止します。1 件ずつ「写してから消す」ので、使う容量はほとんど増えません。
- **始める条件**：MinIO のデータが読み取り専用（`:ro`）でマウントされていると、始められません。書き込めるようにマウントし直してから始めます。
- **注意**：**書き換えを始めると、MinIO をそのデータで起動し直すことはできなくなります**（切り戻しは、書き換えを始める前までです）。
- **ライフサイクルのルール**：引き継いでいる間のスキャンは、Pinion 側に入ったキーだけを対象にします。MinIO 側の古い版は、写したあとに Pinion のスキャンが期限に従って消します。

### 未対応のこと

- **MinIO が暗号化または圧縮したオブジェクト**：読み出しも変更もできません（`pinion minio check` で件数が分かります）。
