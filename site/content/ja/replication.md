---
title: レプリケーション
description: 新しく書いたバージョンを、別の S3（Pinion、MinIO、AWS S3 など）のバケットへ非同期・一方向でコピーし、拠点ごと失ったときに備えます。
---

レプリケーションは、バケットに新しく書いたバージョンを、別のサーバーのバケットへ自動でコピーする機能です。サーバーや拠点ごと失っても、別の場所にコピーが残ります。Pinion のレプリケーションは非同期・一方向です。書き込みはすぐに完了し、コピーは裏で送られます。送り先は S3 の API を話すサーバーなら何でもよく、別の Pinion、MinIO、AWS S3、Cloudflare R2 などに送れます。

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

例として、`local/prod` を、別拠点の Pinion の `dr/prod-copy` へ複製します。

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
```

送るのは、ルールに合うキーの最新のバージョンだけです。古いバージョンは送りません。`--all` は、送り先のデータを消してしまったときや、送り先を作り直したときに使います。送り先から届いたもの（状態が `REPLICA`）は送りません。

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

`pinion replicate status` は送り先ごとに、キューの件数（`QUEUED`）、送れた件数（`COMPLETED`）、失敗した試行の回数（`FAILED`）、キューで一番古いものの待ち時間（`LAG`）を表示します。直前のエラーがあれば `last error:` の行に出ます。`--output json` でも取れます（送り先のシークレットキーは表示しません）。

Prometheus 形式のメトリクス（`/pinion/metrics`）でも同じ値を出します。ラベル `target` が送り先の ID です。

| メトリクス | 種類 | 意味 |
|---|---|---|
| `pinion_replication_queued` | gauge | 送るのを待っているバージョンの数 |
| `pinion_replication_lag_seconds` | gauge | キューで一番古いものの待ち時間（秒） |
| `pinion_replication_completed_total` | counter | 送れたバージョンの数 |
| `pinion_replication_failed_total` | counter | 失敗した試行の回数 |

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

`--delete-markers` を付けると、送り元でバージョンを指定せずに削除したときにできる削除マーカーを、送り先でも削除として送ります。付けないと、送り元で消しても送り先には残ります。

`versionId` を指定した削除（バージョンの完全な削除）と、ライフサイクルやゴミ箱による削除は複製しません。送り先は、送り元で消したデータの控えとして残ります。送り先でも古いデータを片付けたいときは、送り先のバケットにゴミ箱やライフサイクルルールを設定してください。

> [!WARNING]
> 現在のリリースでは、複数のキーを 1 回で消す DeleteObjects（`pinion rm` や `aws s3 rm --recursive` が使います）で作られた削除マーカーは、`--delete-markers` を付けていても複製されません。複製されるのは、1 件ずつの DeleteObject（`aws s3api delete-object` など）で作られた削除マーカーです。

## 送り先の認証情報

`pinion replicate add` は、alias に登録した送り先の URL・アクセスキー・シークレットキー（と CA）を、送り元のサーバーに渡します。サーバーは、それを root の認証情報から作った鍵で暗号化して保存します（1 台なら各ドライブの `.pinion.sys/config/replication.json`、クラスタなら Raft で複製するメタデータ）。`pinion replicate status` などの出力に、シークレットキーは出ません。

送り先の鍵を変えたときは、`pinion alias set` で alias を更新してから、同じ `--id` で `pinion replicate add` をもう一度実行します。同じ ID の送り先は置き換わります。

> [!CAUTION]
> 現在のリリースでは、root のパスワードを変えると（`PINION_ROOT_PASSWORD_OLD` を付けて起動しても）、保存した送り先の認証情報を読めなくなります。送り先が見えなくなり、複製が止まります。`replicate add` や `replicate target rm` でも直せません。レプリケーションを使っているサーバーでは、root のパスワードを変える前に影響を確かめてください。

AWS S3 の `us-east-1` 以外のリージョンのバケットに送るときは、CLI の設定ファイル（`~/.pinion/config.json`）の alias に `"region": "ap-northeast-1"` のようにリージョンを書き足してから `replicate add` を実行します。書かないと `us-east-1` で署名します。

## キューと再送

- キューは、書き込みを受けたサーバーのデータディレクトリ（複数ドライブのときは最初のドライブ）の `.pinion.sys/replication/` にファイルとして置きます。サーバーを再起動しても、続きから送ります。
- 送り先ごとに 4 本の順序付きのキューがあり、同じキーのバージョンは書いた順に送ります。
- 失敗すると、1 秒から倍々に延ばして最大 5 分の間隔で、成功するまで送り直します。回数の上限はありません。
- 送り先を削除したときと、送る前に元のバージョンが消えたときは、そのタスクを捨てます。

送り先が長く止まると、その間のバージョンがキューにたまります。ディスクの空きと `pinion_replication_queued` を見てください。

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
| 削除が送り先に届かない | `--delete-markers` を付けたか確かめます。DeleteObjects による削除は、現在のリリースでは複製されません |
| `No replication targets.` と表示され、複製が止まった | root のパスワードを変えた可能性があります（上の注意を見てください） |

## 関連

- [データを守る](/data-protection/)：ゴミ箱、時刻を指定した復元、保護レベル。
- [Object Lock](/object-lock/)：送り先のコピーも消せないようにします。
- [暗号化](/encryption/)：暗号化したオブジェクトの複製。
- [本番での運用](/operations/)：TLS とメトリクス。
- [移行](/migration/)：一度だけまとめてコピーするなら `pinion migrate`。
- [CLI リファレンス](/reference/cli/)
