---
title: レプリケーション
description: 新しく書いたバージョンを、別の S3（Pinion、MinIO、AWS S3 など）のバケットへ非同期・一方向でコピーし、拠点ごと失ったときに備えます。
---

レプリケーションは、バケットに新しく書いたバージョンを、別のサーバーのバケットへ自動でコピーする機能です。サーバーや拠点ごと失っても、別の場所にコピーが残ります。Pinion のレプリケーションは非同期・一方向です。書き込みはすぐに完了し、コピーは裏で送られます。送り先は S3 の API を話すサーバーなら何でもよく、別の Pinion、MinIO、AWS S3、Cloudflare R2 などに送れます。

## 管理画面でバックアップを組む

Pinion どうしなら、管理画面がレプリケーションを組みます。ユーザー、鍵、バケットを手で作る必要はありません。やり方は 2 つあります。

- **トポロジーで線を引く。** 同じ LAN のサーバーや、アドレスがわかるサーバーに使います。相手の管理者が、番号を見比べて許可します。
- **受け取りコード。** 線を引けない相手に使います。[受け取りコードで組む](#受け取りコードで組む)を見てください。

### トポロジーで線を引く

1. バケットをバックアップする側のサーバーで、「トポロジー」を開きます。真ん中が「このサーバー」です。まわりに、同じネットワークの Pinion が点線の箱で並びます。
   - 別のネットワークのサーバーは見つかりません。「サーバーを追加」を押し、`10.10.60.16:9000` のようなアドレスを入れます。
2. 「このサーバー」から相手の箱へドラッグします。キーボードやタッチ画面では、相手の箱を選び、「ここにバックアップを送る」を押します。
3. 次を選びます。
   - 送るバケット。最初は全部に印が付いています。
   - 「あとで作るバケットも送る」
   - 「削除も送り先に反映する」（最初は切）
4. 「つなぐ」を押します。`482 913` のような 6 桁の番号が出ます。
5. 相手の管理画面では、「トポロジー」の上に知らせが出ます。サイドバーの「トポロジー」にも件数が付きます。相手の管理者は「確かめる」を押します。番号が同じなら「許可」、違えば「断る」を押します。
6. 線が実線になり、バックアップが始まります。待つあいだ、ダイアログは閉じても構いません。このサーバーが 10 分まで待ち続けます。

相手の箱を押すと、バケットごとの状態が出ます。最新か、コピー中か、送れない理由です。そこから、バケットの追加、バックアップの停止、相手の管理画面を開くことができます。

CLI でも同じことができます。

```sh
pinion backup nearby local                               # 同じネットワークの Pinion
pinion backup connect local 10.10.60.16:9000 --future    # 番号を出して、許可を待ちます
pinion backup requests nas                               # 受け取る側
pinion backup approve nas 0dcb4d0c2a3b
```

注意：

- **番号。** 両方のサーバーが使い捨ての鍵の組を作り、共有の秘密を決めます。番号は、その秘密、2 つの公開鍵、受け取る側の証明書の指紋から作ります。ネットワークの途中に誰かが入ると、両側がそれぞれその誰かと秘密を決めるため、番号が違ってきます。だから、許可する前に番号を見比べてください。
- **サーバーの見つけ方。** トポロジーのページは、UDP のポート 9079 で問い合わせます（ブロードキャストと、マルチキャスト 239.255.80.73）。Pinion のサーバーは、名前、版、S3 の API と管理画面のポート、台数を答えます。秘密は答えません。答えないようにするには、`PINION_LAN_DISCOVERY=off` を設定します。答えないサーバーにも、「サーバーを追加」でアドレスを入れればつなげます。
- **上限。** 待っている要求は、1 台のサーバーにつき 8 件まで、同じアドレスからは 1 件までです。要求は 10 分で切れます。断ったアドレスからは、1 分のあいだ要求を受けません。
- **向き。** 線は「このサーバー」からしか引けません。相手からこちらへ送らせたいときは、相手の管理画面（地図の「相手の管理画面を開く」）で線を引いてください。

### 受け取りコードで組む

1. バックアップを持つ側のサーバーで、「保護」を開き、「バックアップを受け取る」を押します。`K7QM-2XRD-9FPA-HT3W` のような受け取りコードと、このサーバーのアドレスが出ます。コードは 15 分以内に 1 回だけ使えます。
2. バケットをバックアップする側のサーバーで、「保護」を開き、「バックアップを設定」を押して、コードを入れます。「まとめてコピー」で写した 1 行を貼っても構いません。その行にはアドレスも入っています。
   - 同じ LAN なら、コードだけで相手が見つかります。見つからなければ、アドレスを聞かれます。
3. 送り先の名前と版を確かめます。そのうえで次を選びます。
   - 送るバケット。最初は全部に印が付いています。
   - 「あとで作るバケットも送る」（最初は入）
   - 「削除も送り先に反映する」（最初は切）
4. 「始める」を押します。

そのあとは自動で進みます。

- 受け取る側のサーバーが作るもの：
  - この連携専用のユーザー。そのバケットにだけ書けるポリシーが付きます。
  - 送るバケットごとの、バージョン管理を有効にした受け取り用のバケット。名前は同じです。その名前が使われていれば `名前-送り元の名前` になります。
- 送る側のサーバーがすること：
  - バケットごとに送り先を登録します。送り先の証明書に固定します。
  - バケットのバージョン管理を有効にします。
  - 複製のルールを足し、すでにあるオブジェクトを送ります。

両方の管理画面に進み具合が出ます。送る側には、コピー中か、最新か、送れない理由が出ます。受け取る側には、送り元、バケット、最後に受け取った時刻が出ます。

止め方：

- 送る側で「やめる」を押すと、ルールを消し、受け取る側にも知らせます。送ったバックアップは残ります。
- 受け取る側で「受け取りをやめる」を押すと、その連携の鍵が使えなくなります。受け取ったデータは残ります。

CLI でも同じことができます。

```sh
pinion backup receive nas     # 受け取る側：コードを出します
pinion backup pair local K7QM-2XRD-9FPA-HT3W --address http://10.10.50.8:9000 --future
pinion backup status local
```

注意：

- **両方のサーバーとも、この版以降が要ります。** 古いサーバーはコードに答えません。
- **ポート。** 送る側のサーバーから、受け取る側の S3 のポート（既定は 9000）に届く必要があります。アドレスなしで LAN から見つけるときは、送る側が UDP のポート 9079 で問い合わせます（ブロードキャストと、マルチキャスト 239.255.80.73）。受け取る側は、コードが有効なあいだ、そのコードの問い合わせに答えます。`PINION_LAN_DISCOVERY=off` でも答えます。ファイアウォールで UDP 9079 が通らないときは、アドレスを入れてください。
- **コードと鍵。** 鍵と証明書の指紋は、コードから作った鍵で暗号化してやりとりします。そのため、HTTP でも盗み見られません。HTTPS で自己署名の証明書を使っていても、CA の設定は要りません。送る側は、見せられた証明書に固定します。
- **削除は、既定では送りません。** 送る側でオブジェクトを消しても、バックアップには残ります。誤って消したときや、ランサムウェアへの備えになります。バックアップを送り元とそろえる必要があるときだけ、「削除も送り先に反映する」を入れてください。
- **容量。** バージョン管理を有効にすると、両方のサーバーで、上書きや削除の前の版が残ります。その分の空きを用意してください。古い版は自動では消えません。
- MinIO、AWS S3 などへ送るときは、下の手順で手で設定します。

## 仕組み

1. 複製のルールに合うバージョンが書かれると、そのバージョンの複製の状態（`x-amz-replication-status`）が `PENDING` になり、ディスク上のキューに積まれます。
2. 送り先ごとのワーカーがキューから取り出し、送り先のバケットに PUT します。
3. 成功すると状態が `COMPLETED` になります。失敗すると `FAILED` になり、間隔を延ばしながら成功するまで送り直します。

| 複製するもの | 複製しないもの |
|---|---|
| 新しく書いたバージョン（PUT、CopyObject、マルチパートアップロードの完了） | ルールを設定する前からあるオブジェクト（`pinion replicate resync` で送ります） |
| 内容、Content-Type、ユーザーメタデータ、Cache-Control・Content-Disposition・Content-Encoding・Content-Language・Expires、タグ | バージョン ID（送り先では新しい ID が付きます） |
| 削除マーカー（`--delete-markers` を付けたとき） | `versionId` を指定した削除、ライフサイクルとゴミ箱による削除 |
| SSE-S3・SSE-KMS のオブジェクト（復号して送ります） | SSE-C のオブジェクト（サーバーに鍵がないため） |
| | Object Lock の保持期間とリーガルホールド、バケットの設定 |

## 始める前に

- 送り先のバケットを先に作っておきます。
- 送り先のアクセスキーを用意します。最低限、送り先のバケットに対して `s3:GetBucketVersioning`（登録時の接続確認）と `s3:PutObject` が必要です。タグを付けたオブジェクトには `s3:PutObjectTagging`、削除マーカーを複製するなら `s3:DeleteObject`、`pinion verify --replica` には `s3:GetObject` も要ります。
- 送り先の URL は、CLI を動かす PC からではなく、**送り元のサーバーから**届く必要があります。
- 送り先には HTTPS でつなぎます。SSE-S3・SSE-KMS のオブジェクトも、復号した内容が送られます。

## レプリケーションを設定する

例として、`local/prod` を、別拠点の Pinion の `dr/prod-copy` へ複製します。Console でも同じことができます。「保護レベル」ページで送り先を登録し、バケットの「設定」タブで追加します（[Console](/console/#バケットの設定)）。

1. 送り先を alias として登録します。

   ```sh
   pinion alias set dr https://dr.example.com:9000 ACCESS_KEY SECRET_KEY
   ```

   自己署名の証明書を使っているときは `--ca FILE` で CA を指定します。CA は送り元のサーバーにも渡ります。

2. レプリケーションを追加します。送り元のバケットのバージョニングは自動で有効になります。

   ```sh
   pinion replicate add local/prod --to dr/prod-copy --delete-markers
   ```

   ```text
   New versions of `local/prod` are replicated to dr/prod-copy (target dr-prod-copy).
   Copy what is already there with: pinion replicate resync local/prod
   ```

   送り先（target）の ID は、省くと `alias名-バケット名` になります（ここでは `dr-prod-copy`）。`--id NAME` で決めることもできます（小文字の英字・数字・`-`、63 文字まで）。登録するとき、送り元のサーバーが送り先のバケットに実際につないで確かめます。

3. すでにあるオブジェクトも送ります。

   ```sh
   pinion replicate resync local/prod
   ```

   ```text
   1 version(s) of `local/prod` queued for replication.
   ```

4. 進み具合を確かめます。

   ```sh
   pinion replicate status local
   ```

   ```text
   TARGET                 DESTINATION                          QUEUED   COMPLETED  FAILED   LAG
   dr-prod-copy           https://dr.example.com:9000/prod-copy 0        2          0        0s
   ```

5. 送り先と突き合わせます。

   ```sh
   pinion verify --replica local/prod
   ```

   ```text
   replica-verify finished: 2 objects checked (ok=2)
   Every checked object matches its replica.
   ```

> [!WARNING]
> 送り元のサーバーに平文の HTTP でつないでいると、`replicate add` は次の警告を出します。送り先の認証情報が暗号化されずにネットワークを流れるためです。本番では送り元のサーバーにも HTTPS でつないでください。
>
> ```text
> warning: the source server is reached over plain HTTP; the destination credentials travel unencrypted
> ```

| オプション | 意味 |
|---|---|
| `--to ALIAS2/BUCKET2` | 送り先。`pinion alias set`（または `PINION_HOST_*`・`MC_HOST_*`）で登録した alias とバケット（必須） |
| `--id NAME` | 送り先の ID。既定は `alias名-バケット名` |
| `--prefix P` | このプレフィックスで始まるキーだけを複製します |
| `--delete-markers` | 削除マーカーも複製します |

## 既存のオブジェクトを複製する

ルールは、設定したあとに書いたバージョンにだけ効きます。前からあるオブジェクトは `pinion replicate resync` で送ります。

```sh
pinion replicate resync local/prod          # まだ複製していない最新のバージョンを送る
pinion replicate resync local/prod --all    # 複製済みのものも含めて、すべて送り直す
pinion replicate resync local/prod --status pending,failed    # 印が付いたまま送れていないものだけ
pinion replicate resync local/prod --prefix photos/ --since 72h
pinion replicate resync local/prod --stop   # 動いている送り直しを止める
```

| オプション | 意味 |
|---|---|
| `--all` | `COMPLETED` のバージョンも送ります |
| `--status 一覧` | 状態がこのどれかのバージョンだけを送ります: `none`（状態なし。ルールを設定する前に書いたもの）、`pending`、`failed`、`completed`。`--all` とは一緒に使えません |
| `--prefix P` | `P` で始まるキーだけ |
| `--since 時刻` | 最後に書き換えたのが、この時刻以降のバージョンだけ。RFC 3339 の時刻、日付（`2026-01-31`）、どれだけ前か（`72h`）のどれかで書きます |
| `--stop` | そのバケットで動いている送り直しを止めます。キューに入れた分は残ります |

送るのは、ルールに合うキーの最新のバージョンだけです。古いバージョンは送りません。`--all` は、送り先のデータを消してしまったときや、送り先を作り直したときに使います。送り先から届いたもの（状態が `REPLICA`）は送りません。

送り直しはサーバーの中で動き、1 つのバケットで同時に動くのは 1 つです。

- **短いときと長いとき**: コマンドは数秒だけ待ちます。短い送り直しは、キューに入れた件数を返します。長い送り直しは裏で動き続け、進み具合は `pinion replicate status` に出ます。
- **再起動**: キーを順番にたどり、最後に終えたキーを覚えています。サーバーを再起動すると、そこから続けます。
- **キュー**: キューを短く保ちます（最大 50,000 件。`PINION_REPLICATION_QUEUE_LIMIT` の半分のほうが少なければ、そちら）。送り手が追いつくのを待つので、その間に書いたバージョンもキューに入ります。
- **二重**: 同じバージョンがキューに 2 回入っても、送るのは 1 回です。

`--minio-takeover` で起動したサーバーでは、送り直しは Pinion が持っているオブジェクトだけを見ます。引き継いだあとに書いたか変えたもの、書き換え（`pinion admin convert`）が済んだものです。まだ MinIO のドライブから読んでいるオブジェクトは送りません。

## 状態を確かめる

オブジェクトごとの状態は、HEAD・GET の応答の `x-amz-replication-status` ヘッダーで分かります。

| 値 | 意味 |
|---|---|
| `PENDING` | キューに入っていて、まだ送れていません |
| `COMPLETED` | 送り先に書けました |
| `FAILED` | 送るのに失敗しました。成功するまで送り直し、成功すると `COMPLETED` になります。SSE-C のオブジェクトは `FAILED` のままです |
| `REPLICA` | 別のサーバーから複製されてきたバージョンです（送り先が Pinion のとき） |

```sh
aws --endpoint-url https://pinion.example.com:9000 s3api head-object --bucket prod --key report.csv
# "ReplicationStatus": "COMPLETED"
```

`pinion replicate status` は送り先ごとに、キューの件数（`QUEUED`）、送れた件数（`COMPLETED`）、失敗した試行の回数（`FAILED`）、キューで一番古いものの待ち時間（`LAG`）を表示します。直前のエラーがあれば `last error:` の行に出ます。失敗して脇へよけたバージョンがあれば、その件数の行が出ます（JSON では `retrying`）。バケットごとの直近の送り直しも 1 行ずつ出ます。状態（`running`、`finished`、`stopped`、`failed`）、見たキーの数、キューに入れた件数です。`--output json` でも取れます（送り先のシークレットキーは表示しません）。

Prometheus 形式のメトリクス（`/pinion/metrics`）でも同じ値を出します。ラベル `target` が送り先の ID です。

| メトリクス | 種類 | 意味 |
|---|---|---|
| `pinion_replication_queued` | gauge | 送るのを待っているバージョンの数 |
| `pinion_replication_lag_seconds` | gauge | キューで一番古いものの待ち時間（秒） |
| `pinion_replication_completed_total` | counter | 送れたバージョンの数 |
| `pinion_replication_failed_total` | counter | 失敗した試行の回数 |
| `pinion_replication_retrying` | gauge | 失敗して脇へよけてある、キューのバージョンの数 |

`pinion_replication_lag_seconds` が増え続けるときは、送り先が止まっているか、認証情報が使えなくなっています。監視の警告に使うと便利です。

## 複製するキーを絞り込む

`--prefix` でプレフィックスを絞り込めます。

```sh
pinion replicate add local/media --to dr/media-copy --prefix photos/
```

タグで絞り込むときは、S3 の PutBucketReplication で設定を書きます。送り先の ARN は `arn:pinion:replication::送り先のID:バケット名` です（MinIO の `arn:minio:replication::` も受け付けます）。送り先は、先に `pinion replicate add` で登録しておきます。

```json
{
  "Role": "arn:aws:iam::000000000000:role/pinion-unused",
  "Rules": [
    {
      "ID": "reports-tagged",
      "Status": "Enabled",
      "Priority": 1,
      "Filter": {"And": {"Prefix": "reports/", "Tags": [{"Key": "replicate", "Value": "yes"}]}},
      "DeleteMarkerReplication": {"Status": "Disabled"},
      "Destination": {"Bucket": "arn:pinion:replication::dr-prod-copy:prod-copy"}
    }
  ]
}
```

```sh
aws --endpoint-url https://pinion.example.com:9000 s3api put-bucket-replication \
  --bucket prod --replication-configuration file://replication.json
pinion replicate ls local/prod
```

`Role` は aws CLI が求めるので書いていますが、Pinion は使いません。PutBucketReplication は、バケットのレプリケーションの設定を丸ごと置き換えます。

## 削除の扱い

`--delete-markers` を付けると、送り元でバージョンを指定せずに削除したときにできる削除マーカーを、送り先でも削除として送ります。付けないと、送り元で消しても送り先には残ります。 1 件ずつの DeleteObject（`aws s3api delete-object` など）でも、複数のキーを 1 回で消す DeleteObjects（`pinion rm` や `aws s3 rm --recursive` が使います）でも同じです。

`versionId` を指定した削除（バージョンの完全な削除）と、ライフサイクルやゴミ箱による削除は複製しません。送り先は、送り元で消したデータの控えとして残ります。送り先でも古いデータを片付けたいときは、送り先のバケットにゴミ箱やライフサイクルルールを設定してください。

## 送り先の認証情報

`pinion replicate add` は、alias に登録した送り先の URL・アクセスキー・シークレットキー（と CA）を、送り元のサーバーに渡します。サーバーは、それを root の認証情報から作った鍵で暗号化して保存します（1 台なら各ドライブの `.pinion.sys/config/replication.json`、クラスタなら Raft で複製するメタデータ）。`pinion replicate status` などの出力に、シークレットキーは出ません。

送り先の鍵を変えたときは、`pinion alias set` で alias を更新してから、同じ `--id` で `pinion replicate add` をもう一度実行します。同じ ID の送り先は置き換わります。

root のパスワードを変えたときは、古いパスワードを `PINION_ROOT_PASSWORD_OLD` に渡して一度起動します（[IAM](/iam/) を見てください）。保存した送り先の認証情報も、IAM のデータと同じく新しいパスワードで暗号化し直します。

AWS S3 の `us-east-1` 以外のリージョンのバケットに送るときは、`pinion alias set aws https://s3.ap-northeast-1.amazonaws.com AK SK --region ap-northeast-1` のように送り先の alias をリージョン付きで登録してから `replicate add` を実行します。書かないと `us-east-1` で署名します。

## キューと再送

- キューは、書き込みを受けたサーバーのデータディレクトリ（複数ドライブのときは最初のドライブ）の `.pinion.sys/replication/` にファイルとして置きます。サーバーを再起動しても、続きから送ります。
- 送り先ごとに送り手が 16 本あり（`PINION_REPLICATION_WORKERS`）、それぞれが順序付きのキューを持ちます。同じキーのバージョンは必ず同じ送り手を通り、書いた順に送ります。
- 失敗したバージョンは脇へよけ、1 秒から倍々に延ばして最大 5 分の間隔で、成功するまで送り直します。回数の上限はありません。その間も、送り手はほかのキーのバージョンを送り続けます。同じキーのあとのバージョンは、失敗したものの後ろで待ちます。
- 新しいバージョンが 5 件続けて失敗すると、送り手は送り先に届かないとみなします。そのあとは同じ間隔の延ばし方で 1 件ずつ試し、1 件成功したら元の送り方に戻ります。キューの残りは試さず、`PENDING` のまま残ります。
- 1 本の送り手が脇へよけるのは 1,000 件までです。そこまでたまると、どれかが成功するまで、よけたものだけを送り直します。
- 送り先を削除したときと、送る前に元のバージョンが消えたときは、そのタスクを捨てます。

送り先が長く止まると、その間のバージョンがキューにたまります。上限は `PINION_REPLICATION_QUEUE_LIMIT`（送り先ごとに 1,000,000 件）です。超えた分はキューに入らず、`PENDING` のまま残ります。送り先が戻ったら `pinion replicate resync ALIAS/BUCKET --status pending` で送ります。ディスクの空きと `pinion_replication_queued` を見てください。

## 保護レベル

全バケットにゴミ箱とレプリケーションを設定すると保護レベル 3、さらに全バケットで Object Lock を有効にすると保護レベル 4 になります。どちらも、ドライブ側の冗長化（複数ドライブで保護レベル 1 以上）が前提です。1 ドライブのサーバーでは、レプリケーションを設定してもレベルは 0 のままです。詳しくは[データを守る](/data-protection/#保護レベル)を見てください。

送り先のコピーもランサムウェアから守るには、送り先のバケットで Object Lock を有効にし、既定の保持期間を設定します。送り元の保持期間は複製されないためです（[Object Lock](/object-lock/)）。

## 止める・外す

```sh
pinion replicate ls local/prod              # バケットのルールを表示
pinion replicate rm local/prod              # バケットのレプリケーションの設定を外す（送り先は登録されたまま）
pinion replicate target rm local dr-prod-copy   # 送り先の登録を消す（キューに残ったものも捨てる）
```

```text
local/prod  rule to-dr-prod-copy (Enabled) -> target dr-prod-copy bucket prod-copy, delete markers true
Replication of `local/prod` removed (the target stays registered).
Removed replication target dr-prod-copy.
```

`pinion replicate rm` は、そのバケットのすべてのルールを外します。`pinion replicate ls local`（バケットを省く）は `pinion replicate status local` と同じです。

## 制限

- 一方向だけです。送り先での変更は送り元に戻りません。双方向の同期（active-active）や、切り替え後に元へ戻す仕組みはありません。
- 1 つのオブジェクトの送り先は 1 つです。1 つのバケットに複数のルールがあっても、キーごとに優先度が一番高いルール 1 つだけが使われます。同じデータを 2 か所に送ることはできません。
- 送るのは新しいバージョンと（設定したときの）削除マーカーだけです。上の「複製しないもの」の表を見てください。
- 送り先ではバージョン ID が変わります。送り先でバージョンを指定して取り出すときは、送り先の ID を使います。
- SSE-C のオブジェクトは複製できません。

## トラブルシューティング

| 症状 | 原因と対処 |
|---|---|
| `--to must be ALIAS/BUCKET of a configured alias` | `--to` の alias が登録されていません。`pinion alias set` で登録します |
| `cannot reach ... with these credentials` | 送り元のサーバーから送り先に届かないか、鍵の権限が足りません。送り先のバケットがあるか、送り元のサーバーから URL に届くかを確かめます |
| `QUEUED` と `LAG` が増え続ける | 送り先が止まっているか、鍵が使えません。`pinion replicate status` の `last error:` を見ます |
| `pinion verify --replica` が `missing` を報告する | まだ送っていないか、ルールを設定する前のオブジェクトです。`pinion replicate resync` を実行し、`pinion replicate status` を確かめます |
| `a resync of bucket ... is already running` | 1 つのバケットで動く送り直しは 1 つです。`pinion replicate status` で進み具合を見るか、`pinion replicate resync ALIAS/BUCKET --stop` で止めます |
| ほかは送れているのに、数件だけ `FAILED` のまま残る | 送り先がそのオブジェクトを受け付けていません。`pinion replicate status` の `last error:` を見ます。5 分おきに送り直し、ほかのキーは止めません |
| 削除が送り先に届かない | `--delete-markers` を付けたか確かめます。`versionId` を指定した削除は複製しません |
| `No replication targets.` と表示され、複製が止まった | `PINION_ROOT_PASSWORD_OLD` を付けずに root のパスワードを変えた可能性があります。古いパスワードを渡して一度起動します |

## 関連

- [データを守る](/data-protection/)：ゴミ箱、時刻を指定した復元、保護レベル。
- [Object Lock](/object-lock/)：送り先のコピーも消せないようにします。
- [暗号化](/encryption/)：暗号化したオブジェクトの複製。
- [本番での運用](/operations/)：TLS とメトリクス。
- [移行](/migration/)：一度だけまとめてコピーするなら `pinion migrate`。
- [CLI リファレンス](/reference/cli/)
