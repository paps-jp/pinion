---
title: MinIO からの移行
description: MinIO のデータを Pinion に移す 3 つの方法（S3 経由のコピー、止めたドライブからの取り込み、その場での引き継ぎ）の選び方と、手順・確認・切り替えをまとめます。
---

Pinion は、MinIO で動いているシステムを止める時間をなるべく短くして移せるように作っています。データの移し方は 3 つあります。動いている MinIO から S3 API でコピーする方法、止めた MinIO のドライブ（データディレクトリ）を直接読んで取り込む方法、そして MinIO のデータをコピーせずにその場で Pinion から配信する方法です。どの方法でも、MinIO と同じ環境変数・ポート・ヘルスチェック URL がそのまま使えるので、アプリの設定はほとんど変えずに済みます。このページでは、方法の選び方、引き継がれるもの、それぞれの手順、確認のしかた、切り替えのチェックリストを説明します。

## 方法を選ぶ

| | S3 経由でコピー | ドライブから取り込み | その場で引き継ぎ |
|---|---|---|---|
| コマンド | `pinion migrate plan` / `run` / `sync` | `pinion migrate import` | `pinion server /data --minio-takeover /minio` のあと `pinion admin convert start` |
| MinIO を止めるか | 止めずにコピーできます。最後の差分コピーの間だけ書き込みを止めます | 止めてから読みます | 止めてから切り替えます |
| 移行元 | MinIO に限らず、S3 互換のサーバーならどれでも | 止めた MinIO のドライブ（`xl-single`・`xl`） | 止めた MinIO のドライブ（`xl-single`・`xl`） |
| 移行先の空き容量 | 移行元と同じだけ必要 | 移行元と同じだけ必要 | 新しく書いた分だけ（書き換えは 1 件ずつ写してから消します） |
| 書き込みを止める時間 | 最後の `sync` の間だけ | 取り込みが終わるまで | Pinion を起動し直す間だけ |
| バージョン ID と更新日時 | 新しくなります | 新しくなります | そのまま残ります |
| MinIO が暗号化・圧縮したオブジェクト | 移せます（SSE-C は鍵がないので失敗します） | 読めません | 読めません |
| Pinion の構成 | 1 台でも分散構成でも | 1 台でも分散構成でも | データディレクトリ 1 つの Pinion だけ |
| 切り戻し | いつでもできます（MinIO は変わりません） | いつでもできます（ドライブは読むだけです） | 書き換え（`admin convert`）を始める前まで |

迷ったら、次の順に考えます。

- MinIO を止められない、または移行元が MinIO 以外の S3 サーバーなら、**S3 経由でコピー**します。いちばん安全で、どの構成にも使えます。
- MinIO が起動しない、または MinIO のプロセスを通さずにディスクの速さで読みたいなら、**ドライブから取り込み**ます。パリティ（冗長データ）の数までなら、欠けたドライブがあっても読めます。
- 移行先にコピーするだけの空きがない、またはオブジェクトが多すぎてコピーに日数がかかるなら、**その場で引き継ぎ**ます。

> [!TIP]
> rclone などの汎用の S3 コピーツールでも移せます。ただし、事前の診断、1 件ごとの中身の照合、バージョン履歴・Object Lock・バケット設定の引き継ぎはありません。詳しくは[汎用のツールで移す](#汎用のツールで移す)を見てください。

## 引き継がれるもの・引き継がれないもの

| 項目 | S3 経由でコピー・ドライブから取り込み | その場で引き継ぎ |
|---|---|---|
| バケット | 同じ名前で作ります | 作成日時ごと取り込みます |
| オブジェクトの中身 | 1 件ずつ中身の一致を確かめてコピーします | MinIO の形式のまま読みます |
| Content-Type、`x-amz-meta-*`、Cache-Control、Content-Disposition、Content-Encoding、Content-Language、Expires | 引き継ぎます（gzip で保存されたものも展開しません） | そのまま見えます |
| オブジェクトのタグ | 引き継ぎます | そのまま見えます |
| 古いバージョンと削除マーカー | `--versions all` を付けると、古い順に再現します。付けないと最新版だけです | そのまま見えます |
| バージョン ID | 新しく振り直します（順番と中身は同じです） | 変わりません |
| 最終更新日時（Last-Modified） | コピーした時刻になります（S3 の仕様で変えられません） | 変わりません |
| マルチパートで上げたオブジェクトの ETag | 中身は同じですが、値が変わることがあります | 変わりません |
| Object Lock | バケットを Object Lock 付きで作り、既定の保持期間を移します。期限切れでない保持期限とリーガルホールドも移します | そのまま効きます |
| バケットポリシー、バケットのタグ、ライフサイクル、CORS、既定の暗号化、バージョニングの状態 | オブジェクトのあとに移します。移行先にすでにある設定は残します | MinIO が保存している設定を取り込みます |
| ライフサイクルの経過日数 | コピーした時刻から数え直しになります | 元の日時から数えます |
| 通知の設定 | 移りません。`pinion events add` で作り直します | 設定は取り込みますが、通知先は Pinion 側で設定します |
| バケットのレプリケーション | 移りません。`pinion replicate add` で作り直します | 設定は取り込みますが、複製先は `pinion replicate add` で設定し直します |
| IAM（ユーザー、グループ、ポリシー、サービスアカウント） | 移りません。作り直します | ユーザーとサービスアカウントを取り込みます（下の注意を見てください） |
| root の認証情報 | Pinion を同じ `MINIO_ROOT_USER` / `MINIO_ROOT_PASSWORD` で起動します | 同じ |
| MinIO だけの設定（バケットのクォータ、ILM の階層、サイトレプリケーション、KMS の鍵） | 移りません | 移りません |

暗号化と圧縮については、方法によって結果が変わります。

- **S3 経由でコピー**：SSE-S3・SSE-KMS のオブジェクトは、MinIO が復号した平文を読んでコピーします。移行先で暗号化したいときは、コピーの前に `pinion encrypt set` でバケットの既定を設定しておきます（バケットの既定の暗号化はオブジェクトのあとに移るためです）。SSE-C（利用者が鍵を渡す方式）のオブジェクトは、鍵がないので失敗します。
- **ドライブから取り込み・その場で引き継ぎ**：MinIO が暗号化または圧縮したオブジェクトは読めません。件数は `pinion minio check` で分かります。これらは MinIO を起動して、S3 経由でコピーします。

> [!NOTE]
> その場での引き継ぎでは、Pinion は起動のたびに MinIO の IAM ユーザーを取り込もうとします。アクセスキー・シークレットキー・有効か無効か・付いているポリシーの名前を引き継ぎます。ただし、Pinion にないポリシーの名前は外して取り込み、ログに警告を出します。サービスアカウントも、アクセスキー・シークレットキー・親のユーザー・名前・埋め込みのポリシー・有効期限・有効か無効かを引き継いで取り込みます。埋め込みのポリシーが読めないものと、親のユーザーが Pinion にないものは、元より広い権限にならないよう取り込まずにログに名前を出します。グループと、独自のポリシーの中身は取り込みません。MinIO が IAM の情報を KMS で暗号化している場合も読めないため、そのユーザーは取り込まずにログに名前を出します。取り込んだ結果は `pinion admin user ls local` と `pinion admin svcacct ls local` で確かめ、足りないものは作り直します。

IAM を作り直すときは、MinIO と同じアクセスキーとシークレットキーを指定できます。アプリの設定は変えずに済みます。組み込みポリシーの `readwrite`、`readonly`、`writeonly`、`consoleAdmin`、`diagnostics` は MinIO と同じ名前です。

```sh
pinion admin user add local app-backend SAME_SECRET_AS_MINIO --policy readwrite
pinion admin policy create local reports-read ./reports-read.json
pinion admin policy attach local reports-read --user app-backend
```

まとめて作るときは `pinion apply -f pinion.yaml local` を使えます。詳しくは[ユーザーと権限](/iam/)を見てください。

## 事前に MinIO のドライブを調べる

ドライブから取り込むときと、その場で引き継ぐときは、先に `pinion minio check` で Pinion が読めることを確かめます。ドライブを読むだけなので、MinIO を動かしたままでも実行できます（その間に書き換わったオブジェクトは、失敗として出ることがあります）。

1. MinIO のドライブのパスを指定して実行します。複数のドライブは、MinIO と同じ `{1...N}` の書き方で指定できます。

   ```sh
   pinion minio check /srv/minio/data
   pinion minio check '/mnt/disk{1...4}/minio' --sample 20000
   ```

2. 結果を確かめます。

   ```text
   MinIO deployment 8c4a1251-898b-4428-a4ec-23110542c086: format xl, 1 set(s), 4 drive(s); checked a sample of up to 20000 keys per bucket in 2m3s

   BUCKET                     KEYS   VERSIONS       SIZE    READ OK   INLINE      MPU      SSE    COMPR   FAILED  XL.META
   backups                    1204       3611    35.2GiB       1204      310       96        0        0        0  1.3:1204
   photos                    52311      52311    12.3GiB      20000    40122       12        0        0        0  1.3:52311
     3 keys are below another key (MinIO serves them but does not list them)

   IAM entries kept by MinIO (recreate them on Pinion): users 4, policies 2
   ```

   - `SSE`・`COMPR` は、MinIO が暗号化・圧縮したため Pinion が直接読めないオブジェクトの数です。0 でなければ、その分は S3 経由でコピーします。
   - `FAILED` は、読めなかったか、中身が ETag と一致しなかったオブジェクトの数です。1 件でもあると、終了コードが 1 になります。
   - `XL.META` は、メタデータの形式の版と件数です。Pinion が読めるのは `1.3` です。
   - 「below another key」は、既存のキー `a` の下に置かれた `a/b` のようなキーです。MinIO の一覧には出ませんが、Pinion は取り込みの対象に含めます。
   - IAM の行は、MinIO が持っているユーザーやポリシーの数です。名前や中身は読みません。

| フラグ | 既定値 | 意味 |
|---|---|---|
| `--sample N` | `10000` | バケットごとに、最上位のプレフィックスに散らして N 件を読んで確かめます |
| `--all` | | すべてのキーを読んで確かめます |
| `--no-read` | | メタデータだけを読み、中身は読みません |
| `--buckets a,b` | すべて | 調べるバケットを絞ります |
| `--prefix P` | | 調べるキーをプレフィックスで絞ります |

> [!NOTE]
> 読める形式は、MinIO の `xl-single`（1 ドライブ）と `xl`（イレイジャーコーディング）の xl.meta 1.3 です。形式は、MinIO が書き出したファイルを外から観察して割り出したもので、観察した版以外では違う可能性があります。古い形式（`xl.json`）は読めません。調べた内容は [docs/minio-format.md](https://github.com/paps-jp/pinion/blob/main/docs/minio-format.md) にあります。

## 方法 1：S3 経由でコピーする

MinIO を動かしたまま、S3 API でオブジェクトとバケットの設定をコピーします。何度実行しても、すでに移したものはスキップするので、初回のコピーを MinIO を動かしたまま進めておき、最後に差分だけを移して切り替えます。

1. 移行先の Pinion を起動します。手元で起動すると、接続先の別名 `local` が自動で登録されます。

   ```sh
   MINIO_ROOT_USER=admin MINIO_ROOT_PASSWORD=change-me-please pinion server /data
   ```

2. 移行元の MinIO を別名で登録します。mc の `MC_HOST_<別名>` 環境変数もそのまま使えます。

   ```sh
   pinion alias set minio http://minio.example.com:9000 ACCESS_KEY SECRET_KEY
   # または
   export MC_HOST_minio=http://ACCESS_KEY:SECRET_KEY@minio.example.com:9000
   ```

3. 事前診断をします。何が移り、何が移らないか、手作業が要るものは何かを表示します。何も変更しません。

   ```sh
   pinion migrate plan minio local
   ```

   ```text
   Migration plan: minio (http://minio.example.com:9000, server "MinIO") -> local (http://127.0.0.1:9000, server "Pinion")

   BUCKET                      OBJECTS       SIZE  ON TARGET  NOTES
   backups                        1204    35.2GiB          -  [partial] versioning enabled; [partial] object lock / retention
   photos                        52311    12.3GiB          -  [info] bucket policy; [ok] tags on 12/50 sampled objects
   TOTAL                         53515    47.5GiB

   ...
   Will NOT be migrated:
     - Last-Modified timestamps (they become the copy time; S3 does not allow setting them)
     ...
   Next: pinion migrate run minio local   (resumable; add --dry-run to preview)
   ```

   `BLOCKERS` の欄が出たら、そのバケットやキーは移せません（例：1024 バイトを超えるキー）。先に直します。数えている途中の経過は、5 秒ごとに標準エラー出力に出ます。

4. 移行先を準備します。IAM のユーザーとポリシーを作り直し、必要なら KMS の鍵（`PINION_KMS_SECRET_KEY` または `MINIO_KMS_SECRET_KEY`）と、暗号化の既定（`pinion encrypt set`）、通知（`pinion events add`）を設定します。

5. 初回のコピーをします。MinIO は動かしたままでかまいません。バージョン履歴も移すときは `--versions all` を付けます。

   ```sh
   pinion migrate run minio local --versions all --workers 8
   ```

   ```text
   progress is saved to /home/you/.pinion/migrate/3f1c0a9d2b7e4c51.json: if the run stops, the same command resumes it (--fresh starts over)
   bucket  backups
   config  backups: object lock configuration: copied
   bucket  photos
   config  photos: bucket policy: copied

   buckets 2, copied 56922 (47.5GiB, 56922 verified end to end), skipped 0 (already up to date), removed 0, failed 0, in 41m12.08s
   bucket settings: 2 copied, 0 not copied (see the warnings)
   ```

   途中で止まっても、同じコマンドを実行し直せば続きから進みます。

6. 切り替えの直前に、MinIO への書き込みを止めて、差分だけをコピーします。

   ```sh
   # 最新版だけを移している場合：移行元で消したものは移行先からも消す
   pinion migrate sync minio local --remove
   # バージョン履歴を移している場合：増えたバージョンと削除マーカーを続けて再現する
   pinion migrate sync minio local --versions all
   ```

7. 結果を確かめ（[移行の結果を確かめる](#移行の結果を確かめる)）、アプリの接続先を Pinion に切り替えます。

> [!WARNING]
> `migrate sync --remove` は、移行元にないオブジェクトを移行先から削除します。移行先の Pinion にだけ書いたデータがあるときは、使う前に `--dry-run` で何が消えるかを確かめてください。`--remove` は `--versions all` と同時には使えません。

### コピーするときの照合

`migrate run`・`sync`・`import` は、1 件コピーするたびに次を確かめます。一致しなければ失敗として扱い、自動で 3 回まで再試行します。

1. 移行元から読んだバイト数が Content-Length と一致すること。
2. マルチパートでなく暗号化もされていないオブジェクトは、読んだバイト列の MD5 が移行元の ETag と一致すること。
3. 移行元から読んだバイト列の CRC64NVME が、Pinion が保存したあとに計算した CRC64NVME と一致すること（末端から末端までの照合）。

移行先にすでにあるオブジェクトは、サイズが同じで、ETag が同じか移行先のほうが新しければ、コピーせずにスキップします。

### フラグ

| フラグ | 使えるコマンド | 既定値 | 意味 |
|---|---|---|---|
| `--buckets a,b` | すべて | すべて | 移すバケットを絞ります。`ALIAS/BUCKET` の形で 1 つだけ指定することもできます |
| `--workers N` | `run`・`sync`・`import` | `4` | 1 つの流れの中で同時に進めるコピーの数（1〜256） |
| `--parallel N` | `run`・`sync`・`import` | `1` | バケットを最上位のプレフィックスごとに分け、最大 N 個を同時に進めます（同時のコピーは N × workers） |
| `--versions latest\|all` | `run`・`sync`・`import` | `latest` | `all` で古いバージョンと削除マーカーも古い順に再現します |
| `--remove` | `sync` | | 移行元にないオブジェクトを移行先から削除します |
| `--dry-run` | `run`・`sync`・`import` | | 何をするかを表示するだけで、何も変更しません |
| `--retry-until-done` | `run`・`sync`・`import` | | エラーで止まったら、保存した位置から自動で再開します |
| `--state FILE` | `run`・`sync`・`import` | 設定ディレクトリの `migrate/` の下 | 進み具合を保存するファイル |
| `--no-state` | `run`・`sync`・`import` | | 進み具合を保存しません |
| `--fresh` | `run`・`sync`・`import` | | 保存した進み具合を無視して最初からやり直します |
| `--verbose`、`-v` | `run`・`sync`・`import` | | 1 件ごとに結果を表示します |
| `--sample N` | `plan`・`import --plan` | `50` | タグや暗号化を調べるために中身を見る件数 |
| `--max-objects N` | `plan`・`import --plan` | `0`（上限なし） | バケットごとに N 件で数えるのをやめます（件数は下限になります） |
| `--plan` | `import` | | 取り込まずに、事前診断だけをします |
| `--output json` | すべて | | 1 件ごとに JSON の行で出力します |

### オブジェクトが非常に多いとき

`migrate run`・`sync`・`import` は、移行元と移行先の一覧をキーの順に前から突き合わせるので、件数が数億件になってもメモリはほぼ一定です。

- **並列に進める**：`--parallel 16 --workers 16` のように、プレフィックスごとの並列とプレフィックスの中の並列を組み合わせます。
- **止まっても続きから**：進み具合を、プレフィックスごとに「どのキーまで終わったか」として保存します。同じコマンドを実行し直すと続きから進みます。最後まで終わったあとの実行は、全件を突き合わせ直します（最新のものはスキップします）。
- **自動で再開する**：`--retry-until-done` を付けると、コピーの失敗・通信の切断・一覧の失敗で止まったとき、10 秒待って再開します。待ち時間は 2 倍ずつ延ばし、最長 5 分です。1 時間続けて 1 件もコピーできなかったときと、待っても直らないエラー（`AccessDenied`、`InvalidAccessKeyId`、`SignatureDoesNotMatch` など）のときは止まります。
- **事前診断を短くする**：`migrate plan` は全件を数えます。`--max-objects 1000000` のように上限を付けると、そこで数えるのをやめます。

```sh
pinion migrate plan minio local --max-objects 1000000
pinion migrate run  minio local --parallel 16 --workers 16 --retry-until-done
pinion migrate sync minio local --parallel 16 --workers 16 --remove
```

> [!TIP]
> プロセスごと落ちる場合（停電や OS の再起動）に備えるなら、systemd の `Restart=on-failure` や Docker の `--restart on-failure` と組み合わせます。最後まで終わると終了コード 0 で止まるので、再起動はされません。

## 方法 2：止めた MinIO のドライブから取り込む

止めた MinIO のドライブを Pinion が直接読み、S3 API で移行先に書き込みます。MinIO のプロセスは要りません。内部では、読み取り専用の S3 サーバーを `127.0.0.1` の空いているポートに一時的に立て、それを移行元にして `migrate run` と同じ処理をします。そのため、フラグと照合は方法 1 と同じです。

1. `pinion minio check` でドライブを調べます（[事前に MinIO のドライブを調べる](#事前に-minio-のドライブを調べる)）。

2. MinIO を止めます。動いたままだと、読んでいる途中に変わったファイルが ETag の照合で失敗します。

3. 移行先の Pinion を起動します。移行先は 1 台でも分散構成でもかまいません。移行元と同じだけの空き容量が必要です。

4. 事前診断をします。

   ```sh
   pinion migrate import /srv/minio/data local --plan
   ```

   ```text
   MinIO deployment 8c4a1251-898b-4428-a4ec-23110542c086: 1 erasure set(s), 4 drive(s) opened read-only. Stop MinIO before importing: files that change while they are read fail their ETag check.
   ...
   Next: pinion migrate import /srv/minio/data local --versions all   (resumable; add --dry-run to preview)
   ```

5. 取り込みます。複数のドライブは、MinIO と同じ省略記法で指定します。

   ```sh
   pinion migrate import /srv/minio/data local --versions all
   pinion migrate import '/mnt/disk{1...4}/minio' local --versions all
   ```

   ```text
   bucket  backups
   config  backups: object lock configuration: copied
   bucket  photos
   config  photos: bucket policy: copied

   buckets 2, copied 56922 (47.5GiB, 56922 verified end to end), skipped 0 (already up to date), removed 0, failed 0, in 18m40.51s
   ```

6. 同じコマンドをもう一度実行し、すべてが `skipped` になることを確かめます。そのあと、[移行の結果を確かめる](#移行の結果を確かめる)の手順で確認し、アプリの接続先を切り替えます。

取り込みでは、通常の照合に加えて次を確かめます。

- パリティを計算し直してシャード（分割したデータの断片）と突き合わせます。壊れたシャードが 1 つなら、それを見つけて直してから読みます。
- 全体を ETag と照合します。マルチパートの ETag（パートごとの MD5 の MD5）も照合します。

> [!NOTE]
> 元のドライブには書き込みません。読み取り専用で開き、作業用の状態は一時ディレクトリに置きます。取り込んだあとも、MinIO をそのまま起動し直せます。パリティの数までなら、欠けたドライブがあっても復元して読めます。`--remove` は取り込みでは使えません。

## 方法 3：その場で引き継いで、裏で書き換える

データをコピーせずに、止めた MinIO のデータの上で Pinion を動かします。MinIO が書いたオブジェクトは、その場で MinIO の形式のまま読みます。新しい書き込み・上書き・削除は、すべて Pinion のデータディレクトリに入ります。そのあと、`pinion admin convert` で MinIO のオブジェクトを 1 件ずつ Pinion の形式に写し、MinIO 側のファイルを消していきます。

### 引き継いでいる間の動き

- **読み出し**：中身、ETag、バージョン ID、更新日時、メタデータ、タグ、Object Lock は、MinIO のときのまま見えます。
- **書き込み**：MinIO のオブジェクトを変更するときは、そのキーの全バージョンを、先に Pinion の形式に写します（copy-up）。そのあとは、Pinion の通常の規則（バージョン管理、Object Lock）に従います。バージョン管理のないバケットで、保護のかかっていないオブジェクトを上書き・削除するときは、写さずに「隠す」印だけを残します。
- **一覧**：両方のキーを、キーの順に重ねて見せます。全件をメモリに集めることはしません。
- **バケット**：最初の起動時に、MinIO のバケットを作成日時と設定（ポリシー、ライフサイクル、バージョン管理、タグ、Object Lock など）ごと取り込みます。
- **MinIO のファイル**：書き換えを始めるまでは、1 つも書き換えません。読み取り専用でマウントできます。
- **ライフサイクル**：引き継いでいる間の走査は、Pinion 側に入ったキーだけが対象です。MinIO 側の古いバージョンは、書き換えたあとに Pinion の走査が期限に従って消します。
- **整合性の検査**：`pinion verify` が調べるのは Pinion 側に入ったデータだけです。MinIO 側は `pinion minio check --all` で調べます。

> [!CAUTION]
> 切り戻し（MinIO に戻すこと）ができるのは、`pinion admin convert start` で書き換えを始める**前まで**です。書き換えが始まると MinIO 側のファイルが消えていくため、MinIO をそのデータで起動し直すことはできなくなります。書き換えを始める前に、引き継いだ状態でアプリが問題なく動くことを十分に確かめてください。

### Docker での手順

ここでは、MinIO を Docker で `/srv/minio/data` に保存していたとして、同じホストの Pinion に切り替える例を示します。Pinion のデータディレクトリには、MinIO とは別の `/srv/pinion` を使います。

**準備**

1. MinIO を動かしたまま、ドライブを調べます。MinIO のデータを読み取り専用でマウントして、`pinion minio check` を実行します。

   ```sh
   docker run --rm -v /srv/minio/data:/minio:ro ghcr.io/paps-jp/pinion:{{version}} minio check /minio --sample 20000
   ```

   `SSE`・`COMPR` が 0 でないときは、その分を引き継げません。あとで方法 1 で移すか、引き継ぎ自体をやめて方法 1 を選びます。

2. 環境変数のファイル `pinion.env` を用意します。root の鍵は MinIO と同じ値にします。MinIO で使っていた通知の変数（`MINIO_NOTIFY_WEBHOOK_*` など）も、そのまま書けます。

   ```ini
   MINIO_ROOT_USER=admin
   MINIO_ROOT_PASSWORD=the-same-password-as-minio
   ```

3. Pinion のデータディレクトリを作ります。Pinion のイメージは UID 65532 の一般ユーザーで動くので、そのユーザーが書き込めるようにします。

   ```sh
   sudo mkdir -p /srv/pinion
   sudo chown 65532:65532 /srv/pinion
   ```

**切り替え**

1. MinIO を止めます。

   ```sh
   docker stop minio
   ```

2. MinIO のデータを**読み取り専用（`:ro`）**でマウントして、Pinion を起動します。ポートは MinIO と同じにしておくと、アプリの設定を変えずに済みます。

   ```sh
   docker run -d --name pinion -p 9000:9000 -p 9001:9001 --env-file pinion.env \
     -v /srv/minio/data:/minio:ro -v /srv/pinion:/data \
     ghcr.io/paps-jp/pinion:{{version}} server /data --minio-takeover /minio
   ```

   MinIO が複数のドライブを使っていたときは、ドライブごとにマウントして、省略記法で渡します（例：`--minio-takeover '/minio{1...4}'`）。`--minio-takeover` の代わりに、環境変数 `PINION_MINIO_TAKEOVER` でも指定できます。

3. 起動したことを確かめます。起動時の表示に、MinIO のデータをその場で配信している行が出ます。

   ```sh
   docker logs pinion
   ```

   ```text
     MinIO      : deployment 8c4a1251-898b-4428-a4ec-23110542c086 served in place (read-only; changes go to the data directory)
   ```

4. 中身を確かめます。コンテナの中では、接続先の別名 `local` が自動で登録されています。

   ```sh
   docker exec pinion pinion ls local
   docker exec pinion pinion ls --versions local/backups
   docker exec pinion pinion admin user ls local
   ```

   アプリから読み書きし、MinIO のときと同じ結果になることを確かめます。足りない IAM ユーザーやポリシーは、ここで作り直します。

5. しばらく引き継いだ状態で運用します。問題があれば、`docker stop pinion` のあと `docker start minio` で MinIO に戻せます。ただし、Pinion で受けた変更は MinIO には入っていません。

**書き換え（ここから先は切り戻せません）**

1. Pinion を止め、MinIO のデータを**書き込めるように**マウントし直して、Pinion を起動し直します。書き換えでは MinIO のファイルを消すので、`/srv/minio/data` の中身を UID 65532 が書き換えられるようにしておきます。

   ```sh
   docker rm -f pinion
   sudo chown -R 65532:65532 /srv/minio/data
   docker run -d --name pinion -p 9000:9000 -p 9001:9001 --env-file pinion.env \
     -v /srv/minio/data:/minio -v /srv/pinion:/data \
     ghcr.io/paps-jp/pinion:{{version}} server /data --minio-takeover /minio
   ```

2. 書き換えを始めます。`--rate` で 1 秒あたりの件数の上限を、`--workers` で同時に処理する件数を指定します。

   ```sh
   docker exec pinion pinion admin convert start local --rate 200 --workers 4
   ```

3. 進み具合を確かめます。

   ```sh
   docker exec pinion pinion admin convert status local
   ```

   ```text
   Conversion of the MinIO data: running (limit 200 keys/s, 4 workers, now 198 keys/s)
   started 2026-11-30 10:00
     backups              converted 1,204 (35.2GiB), MinIO files removed 1,204, failed 0, done
     photos               converted 20,113 (4.7GiB), MinIO files removed 20,050, failed 0, pass 1 at "2026/07/IMG_0412.jpg"
   ```

   昼間の負荷が気になるときは、`pause` で止めて、夜に `start` で続きから進めます。

   ```sh
   docker exec pinion pinion admin convert pause local
   docker exec pinion pinion admin convert start local --rate 500 --workers 8
   ```

4. すべてのバケットが `done` になったら、`--minio-takeover` と MinIO のマウントを外して、普通の Pinion として起動し直します。

   ```sh
   docker rm -f pinion
   docker run -d --name pinion -p 9000:9000 -p 9001:9001 --env-file pinion.env \
     -v /srv/pinion:/data ghcr.io/paps-jp/pinion:{{version}} server /data
   docker exec pinion pinion verify local
   ```

> [!WARNING]
> 書き換えが終わる前に `--minio-takeover` を外して起動すると、まだ MinIO 側にあるオブジェクトが見えなくなります。必ず、すべてのバケットが `done` になってから外してください。

### 書き換えの動き

| 項目 | 動き |
|---|---|
| 写し方 | キーの全バージョンを、バージョン ID・更新日時・ETag・メタデータ・タグ・Object Lock を変えずに写します |
| 小さなオブジェクト | v1.0.0-rc.13 からは、1 パートの小さなバージョンを、PUT と同じように `meta.json` の中に入れます。ファイルは 2 つではなく 1 つで済みます。大きなバージョンとマルチパートのバージョンは、データファイルに書きます |
| MinIO 側の削除 | 写したキーの MinIO のファイルを **30 秒後**に消します。写す前に読み始めていた読み出しを、最後まで読ませるためです。そのキーの下にある別のキーには触りません |
| 続きから進む | 進み具合を、Pinion のデータディレクトリの `.pinion.sys/convert.json` に保存します。サーバーを再起動しても続きから進みます |
| 終わり方 | 1 周したら、もう一度最初からたどります。写すものが何も残っていなければ、そのバケットは `done` です |
| 空き容量 | データディレクトリの空きが 5% を切ると、`waiting: low disk space` と表示して一時停止します。1 件ずつ「写してから消す」ので、使う容量はほとんど増えません |
| 始める条件 | MinIO のデータに書き込めないと（`:ro` でマウントしているなど）、始められません |

| フラグ | 既定値 | 意味 |
|---|---|---|
| `--rate N` | 上限なし | 1 秒あたりに写すキーの数の上限 |
| `--workers N` | `4` | 同時に写すキーの数（1〜64） |

> [!NOTE]
> `start` を実行するたびに、フラグの値で設定し直します。`--rate` を省くと上限なしになるので、上限を保ちたいときは毎回指定します。

## 汎用のツールで移す

Pinion は S3 互換なので、rclone や `mc mirror` のような汎用のコピーツールでも移せます。移行元が S3 互換であれば何でもかまいません。例えば rclone では、2 つの接続先を設定してから `rclone copy` や `rclone sync` を使います。

```sh
export RCLONE_CONFIG_SRC_TYPE=s3 RCLONE_CONFIG_SRC_PROVIDER=Minio \
  RCLONE_CONFIG_SRC_ENDPOINT=http://minio.example.com:9000 \
  RCLONE_CONFIG_SRC_ACCESS_KEY_ID=ACCESS_KEY RCLONE_CONFIG_SRC_SECRET_ACCESS_KEY=SECRET_KEY
export RCLONE_CONFIG_DST_TYPE=s3 RCLONE_CONFIG_DST_PROVIDER=Other \
  RCLONE_CONFIG_DST_ENDPOINT=http://127.0.0.1:9000 \
  RCLONE_CONFIG_DST_ACCESS_KEY_ID=admin RCLONE_CONFIG_DST_SECRET_ACCESS_KEY=change-me-please
rclone copy src:photos dst:photos
rclone check src:photos dst:photos
```

汎用のツールを使うときは、次の点に注意します。

- 移すのは最新版だけです。古いバージョン、削除マーカー、Object Lock の保持期限は移りません。
- バケットの設定（ポリシー、ライフサイクル、バージョニングなど）は移りません。先に Pinion 側で設定します。
- 事前の診断と、`pinion migrate` が行う 1 件ごとの照合はありません。
- `mc mirror` は、`mc` が内部で使う minio-go で Pinion をテストしているので動くはずですが、移行での使用は検証していません。

## 移行の結果を確かめる

`pinion migrate` は 1 件ごとに中身を照合していますが、切り替えの前に、次の確認をしておくと安心です。

1. **もう一度実行してスキップを確かめる**：同じ `run`（または `import`）を実行し直し、`copied 0`、`failed 0` で、すべて `skipped` になることを確かめます。

   ```text
   buckets 2, copied 0 (0B, 0 verified end to end), skipped 56922 (already up to date), removed 0, failed 0, in 1m2.33s
   ```

2. **保存したデータを検査する**：`pinion verify` で、Pinion に保存したデータを読み、壊れや欠けがないことを確かめます。読むだけで、何も変更しません。

   ```sh
   pinion verify local
   ```

   ```text
   verify finished: 56922 objects checked (ok=56922)
   All checked data is intact.
   ```

3. **移行の記録を残す**：`--output json` を付けると、1 件ごとの結果（バケット、キー、サイズ、照合したか）が JSON の行で出ます。ファイルに保存しておくと、何を移したかの記録（マニフェスト）として使えます。最後の行は全体の集計です。

   ```sh
   pinion migrate run minio local --versions all --output json > migrate-manifest.jsonl
   ```

   ```json
   {"type":"copied","bucket":"photos","key":"2026/07/IMG_0412.jpg","size":2481152,"verified":true}
   {"summary":{"buckets":2,"copied":56922,"skipped":0,"failed":0,"removed":0,"planned":0,"bytes":51002358272,"verified":56922,"configs":2,"configErrors":0,"unverified":0,"durationMs":2472080},"type":"summary"}
   ```

4. **件数と容量を比べる**：`pinion migrate plan minio local` を実行し直すと、`ON TARGET` の欄に移行先の件数が出ます。移行元の件数と比べます。

5. **アプリで確かめる**：代表的なオブジェクトを、アプリや `pinion cat`・`pinion stat` で読み、中身とメタデータを確かめます。

## 切り替えのチェックリスト

**事前**

- `pinion migrate plan`（または `pinion minio check`）を実行し、`BLOCKERS`、暗号化・圧縮されたオブジェクト、`Will NOT be migrated` の項目を確かめた。
- IAM のユーザー・グループ・ポリシー・サービスアカウントを、同じアクセスキーで Pinion に作った。
- root の鍵（`MINIO_ROOT_USER` / `MINIO_ROOT_PASSWORD`）を MinIO と同じにした。
- 通知の送り先（`MINIO_NOTIFY_*` または `PINION_NOTIFY_*`）とイベントの設定、レプリケーションを作り直した。
- TLS の証明書を、MinIO と同じ配置（`public.crt`・`private.key`、`CAs/`）で `--certs-dir` に置いた。
- 監視のヘルスチェック（`/minio/health/live`・`/minio/health/ready`）とメトリクス（`/minio/v2/metrics/cluster`）の URL が、そのまま使えることを確かめた。

**切り替え**

- MinIO への書き込みを止めた。
- 最後の差分（`migrate sync`）を流した。取り込み・引き継ぎなら MinIO を止めた。
- `failed 0` と `pinion verify` の結果を確かめた。
- アプリの接続先（DNS、ロードバランサー、環境変数）を Pinion に向けた。
- アプリから読み書きできることを確かめた。

**事後**

- 切り戻しに備えて、MinIO のデータを決めた期間は残す（その場で引き継いだ場合は、書き換えを始めるまで）。
- 不要になってから、MinIO のデータを片付ける。

## トラブルシューティング

| 症状 | 原因と対処 |
|---|---|
| `FAILED bucket/key: ...` が出る | 3 回再試行しても失敗したオブジェクトです。原因を直してから同じコマンドを実行し直すと、失敗したものだけを移します。`--retry-until-done` で自動で再開することもできます |
| SSE-C のオブジェクトが失敗する | 鍵がないため読めません。鍵を持つアプリから読み直して、Pinion に書き込みます |
| `the target already has a different history for this key` | `--versions all` で、移行先のそのキーに別の履歴があります。移行先でそのキーを削除して、実行し直します |
| `--remove cannot be combined with --versions all` | `--versions all` のときは、`--remove` を付けずに `migrate sync --versions all` を使います |
| `not retrying: AccessDenied cannot be fixed by waiting` | 鍵か権限の誤りです。`pinion alias set` の鍵と、移行元・移行先での権限を確かめます |
| 取り込みで ETag の照合に失敗する | MinIO が動いたままの可能性があります。MinIO を止めてから実行し直します |
| 取り込み・引き継ぎで、暗号化・圧縮されたオブジェクトが読めない | Pinion はこれらを直接読めません。MinIO を起動し、`pinion migrate run` で S3 経由でコピーします |
| `a MinIO takeover needs a single Pinion data directory (one drive, not a cluster)` | 引き継ぎは、データディレクトリが 1 つの Pinion でだけ使えます。分散構成に移すときは、方法 1 か方法 2 を使います |
| `this Pinion data directory took over MinIO deployment ..., not ...` | このデータディレクトリは、別の MinIO を引き継いだものです。新しいデータディレクトリを使います |
| `ConvertNotStarted: the MinIO data is read-only ...` | MinIO のデータを書き込めるようにマウントし直し、コンテナのユーザー（UID 65532）が書けることを確かめます |
| `NoTakeover` | `--minio-takeover` を付けずに起動したサーバーに `admin convert` を送っています |
| 書き換えが `waiting: low disk space` のまま進まない | データディレクトリの空きが 5% を切っています。空きを増やすと自動で再開します |
| 書き換えの `failed` が増える | `admin convert status` に出る失敗の理由を確かめます。暗号化・圧縮されたオブジェクトは写せないため、MinIO 側に残ります |
| `pinion minio check` が終了コード 1 で終わる | 読めないか、ETag と一致しないオブジェクトがあります。`FAILED` の行に出たキーを確かめます |

## 関連

- [互換性](/compat/)：S3 API と MinIO の互換性の一覧
- [ユーザーと権限](/iam/)：IAM のユーザーとポリシーの作り直し
- [暗号化](/encryption/)：KMS の鍵とバケットの既定の暗号化
- [イベント通知とフック](/events/)：通知の送り先の設定
- [レプリケーション](/replication/)：別拠点への複製の設定
- [本番での運用](/operations/)：TLS、メトリクス、診断
- [CLI リファレンス](/reference/cli/)：`pinion migrate`・`pinion minio`・`pinion admin convert` のすべてのフラグ
- [環境変数リファレンス](/reference/environment/)：`PINION_MINIO_TAKEOVER` と MinIO の環境変数の対応
- [移行ガイドの元の文書](https://github.com/paps-jp/pinion/blob/main/docs/migration-from-minio.md)
