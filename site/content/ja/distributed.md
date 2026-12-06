---
title: 分散構成
description: 複数のドライブとノードにイレイジャーコーディングでデータを分けて保存し、ディスクやノードが壊れても読み書きを続けます。
---

1 台のドライブだけで動かすと、そのディスクが壊れたときにデータを失います。Pinion に 2 台以上のドライブを渡すと、データをイレイジャーコーディング（データを断片に分け、復元用のパリティを足して別々のドライブに置く方式）で保存し、決めた台数までドライブが壊れても読み書きを続けます。ドライブは 1 台のサーバーにまとめても、複数のノードに分けてもかまいません。このページでは、構成の決め方、起動の手順、容量の目安、自動修復、ドライブの交換、障害の練習を説明します。Console の「分散構成」ページでも、ノード、ドライブ、プールの状態を見たり、修復、検査、撤去を行ったりできます（[Console](/console/#分散構成)）。

## 仕組み

- **Erasure Set**：ドライブは 2〜16 台ずつの組（Erasure Set、以下 set）に分けます。set の大きさは、ドライブの台数を割り切れる 2〜16 のうち一番大きい数です。たとえば 8 台なら 8 台の set が 1 つ、32 台なら 16 台の set が 2 つです。
- **配置**：オブジェクトはキーから決まる 1 つの set に入り、その set のすべてのドライブに断片を書きます。
- **符号化**：データを 1 MiB ごとに Reed–Solomon で符号化します。set の大きさが N、パリティが P なら、N − P 個のデータ断片と P 個のパリティ断片になります。AVX2 のある amd64 の CPU（2013 年以降のほとんどの x86-64 サーバー）では、符号化と復元にベクトル命令を使い、1 コアあたり約 7〜9 倍速くなります。
- **小さなオブジェクト**：128 KiB ÷ N 以下（4〜32 KiB。4 台なら 32 KiB）のオブジェクトは符号化しません。set のすべてのドライブの `meta.json` の中に丸ごと書くので、書き込みで作るファイルがドライブごとに 2 つから 1 つになり、読み出しでもデータのファイルを開かずに済みます。CRC-32C と、ドライブ間でのコピーの比較で破損を見つけ、修復では `meta.json` を欠けたドライブへ写します。上限は `PINION_INLINE_MAX` で変えられ、`0` で使わなくなります。
- **破損の検出**：断片のブロックごとに CRC-32C を付けます（v1.0.0-rc.13 より前に書いたオブジェクトは SHA-256 のままです）。読み出しで壊れたブロック（ビットロット）を見つけると、残りの断片から正しいデータを作って返し、修復の待ち行列に入れます。
- **読み出しに必要な台数**：set のうち N − P 台が読めれば読み出せます。HEAD と GET は全ドライブの `meta.json` を読みに行きますが、答えが確定した時点（残りのドライブがどう答えても結果が変わらないだけの台数がそろった時点）で答えるので、1 台が遅くても待たされません。残りのドライブの中身も裏で比べ、古いものがあれば修復の列に入れます。
- **書き込みに必要な台数**：N − P 台です。ただしデータとパリティが同じ数（N = 2P）のときは、N − P + 1 台が必要です。

足りないときは `ServiceUnavailable`（「Not enough drives are online to serve the request (quorum lost)」）を返します。

## 1 台のサーバーで複数のドライブを使う

1. ドライブを用意します。1 つのディスクに 1 つのディレクトリを割り当て、同じ容量のディスクをそろえます。オブジェクトは set の全ドライブに同じ大きさの断片を書くため、一番小さいドライブが先にいっぱいになります。
2. ドライブを `{1...N}` の形でまとめて渡して起動します。

   ```sh
   pinion server /mnt/disk{1...4}
   ```

   ```text
   Pinion {{version}}  (S3 compatible, MinIO compatible)
     S3 API     : http://127.0.0.1:9000
     Console    : http://127.0.0.1:9001
     Data       : 4 drives, 1 set(s) of 4, EC:2 (/mnt/disk1 ...)
     Root user  : admin
     Credentials: /home/you/.pinion/credentials.json
     Health     : http://127.0.0.1:9000/minio/health/ready
     Protection : level 1 - erasure coded (EC:2): each set of 4 drives survives 2 drive failures
   ```

3. 状態を確かめます。

   ```sh
   pinion admin info local
   ```

   `erasure` に set の数・大きさ・パリティ、`driveStatus` にドライブごとのオンライン状態と空き容量が出ます。

### ドライブの書き方

| 書き方 | 展開されたもの |
|---|---|
| `/mnt/disk{1...4}` | `/mnt/disk1`、`/mnt/disk2`、`/mnt/disk3`、`/mnt/disk4` |
| `/mnt/disk{01...16}` | `/mnt/disk01` 〜 `/mnt/disk16`（先頭の 0 の桁数を保ちます） |
| `http://node{1...4}:9000/data{1...2}` | `node1` の `data1`、`data2`、`node2` の `data1`… の順の 8 個 |
| `PINION_VOLUMES="/mnt/a /mnt/b"` | 引数の代わりに環境変数で渡せます（空白かカンマで区切ります。`MINIO_VOLUMES` も可） |

> [!WARNING]
> フォーマットしたあとで、プールのドライブの一覧（数や順番）を変えないでください。数が違うと「only N of M drives agree on the pool layout」と表示して起動しません。容量を増やすときは、下の「プールで容量を増やす」のとおりプールを足します。

## プールで容量を増やす

容量は**プール**の単位で増やします。プールは、まとめてフォーマットした erasure セットの集まりです。新しいプールを足しても、保存済みのデータには触れません。

```sh
# 今：4 ドライブのプール 1 つ
pinion server /mnt/disk{1...4}
# あとで：4 ドライブを 2 つ目のプールとして足し、再起動する
pinion server /mnt/disk{1...4} /mnt/disk{5...8}
```

- **新しいプールになるドライブ**：省略記法（`{1...N}`）を含む引数はそれぞれ 1 つのまとまりで、省略記法のない引数が続くときは、それらをまとめて 1 つと数えます。起動時に、ドライブがすべて空のまとまりが新しいプールになります（セットの大きさとパリティは、新しく作るときと同じ決め方か `--parity`）。既存のプールのドライブはフォーマットから見分けるので、既存の引数は今までどおりに書いてください。まったく新しいデプロイメントは、引数をどう書いても 1 つのプールです。
- **データの置き場所**：キーは、すべてのバージョンと一緒に 1 つのプールに置きます。既存のキーはそのまま動かず、新しいキーは空き容量で選んだプールに入ります（空きが多いプールほど多く入ります）。読み出しでは、キーのあるプールを探して読みます。
- **起動時の表示と `pinion admin pool ls ALIAS`** で、プールの一覧・状態・オブジェクト数・撤去の進み具合がわかります。
- **ディスク上の形式**：プールを初めて足したときに、すべてのドライブへ `.pinion.sys/pools.json` を書き、形式のバージョンを 4 に上げます。これより古い Pinion は、このドライブを読み違えず、起動を拒みます。プールを足す前にすべてのノードを更新し、そのあとで古い版に戻さないでください。
- 分散構成でも、動かしたままプールを足せます（下の「[分散構成にノードを足す](#分散構成にノードを足す)」）。1 ドライブのサーバーと、MinIO の引き継ぎ中には、まだプールを足せません。プール間で容量をならすことはしません。

### プールを撤去する

古いディスクを外すときは、そのプールのデータをすべてほかのプールへ移してから、ドライブを外します。

```sh
pinion admin pool decommission local 0   # プール 0 は新しいデータを受けず、キーをほかのプールへ移す
pinion admin pool ls local               # 進み具合：移したキーとバイト数、作業中のバケット
pinion admin pool cancel local 0         # 中止：プールはまたデータを受ける（移したキーはそのまま）
```

- キーは、すべてのバージョンを変えずに移します。バージョン ID、日時、ETag、メタデータ、タグ、Object Lock の保持期間とリーガルホールド、暗号化もそのままです。データは移し先のプールに合わせて erasure 符号化し直します。Object Lock のかかったオブジェクトも移します（消すのではなく、置き場所を変えるだけです）。
- 撤去は裏で何周かに分けて進み、進み具合を `pools.json` に記録します。再起動しても、止まったところから続けます。その間も S3 は使えます。まだそのプールにあるキーへの書き込みは、先にキーを移してから行い、新しいキーはほかのプールに入ります。
- 1 周してもう移すものがなく、そのプールで進行中のマルチパートアップロードもなくなったら終わりです（進行中のアップロードは、完了か中止を待ちます）。状態が `decommissioned` になり、最初のドライブが撤去したプールのものなら、そこにあるサーバーの状態（IAM・設定・イベントのキュー）を次のプールへ写します。
- そのあと、プールのドライブを起動の引数から外して再起動します。撤去が済んでいないプールを外すと、サーバーは起動しません。データを受ける最後のプールは撤去できません。
- 管理 API では `GET /pinion/admin/v1/pools` と `POST /pinion/admin/v1/pools/N/decommission`（中止は `/cancel`）です。権限は `admin:ServerInfo` と `admin:Decommission` です。
- **分散構成では**、どのノードに頼んでも、メタデータ（Raft）のリーダーが撤去を進めます。リーダーが変われば、新しいリーダーが続きから進めます。撤去が終わると、次のことが自動で行われます。
  - ロックを受け持つノードが、残るプールのノードへ移ります（全ノードが新しい組に移ったのを確かめてから切り替えます）。
  - 撤去したプールだけを持っていたノードは、メタデータのメンバーから外れます。止めてかまいません。
  - 残るノードは `cluster.json` からこのプールを外し、次の起動からこのプールなしで動きます。ノードの一覧を手で書いて起動している場合は、その一覧からプールを外してください。

## パリティを決める

パリティ（壊れてもよいドライブの台数）は、環境変数 `PINION_STORAGE_CLASS_STANDARD=EC:N`（`MINIO_STORAGE_CLASS_STANDARD` も可）で決めます。設定しないときは、set の大きさから次のように決まります。

| set の大きさ | 既定のパリティ |
|---|---|
| 2〜3 台 | EC:1 |
| 4〜5 台 | EC:2 |
| 6〜7 台 | EC:3 |
| 8 台以上 | EC:4 |

- 指定できるのは 1 から set の大きさの半分までです（16 台の set なら EC:1〜EC:8）。範囲外だと「parity EC:N is invalid for sets of M drives」で起動を止めます。
- 新しく書くオブジェクトに効きます。すでにあるオブジェクトは、書いたときのパリティのままです。
- 複数ノードでは、全ノードで同じ値にします。

```sh
PINION_STORAGE_CLASS_STANDARD=EC:3 pinion server /mnt/disk{1...8}
```

## 容量の目安

使える容量は、生の容量 ×（N − P）÷ N です。メタデータの分だけ、実際はこれより少し小さくなります。`meta.json` の中に置く小さなオブジェクトは、すべてのドライブに丸ごと書くので、1 つあたり set 全体で最大 128 KiB を使います。

既定のパリティでの目安です（壊れてもよい台数は set ごと）。

| ドライブ | set | パリティ | 使える割合 | 読み出しを続けられる故障 | 書き込みを続けられる故障 |
|---|---|---|---:|---:|---:|
| 2 | 2 台 × 1 | EC:1 | 50% | 1 台 | 0 台 |
| 3 | 3 台 × 1 | EC:1 | 67% | 1 台 | 1 台 |
| 4 | 4 台 × 1 | EC:2 | 50% | 2 台 | 1 台 |
| 6 | 6 台 × 1 | EC:3 | 50% | 3 台 | 2 台 |
| 8 | 8 台 × 1 | EC:4 | 50% | 4 台 | 3 台 |
| 12 | 12 台 × 1 | EC:4 | 67% | 4 台 | 4 台 |
| 16 | 16 台 × 1 | EC:4 | 75% | 4 台 | 4 台 |
| 32 | 16 台 × 2 | EC:4 | 75% | 各 set 4 台 | 各 set 4 台 |

16 台の set でパリティを変えたときの目安です。10 TB のドライブ 16 台（生の容量 160 TB）の場合を例にしています。

| パリティ | データ断片 | 使える割合 | 使える容量 | 読み出しを続けられる故障 | 書き込みを続けられる故障 |
|---|---:|---:|---:|---:|---:|
| EC:2 | 14 | 87.5% | 140 TB | 2 台 | 2 台 |
| EC:4 | 12 | 75% | 120 TB | 4 台 | 4 台 |
| EC:6 | 10 | 62.5% | 100 TB | 6 台 | 6 台 |
| EC:8 | 8 | 50% | 80 TB | 8 台 | 7 台 |

> [!TIP]
> 複数ノードでは、1 台のノードが止まると、そのノードのドライブがまとめて使えなくなります。1 つの set の中で 1 ノードが持つドライブの数が、パリティ以下になるようにしてください。たとえば 4 ノード × 4 ドライブ（16 台の set が 1 つ、EC:4）なら、1 ノードが止まっても読み書きを続けられます。

## 複数のノードで動かす

全ノードで同じコマンドを実行します。MinIO と同じ書き方です。

1. 全ノードで、次の条件をそろえます。
   - 同じエンドポイントの一覧を、同じ順番で渡します。
   - 同じ `PINION_ROOT_USER` と `PINION_ROOT_PASSWORD` を設定します。ノード間のリクエストは、root の認証情報から作った鍵で署名します。
   - SSE を使うなら、同じ `PINION_KMS_SECRET_KEY` を設定します。
   - 時刻を NTP で合わせます。
   - 一覧のポート番号と、`--address` で待ち受けるポートを同じにします（既定は 9000）。ノード同士がこのポートでつながるようにファイアウォールを開けます。
2. 各ノードで起動します。

   ```sh
   export PINION_ROOT_USER=admin
   export PINION_ROOT_PASSWORD='the-same-password-on-every-node'
   pinion server http://node{1...4}:9000/data{1...4}
   ```

   ```text
   Pinion {{version}}  (S3 compatible, MinIO compatible)
     S3 API     : http://127.0.0.1:9000
     Console    : http://127.0.0.1:9001
     Data       : 16 drives, 1 set(s) of 16, EC:4 (/data1 ...)
     Nodes      : 4 (this is node1, http://node1:9000)
     Root user  : admin
     Credentials: environment
     Health     : http://127.0.0.1:9000/minio/health/ready
     Protection : level 2 - erasure coded across 4 nodes (EC:4): each set of 16 drives survives 4 drive or node failures
   ```

3. 全ノードがそろうまで、各ノードは待ちます。その間、S3 のリクエストには `503` を返し、`/minio/health/ready` も `503` です。最初のノードが空のドライブをまとめてフォーマットし、ほかのノードはそれを待ちます。
4. クライアントは、どのノードにつないでもかまいません。ロードバランサーで全ノードに振り分けるのが一般的です。

- Pinion は、一覧のうちどれが自分かを、ホスト名（またはその IP アドレス）と待ち受けポートで判断します。見つからないと「none of the endpoints is this node」で止まります。
- ノード間の通信は、S3 と同じポートの HTTP/2 です。TLS がなければ平文の HTTP/2（h2c）を使います。
- ノードが止まっても、残りのドライブで読み書きを続けます。戻ってきたノードは、留守の間に書かれたデータを自動修復で取り込みます。

### ノード間を TLS で守る

1. 各ノードに、そのノードのホスト名を含む証明書を置きます（`public.crt` と `private.key`）。
2. ほかのノードの証明書を発行した CA を `CAs/` に置きます。同じ証明書を全ノードで共有するなら不要です。

   ```text
   /etc/pinion/certs/
     public.crt
     private.key
     CAs/
       internal-ca.crt
   ```

3. エンドポイントを `https://` にして起動します。

   ```sh
   pinion server --certs-dir /etc/pinion/certs https://node{1...4}:9000/data{1...4}
   ```

ノードがほかのノードを呼ぶときは、OS の信頼する CA、自分自身の証明書、`CAs/` の CA で相手を検証します。証明書の置き方は [本番での運用](/operations/) の TLS の節を見てください。

## pinion cluster で証明書を自動で配る

証明書を手作業で用意しなくても、`pinion cluster` でクラスタ専用の CA を作り、ノードの証明書を自動で発行できます。ノード間の通信は相互 TLS（mTLS。両方が証明書を見せ合う方式）になり、クラスタの証明書を持たない相手からの内部 RPC は拒否します。

1. 最初のノード（node1）でクラスタを作ります。

   ```sh
   pinion cluster init --advertise https://node1:9000 https://node{1...4}:9000/data{1...4}
   ```

   ```text
   Cluster 9fd034fa63b2fcee131e52051f79c9d8 created in /home/you/.pinion/cluster (4 nodes, 16 drives).

   1. Start this node:            pinion server
   2. On every other node, run:   pinion cluster join pinion-join-eyJ1Ijoi... --advertise https://THAT-NODE:PORT
      then:                       pinion server

   The pool is formatted once all 4 nodes are up. The token is secret; `pinion cluster token` issues a new one.
   ```

2. node1 でサーバーを起動します。引数は要りません。ドライブの一覧、待ち受けポート、証明書はクラスタのディレクトリから読みます。

   ```sh
   pinion server
   ```

3. ほかの各ノードで、表示された参加トークンを使って参加し、起動します。参加には node1 のサーバーが動いている必要があります。

   ```sh
   pinion cluster join pinion-join-eyJ1Ijoi... --advertise https://node2:9000
   pinion server
   ```

   ```text
   Joined cluster 9fd034fa63b2fcee131e52051f79c9d8 as https://node2:9000. Start the node with: pinion server
   ```

4. 状態を確かめます。

   ```sh
   pinion cluster status local
   ```

   ```text
   NODE                               ONLINE   METADATA  VERSION
   https://node1:9000                 true     voter     v1.0.0          (answering)
   https://node2:9000                 true     leader    v1.0.0
   https://node3:9000                 true     voter     v1.0.0
   https://node4:9000                 true     voter     v1.0.0

   metadata log: leader https://node2:9000, term 1, commit 1
   ```

| コマンド | 内容 |
|---|---|
| `pinion cluster init --advertise https://HOST:PORT ENDPOINT...` | CA とこのノードの証明書を作り、参加トークンを表示します。`--advertise` は `https://` が必須で、一覧の中のノードでなければなりません |
| `pinion cluster init --advertise https://HOST:PORT DIR...` | 1 台で動いているサーバーを、ドライブとデータを残したまま、クラスタのノード 1 にします（[1 台のサーバーをクラスタにする](#1-台のサーバーをクラスタにする)） |
| `pinion cluster join TOKEN --advertise https://HOST:PORT` | トークンの CA を確かめてから参加し、ノードの証明書を受け取ります |
| `pinion cluster token` | 新しい参加トークンを発行します（CA のあるノードだけ）。前のトークンは使えなくなります |
| `pinion cluster status ALIAS` | ノードの状態、メタデータ（Raft）での役割、動いている版を表示します |
| `pinion cluster remove ALIAS NODE_URL` | ノードをメタデータの構成から外します |
| `pinion cluster add ALIAS --nodes N [--drives PATH...]` | 新しいマシンの受付を始め、`pinion join TOKEN` を表示します（[分散構成にノードを足す](#分散構成にノードを足す)）。`--status` で進み具合、`--cancel` で取り消し |
| `pinion cluster add ALIAS --witness` | 立会い役（ドライブを持たず、投票とロックだけをするマシン）の受付を始めます（[2 台のための立会い役](#2-台のための立会い役)） |
| `pinion cluster relayout ALIAS [--dry-run] [--rate 100MB] [--clean-trash]` | プールを、全部のマシンにまたがる 1 つのプールに作り直します（[マシンをまたいでデータを守る](#マシンをまたいでデータを守る)）。`--status`、`--cancel` |
| `pinion join TOKEN [--drives PATH...] [--advertise https://HOST:PORT] [--address :PORT]` | このマシンを新しいプールのノードとして参加させ、サーバーを起動します |

- どのサブコマンドも `--cluster-dir DIR`（`PINION_CLUSTER_DIR`、既定は `~/.pinion/cluster`）でディレクトリを変えられます。`pinion server --cluster-dir DIR` も同じです。
- ディレクトリには `cluster.json`、`ca.crt`、`node.crt`、`node.key` が入ります。`ca.key`（CA の秘密鍵）は `init` したノードにだけあります。
- 参加トークンには、CA の指紋と参加用の秘密が入っています。参加するノードは指紋で相手が本物のクラスタかを確かめ、クラスタは秘密で参加するノードを確かめます。参加できるのは、`init` で渡した一覧にあるノードだけです。

> [!WARNING]
> 参加トークンは、`pinion cluster token` で作り直すまで何度でも使えます。全ノードが参加したら、`pinion cluster token` を実行して前のトークンを無効にしてください。`ca.key` は、ノードの証明書を発行できる鍵です。バックアップを取り、ほかの人が読めないようにします。

## 分散構成にノードを足す

動いているクラスタに、新しいマシンをまとめて足せます。足したマシンのドライブは、新しいプールになります。今あるデータは動かさず、新しいオブジェクトを空き容量に応じて振り分けます。足す間も、S3 はそのまま使えます。

### 管理画面で新しいサーバーを見つけて足す（いちばん簡単）

1. 新しいサーバーで、トークンなしで `pinion join` を実行します。Docker なら次のとおりです。

   ```sh
   docker run -d --name pinion --restart unless-stopped --network host \
     -v pinion:/home/nonroot/.pinion -v /data1:/data1 -v /data2:/data2 \
     ghcr.io/paps-jp/pinion:{{version}} join
   ```

   ```text
   Waiting to be added to a cluster (2 drive(s): /data1 /data2).
   In the cluster's Console, open Cluster → New servers, choose "new-box" and enter the code:  482 913
   ```

2. クラスタの管理画面で「分散構成」→「新しいサーバー」を開きます。数秒で新しいサーバーが出ます。印を付け、そのサーバーに表示されている確認コードを入れて、「プールとして追加」（または「立会い役として追加」）を押します。そのあとは下の `pinion join TOKEN` と同じ流れで加わり、選んだサーバーがそろって動くと、プールとして足されます。

- ドライブは、`--drives`（または `PINION_JOIN_DRIVES`）で指定したものです。指定しなければ、空の `/data`、`/data1` 〜 または `/mnt/disk1` 〜 を使います。ドライブのないサーバーは、立会い役にしかなれません。1 つのプールのサーバーは、同じドライブのパスを使います。
- 新しいサーバーは、ネットワークのつなぎ口（イーサネット、Wi-Fi など）ごとに、UDP のマルチキャスト（グループ 239.255.80.73）とブロードキャストの両方で、ポート 9078 に自分を知らせます。仮想のアダプタ（Hyper-V、WSL、VPN）がある Windows や、マルチキャストを通さないネットワークでも見つかります。
- ファイアウォールで、クラスタのノードは UDP 9078 を、新しいサーバーは TCP 9000 を受けられるようにしてください。Windows で許可を求められたら、プライベート ネットワークで許可します。コンテナは `--network host` が要ります。
- 一覧に出ないとき（別のネットワークなど）は、「アドレスで探す」で見つけます。新しいサーバーは、自分のアドレスを表示します。
- 確認コードは、新しいサーバー自身の証明書から作られ、クラスタは何かを送る前にそれを確かめます。そのサーバーのふりをした別のマシンには、別のコードが出ます。参加のトークンは、その証明書を使った接続でしか送りません。コードを 5 回間違えると、新しいサーバーは 1 分待ちます。
- `pinion server` を使うコンテナでは、`PINION_JOIN=discover` で同じように待ちます。
- 新しいサーバーは、クラスタと同じ版にしてください。
- 管理画面を使わないときは、`pinion cluster discover local` で待っているサーバーを一覧にし（`--address HOST` でアドレスから探します）、`pinion cluster adopt local ID:CODE...` で追加します（立会い役は `--witness`）。

### pinion cluster で作ったクラスタ（おすすめ）

新しいマシンでは、1 行を実行するだけです。

1. 今のクラスタで、何台足すかを決めて受付を始めます。Console の「分散構成」→「ノードを追加」でもできます。そこでは、増える容量と、マシンが 1 台止まっても動き続けるかどうかも表示されます。

   ```sh
   pinion cluster add local --nodes 2
   ```

   ```text
   New pool: 2 nodes with 4 drives each (/data1 /data2 /data3 /data4).

   On each new machine, run:

     pinion join pinion-join-eyJ1Ijoi...

   or with Docker:

     docker run -d --name pinion --restart unless-stopped --network host --user 0:0 -v pinion:/home/nonroot/.pinion -v /data1:/data1 ... ghcr.io/paps-jp/pinion:{{version}} join pinion-join-eyJ1Ijoi...

   Joined: 0 of 2
   ```

2. 新しいマシンそれぞれに Pinion を入れて、表示された 1 行を実行します。

   ```sh
   pinion join pinion-join-eyJ1Ijoi...
   ```

   - クラスタのどれか 1 台に問い合わせて参加し、そのままサーバーを起動して待ちます。
   - ドライブは、今のノードと同じパスを使います。別のパスにするときは `--drives /mnt/disk{1...4}` を付けます。ドライブの数は、今のノードと同じにします。ドライブは空でなければなりません。
   - マシンのアドレスは、クラスタから見えた送信元のアドレスを使います。NAT の内側にあるなど別のアドレスで呼んでほしいときは、`--advertise https://HOST:9000` を付けます。ポートは `--address :9000` で変えられます。
   - `--network host` 以外の Docker のネットワーク（Docker Compose など）では、コンテナの名前を指定します（`... join pinion-join-... --advertise https://node5:9000`）。コンテナのアドレスは再起動で変わることがありますが、名前は変わりません。
   - 次からは `pinion server` だけで起動します。Docker の例は、コンテナを作り直しても同じ参加を続けます。

3. 決めた台数がそろうと、クラスタが自動で新しいプールとして足します。
   - まず全ノードがプールを開きます。この間は、まだ新しいデータを置きません。
   - 全ノードが開いたのを確かめてから、新しいオブジェクトを置き始めます。
   - 足し終わると受付は閉じます。進み具合は `pinion cluster add local --status` で見られます。

```sh
pinion cluster add local --status   # 参加したマシンと、応答があるか
pinion cluster add local --cancel   # 受付を取り消す（参加したマシンはクラスタから外れます）
```

> [!WARNING]
> トークンを使うと、新しいマシンは root の認証情報（と KMS のマスター鍵）を受け取ります。トークンは root のパスワードと同じように扱ってください。プールを足し終えるか受付を取り消すと、そのトークンは使えなくなります。

- 新しいマシンのドライブは、マシンをまたいで交互に並べます（1 台目の 1 本目、2 台目の 1 本目、…）。こうすると 1 つの erasure set のドライブがマシンに分かれるので、パリティが足りていれば、マシンが 1 台止まっても読み書きを続けられます。1 台だけのプールは、そのマシンが止まるとプールのデータが読めなくなります。
- どのノードでも参加を受け付けられます。`pinion cluster init` したノードが、クラスタの CA を root のパスワードで暗号化してメタデータに入れるためです。
- 新しいマシンは、メタデータ（Raft）に learner として入り、voter が 5 台になるまで自動で昇格します。
- 全ノードの `cluster.json` に新しいプールが書かれるので、どのノードも `pinion server` だけで再起動できます。止まっていたノードも、起動したときに `pools.json` から新しいプールを開きます。
- コンテナで `pinion join` の代わりに `pinion server` を使うときは、環境変数 `PINION_JOIN` にトークンを入れます（ドライブは `PINION_JOIN_DRIVES`、アドレスは `PINION_ADVERTISE`）。

### 1 台のサーバーをクラスタにする

ドライブが 2 つ以上ある 1 台のサーバーは、データ、ユーザー、設定を残したまま、クラスタの最初のノードにできます。そのあとは、上と同じ手順でマシンを足します。Console の「分散構成」→「マシンを足す」にも、このサーバーのドライブを埋めた同じ手順が出ます。

1. サーバーで `pinion cluster init` を実行します。ほかのマシンから届くアドレスと、サーバーが使っているドライブを、同じ順で指定します。ドライブは読むだけなので、サーバーは動かしたままで構いません。

   ```sh
   pinion cluster init --advertise https://node1:9000 /data{1...4}
   ```

   ```text
   This server (4 drives, 1 pool(s), 12 bucket(s)) is now node 1 of cluster 3f0c..., as https://node1:9000.
   Its data stays on its drives. Its users, KMS keys and replication targets move into the cluster metadata when it starts.
   ```

2. サーバーを再起動します。`pinion server` だけでも、今までのコマンド（`pinion server /data{1...4}`）のままでも動きます。サービスの設定やコンテナを書き換える必要はありません。
3. マシンを足します。`pinion cluster add local --nodes 2` を実行し、表示された 1 行を新しいマシンで実行します。

> [!IMPORTANT]
> 再起動のあと、S3 は同じポートで、クラスタの証明書による HTTPS になります。アプリの接続先を `https://node1:9000` にし、クラスタのディレクトリの `ca.crt`（`~/.pinion/cluster/ca.crt`）を信頼させてください。自分の証明書（`~/.pinion/certs`）で起動しているサーバーは、その証明書のままです。

- ドライブの形式は変わりません。オブジェクト、バケットの設定（バージョニング、ライフサイクル、Object Lock、ポリシー、クォータなど）、プールは、コピーせずにそのまま使います。
- クラスタのノードとして初めて起動したとき、サーバーは、ユーザー、グループ、ポリシー、アクセスキー、KMS の鍵の名前、レプリケーション先、承認の待ちを、クラスタのメタデータに移します。`pinion cluster add` はそれが終わるまで待つので、新しいマシンにもこれらが届きます。
- root のパスワードと `PINION_KMS_SECRET_KEY` は変えないでください。移した設定は、これらで暗号化されています。
- 最初のプールは、このサーバーに残ります。このサーバーが止まっている間は、そのプールのオブジェクトを読めません。新しいマシンへ広げたいときは、新しいプールが加わったあとで最初のプールを撤去します（[プールを撤去する](#プールを撤去する)）。S3 を使ったまま、オブジェクトがほかのプールへ移ります。
- Docker では、コンテナの中でコマンドを実行し（`docker exec pinion pinion cluster init --advertise https://HOST:9000 /data1 /data2 ...`）、ほかのマシンから届くように `--network host` で作り直します（またはポートを公開し、ホストのアドレスを指定します）。

ドライブが 1 つのサーバー（引数なしの `pinion server`、Docker の既定の `docker run ... server /data`）は、オブジェクトを丸ごと 1 つのファイルで置いています。クラスタはこの形をプールとして使えないので、`pinion cluster init` は断ります。代わりに、新しいマシンでクラスタを作り、[`pinion migrate`](/migration/) でデータをコピーしてから、アプリの接続先をクラスタに切り替えます。

### ノードの一覧を手で書いて起動したクラスタ

1. 新しいノードを、今の一覧の後ろに自分のドライブを足した一覧で起動します。新しいノードは、プールが足されるまで待ちます。

   ```sh
   pinion server http://node{1...4}:9000/data{1...4} http://node{5...8}:9000/data{1...4}
   ```

2. 動いているノードで、新しいプールを足します。フォーマット、全ノードへの組み込み、使い始めまでを、動かしたまま行います。

   ```sh
   pinion admin pool add local http://node{5...8}:9000/data{1...4}
   ```

3. 今のノードは、次に再起動するときに長い一覧で起動します。今の一覧のままでも、`pools.json` から新しいプールを開きます。

全ノードを止めて、長い一覧で起動し直しても足せます。そのときは最初のノードが新しいプールをフォーマットし、ほかのノードはそれを待ちます。管理 API では `POST /pinion/admin/v1/pools`（`{"endpoints": [...]}`）です。

### しくみ

- **`pools.json`**：プールごとのドライブ（エンドポイント）と状態を記録し、全プールの全ドライブに書きます。分散構成では、メタデータのリーダーだけが書きます。ほかのノードは、リーダーの知らせ（Raft）か、次の Ping で相手の版が新しいと気づいたときに読み直します。
- **2 段階の追加**：足すプールは、まず `adding`（全ノードが開くが、新しいキーは置かない）になり、全ノードが開いたあとで `active` になります。切り替えの途中で、同じキーが 2 つのプールに書かれることはありません。
- **ロック**：同じキーへの書き込みは、最初のプールのノードが受け持つロックで、どのプールに書くときも 1 つずつ順に処理します。そのため、プールを足すときに書き込みを止める必要はありません。

## マシンをまたいでデータを守る

新しいマシンで足したプールは、そのマシンの中だけにあります。そのマシンが止まると、そのプールのデータは読めず、壊れると失われます。「作り直し」は、プールを全部のマシンにまたがる 1 つのプールにし、どのマシンが 1 台なくなっても失わないようにします。考え方はマシンをまたいだ RAID と同じで、2 台なら 1 台分、3 台なら 2 台分、N 台なら N−1 台分の容量にデータを置けます。

```sh
pinion cluster relayout local --dry-run     # 何をするかの見積もり
pinion cluster relayout local --rate 100MB  # 始める（最大 100 MB/s）
pinion cluster relayout local --status      # 進み具合（--cancel で止める）
```

```text
Data on one machine only (lost with it): 1.2TiB

New pool: 8 drives over 2 machines, 1 set(s) of 8, EC:4 (50% of the space holds data)
  A machine that stops: no data is lost and reads go on; writes wait until it is back.
  Data: 1.2TiB, taking 2.4TiB now and 2.4TiB after (pools [0 1] move).

MACHINE                             DRIVES         FREE        NEEDS       WRITES
https://node1:9000                       4       3.1TiB       1.2TiB       1.2TiB (300.0GiB per drive)
https://node2:9000                       4       3.6TiB       1.2TiB       1.2TiB (300.0GiB per drive)
```

Console の「分散構成」→「マシンをまたいで守る」にも同じ見積もりが出ます。速さの上限を決めて、「作り直しを始める」で始められます。

- 新しいプールのドライブは、各マシンが今使っているディスクの中のフォルダ（`/data1/.pinion-pool2` など）です。マシンを交互に並べ、パリティは「1 つの組の中で 1 台が持つドライブの数」にします。
- そのあと、古いプールのデータを新しいプールへ移します。全部の古いプールを同時に移すので、同じオブジェクトを 2 度移すことはありません。S3 はそのまま使えます。空になった古いプールは撤去されます。新しいプールは古いドライブのフォルダ（`/data1`）の中にあるので、そのフォルダは消さないでください。
- **SSD への書き込み**：各マシンは、自分の分のデータを 1 回だけ書きます（表の WRITES）。古い断片を消すのは書き込みになりません。数百 TBW のコンシューマ向け SSD なら、作り直しで使うのはその 1% よりずっと少ない量です。`--rate` は速さに上限を付けます（書く総量は変わりません）。ドライブの発熱や応答の遅れを抑えたいときに使います。`--clean-trash` は、期限が過ぎたごみ箱を先に片付け、移す量を減らします。
- 空き容量が足りないマシンがあるときと、データがすでにすべてのマシンにまたがる 1 つのプールにあるとき（形は変わらず、ドライブを書き直すだけになるため）は断ります。cold のプールは対象外で、そのまま残ります（[SSD と HDD を組み合わせる](#ssd-と-hdd-を組み合わせる)）。
- `--cancel` で止めても、それまでに移したデータは新しいプールに残り、そのまま読めます。

マシンが 1 台止まったときにできること：

| マシンの台数 | 読み出し | 書き込み | 設定の変更（ユーザー、プールなど） |
|---|---|---|---|
| 2 台 | 続く | 戻るまで待つ | [立会い役](#2-台のための立会い役)がいれば続く。いなければ戻るまで待つ |
| 3 台以上 | 続く | 続く | 続く |

2 台では、1 つの組の断片はパリティと同じ数ずつ各マシンに置かれます。書き込みには半分より 1 つ多い断片が要るので、止まったマシンが戻るまで待ちます。どちらの場合もデータは失われません。

### 2 台のための立会い役

立会い役は、データを持たない 3 台目のマシンです。小さな VM や Raspberry Pi で足ります。メタデータの投票とロックだけを受け持ち、もう 1 台が止まっても残ったマシンが過半数を保てるようにします。そのため、ユーザーや設定、プールの操作は止まりません。立会い役がメタデータのリーダーになることはありません。

```sh
pinion cluster add local --witness   # `pinion join TOKEN` が表示されます
pinion join pinion-join-...          # 立会い役のマシンで実行します
```

`pinion cluster status local` に表示され、ロックの受け持ちにも加わります。トークンには管理者の認証情報が入るので、外に出さないでください。

## SSD と HDD を組み合わせる

遅いドライブ（HDD）のプールに、あまり読まないデータを置き、新しいオブジェクトは速いプールに置けます。

1. HDD のプールを cold にします。新しいオブジェクトは、ほかのプールに置かれるようになります。

   ```sh
   pinion admin pool tier local 1 cold      # 戻すときは pinion admin pool tier local 1 standard
   ```

2. ライフサイクルのルールで、古いオブジェクトを `COLD` へ移します。

   ```xml
   <LifecycleConfiguration>
     <Rule><ID>to-hdd</ID><Status>Enabled</Status><Filter><Prefix>logs/</Prefix></Filter>
       <Transition><Days>30</Days><StorageClass>COLD</StorageClass></Transition></Rule>
   </LifecycleConfiguration>
   ```

- 最新の版が指定の日数を過ぎたキーを、すべての版ごと移します。読み出しはそのままでき、GET と HEAD は `x-amz-storage-class: COLD` を返します。
- 移したキーに書き込むと、そのキーは今のプール（cold）に残ります。
- 最後の標準のプールは cold にできません。標準のプールが全部いっぱいか撤去中のときは、新しいオブジェクトも cold に置きます。
- 組み合わせの例：SSD のマシン 2 台を作り直して 1 つのプールにし、HDD のマシンを立会い役と cold の置き場にする。SSD と HDD を持つマシンと SSD のマシンなら、SSD どうしで作り直し、HDD を cold のプールにする（1 台の中の cold のプールは、そのマシンが止まっている間は読めません）。

## クラスタのメタデータ（Raft）

クラスタ全体で 1 つにそろえる必要がある小さな設定は、自前で実装した Raft（多数決で同じ記録を全ノードに残す仕組み）で複製します。

- Raft に入るもの：IAM のデータ、クラスタのメンバー、KMS の鍵の名前、レプリケーションの送り先、AI エージェントの承認の依頼。
- Raft に入らないもの：オブジェクトのデータとバケットの設定。これらはイレイジャーコーディングしたドライブに保存します。
- 投票するノード（voter）は最大 5 台です。それより多いノードは learner（記録を受け取るだけ）になります。`pinion cluster join` で参加したノードは learner として入り、追いついたら voter が 5 台になるまで自動で昇格します。
- IAM などを変えるには、voter の過半数が動いている必要があります。

## ロック

複数のノードが同じキーに同時に書くと、結果が食い違うおそれがあります。Pinion は、書き込みの前に過半数のノードからロック（期限付きの貸し出し）を取り、同じキーへの書き込みを 1 つずつ順に処理します。ロックは 30 秒の期限付きで、持っている間は自動で延長します。ロックを持ったノードが落ちても、期限が切れればほかのノードが取れます。

ロックを受け持つのは、最初のプールのノードです。プールを足しても変わりません。最初のプールを撤去すると（作り直しでも撤去します）、残るプールのノードと立会い役（合わせて最大 5 台）へ移ります。`pinion cluster status ALIAS` で今の受け持ちを確かめられます。移るときは、まず古い組と新しい組の両方の過半数からロックを取る期間をはさみます。全ノードがそれに移ったのを確かめてから、新しい組だけにします。こうすると、同じキーのロックが 2 か所で取られることはありません。

## 自動修復（Heal）

次の場合に、残りのドライブからデータを作り直します。

- 書き込みの途中でドライブが落ちたとき、読み出しで壊れたブロックを見つけたとき：そのキーを修復の待ち行列に入れ、すぐに直します。直せなかったものは 30 秒ごとにやり直します。
- 定期的な全体の確認：`PINION_HEAL_INTERVAL`（Go の期間の書き方、既定は `24h`）ごとに、全オブジェクトを確認します。`0` で止められます（待ち行列での修復は続きます）。複数ノードでは最初のノードが行います。
- 空のドライブに交換して起動したとき：その set の全体の修復をすぐに始めます。

手で修復するときは `pinion admin heal` を使います。

```sh
pinion admin heal local --dry-run          # 直さずに、何が壊れているかだけを見る
pinion admin heal local --deep             # 全ブロックを読んで検査し、直す
pinion admin heal local/photos/2026/       # バケットや prefix に絞る
pinion admin heal local --status           # 実行中、または最後のジョブの状態
```

```text
heal finished: 7 objects checked (healed=7)
  healed   ci-artifacts/builds/b1.bin
  healed   www/index.html
```

| フラグ | 意味 |
|---|---|
| `--dry-run` | 直さずに報告だけします |
| `--deep` | すべてのブロックを読んでハッシュを確かめます。付けないときは、ファイルの有無と大きさだけを確かめます |
| `--no-wait` | ジョブを始めたらすぐに戻ります。`--status` で進み具合を見ます |
| `--status` | 実行中、または最後のジョブの結果を表示します |

結果の状態は `ok`（問題なし）、`healed`（直した）、`damaged`（壊れているが直していない）、`failed`（健全なドライブが足りず直せない）、`removed`（途中で止まった書き込みの残りを消した）です。`failed` があると終了コードは 1 になります。同時に動かせるジョブは 1 つだけです。

### 読むだけの検査（pinion verify）

`pinion verify` は全ブロックを読んで、ビットロットや欠けがないかを調べます。何も書き換えません。

```sh
pinion verify local
```

```text
verify finished: 7 objects checked (ok=7)
All checked data is intact.
```

- 壊れたものがあると一覧を表示し、終了コード 1 で終わります。直すには `pinion admin heal` を実行します。
- `--no-deep` を付けると、ブロックを読まずにファイルの有無と大きさだけを確かめます。
- 1 ドライブの構成でも、MD5 で破損を調べられます。ただし直すことはできません。

## ドライブを交換する

1. `pinion admin info local` の `driveStatus` か、メトリクスの `pinion_drive_online` で、止まったドライブを確かめます。
2. そのドライブがあるノードの `pinion server` を止めます。
3. ディスクを交換し、前と同じパスにマウントします。中身は空にします。
4. `pinion server` を前と同じ引数で起動します。空のドライブは交換用としてフォーマットされ、起動時の表示に出ます。

   ```text
     New drive  : /mnt/disk3 (empty; formatted as a replacement, needs healing)
   ```

5. その set の全体の修復が自動で始まります。終わったら `pinion verify local` で確かめます。急ぐときは `pinion admin heal local` を手で実行してもかまいません。

## ノードを 1 台ずつ更新する

1 台のマシンが止まっても動き続けられる構成なら、ノードを 1 台ずつ更新するあいだも、読み書きは止まりません。そのためには、マシンが 3 台以上（2 台なら[立会い役](#2-台のための立会い役)を加える）で、プールがマシンをまたいで置かれていることが必要です（[マシンをまたいでデータを守る](#マシンをまたいでデータを守る)）。

1. 今ノードを止めてよいかを確かめます。

   ```sh
   pinion cluster upgrade-check local
   ```

   ```text
   ok    nodes     all 4 nodes answer
   ok    versions  every node runs the same version
   ok    metadata  4 voters; leader https://node2:9000 (it hands its role over when it stops)
   ok    locks     the lock service keeps a majority with one node stopped
   ok    pools     pools 0 stay readable and writable with any one machine stopped
   ok    heal      nothing waits to be healed on this node

   https://node1:9000                 v1.0.0
   https://node2:9000                 v1.0.0
   https://node3:9000                 v1.0.0
   https://node4:9000                 v1.0.0

   Ready: stop, upgrade and start the nodes one at a time; run this check again before each one.
   ```

   次のときは失敗します（終了コード 1）。先に直してください。
   - 止まっているノードがある
   - メタデータかロックの仕組みが過半数を保てなくなる
   - 読めなくなるプールや、書き込めなくなるプールがある
   - 撤去や作り直しが動いている

   `WARN` のときは進めてかまいません。たとえば修復待ちがあるときは、空になるまで待ちます。同じ確認は `GET /pinion/admin/v1/cluster/upgrade-check` でもできます。

2. 1 台のノードでサーバーを止め、新しい版を入れ（[アップグレード](/install/#アップグレード)）、同じ引数で起動します。そのノードがメタデータのリーダーなら、止まるときに役割をほかのノードに渡します。選挙を待たずに、クラスタの変更や IAM の書き込みが続きます。
3. ノードが戻るのを待ちます。`pinion cluster status local` で、オンラインで新しい版になっていることを確かめます。もう一度 `pinion cluster upgrade-check local` を実行します。止まっていたあいだに書かれたものは、裏で修復されてそのノードにも入ります。
4. 次のノードに進みます。

版がそろっていないあいだは、次のようになります。

- 新しいオブジェクトは、全ノードが読める形式でだけ書きます。版を伝えないノード（v1.0.0-rc.18 以前）は古いものとして扱います。全ノードが新しい版になるまでは、小さなオブジェクトを `meta.json` に入れず、検査用のハッシュは SHA-256 にし、`upgrade-check` は WARN を出します。
- 全ノードが新しい版になるまで、クラスタの変更（プールやマシンの追加、作り直し、撤去）は始めないでください。
- 元に戻すときは、同じ手順で 1 台ずつ、前の版に戻します。

## 状態を確かめる

| 方法 | わかること |
|---|---|
| `pinion admin info ALIAS` | set の構成、ドライブごとのオンライン状態と空き、修復の件数、ノードの一覧 |
| `pinion cluster status ALIAS` | ノードのオンライン状態と Raft での役割（leader・voter・learner） |
| `pinion cluster upgrade-check ALIAS` | 今ノードを止めてよいか（更新の前に） |
| `pinion status ALIAS` | 保護レベル（0〜4）と、次にやること |
| Console の「保護レベル」 | 保護レベルとドライブの状態 |
| メトリクス | `pinion_drive_online`、`pinion_drive_free_bytes`、`pinion_drive_total_bytes`（[本番での運用](/operations/)） |

保護レベルは、1 ドライブなら 0、1 台のサーバーでのイレイジャーコーディングなら 1、複数ノードなら 2 です。全バケットでゴミ箱とレプリケーションを有効にすると 3、さらに Object Lock を使うと 4 になります。詳しくは [データを守る](/data-protection/) を見てください。

## 障害の練習（chaos）

本番の前に、ドライブが壊れたときの動きを手元で確かめられます。`pinion dev` は、1 つのプロセスの中で複数ノードのクラスタを起動します。ノードごとに別のポートを使い、本物と同じ内部 RPC で通信します。

1. 4 ノード × 4 ドライブのクラスタを起動します。

   ```sh
   pinion dev --nodes 4 --drives 4
   ```

   ```text
   Pinion {{version}} dev cluster: 4 node(s) x 4 drive(s), 1 set(s) of 16, EC:4
     node1      : http://127.0.0.1:9000
     node2      : http://127.0.0.1:52754
     node3      : http://127.0.0.1:52755
     node4      : http://127.0.0.1:52756
     Console    : http://127.0.0.1:9001
     Data       : /tmp/pinion-dev-cluster-1227983062 (deleted on exit)
     Root user  : pinionadmin / pinionadmin
     Try        : pinion mb local/demo && pinion cp FILE local/demo/
                  pinion chaos kill-drive local node2/d1   # then read the file again
                  pinion verify local && pinion admin heal local
   ```

2. データを書き、ドライブを止めても読めることを確かめます。

   ```sh
   pinion mb local/demo
   pinion cp ./photo.jpg local/demo/
   pinion chaos kill-drive local node2/d1
   pinion cat local/demo/photo.jpg > /dev/null && echo "still readable"
   ```

3. ドライブのデータを壊し、検査と修復を試します。

   ```sh
   pinion chaos revive local node2/d1
   pinion chaos corrupt local node3/d2
   pinion verify local          # damaged が見つかり、終了コード 1
   pinion admin heal local --deep
   pinion verify local          # All checked data is intact.
   ```

| `pinion dev` のフラグ | 既定 | 意味 |
|---|---|---|
| `--nodes N` | 4 | ノードの数（1〜32） |
| `--drives N` | 4 | 1 ノードあたりのドライブ数（1〜16）。全体で 2 台以上が必要です |
| `--address ADDR` | `127.0.0.1:9000` | node1 の待ち受け先。ほかのノードは空いているポートを使います |
| `--console-address ADDR` | `127.0.0.1:9001` | Console の待ち受け先。`off` で無効 |
| `--data DIR` | 一時ディレクトリ | データの置き場所。指定すると終了しても残します |
| `--no-alias` | なし | alias `local` を登録しません |

| `pinion chaos` のサブコマンド | 内容 |
|---|---|
| `kill-drive ALIAS DRIVE` | ドライブを止めます（読み書きでエラーを返します） |
| `slow-drive ALIAS DRIVE [--delay 500ms]` | ドライブの操作を遅くします（既定 500ms） |
| `corrupt ALIAS DRIVE [--count 10]` | ドライブの断片ファイルを壊します（既定 10 個） |
| `revive ALIAS DRIVE` | 元に戻します |
| `status ALIAS` | 全ドライブの状態を表示します |

`DRIVE` は `d3`（1 ノードの 3 台目）、`node2/d1`（node2 の 1 台目）、またはエンドポイントそのものです。

障害の注入は、`--dev` で起動したサーバーか、`PINION_CHAOS=1` を設定したサーバーでだけ使えます。`pinion server --dev /tmp/d{1...4}` でも 1 ノードで練習できます。

> [!CAUTION]
> `PINION_CHAOS=1` を本番で設定しないでください。`admin:Chaos` を持つ人が、ドライブを止めたりデータを壊したりできるようになります。

## 1 ドライブ構成のディスク形式と制限

1 台のドライブで動かすサーバー（`pinion server /data`）は、イレイジャーコーディングとは別の形式（形式 v3）で保存します。

```text
<data>/
  .pinion.sys/format.json      形式と版
  .pinion.sys/tmp/             書き込み途中の一時ファイル（起動時に消す）
  .pinion.sys/multipart/       マルチパートのアップロード中のパート
  .pinion.sys/config/          IAM、KMS、レプリケーション、承認などの設定
  buckets/bkt-<name>/bucket.json                          バケットの設定
  buckets/bkt-<name>/objects/<h2>/<sha256(key)>/meta.json  キーの全バージョン
  buckets/bkt-<name>/objects/<h2>/<sha256(key)>/d-<id>     データ（32 KiB 以下のオブジェクトは meta.json の中）
  buckets/bkt-<name>/index/                               キーの索引
```

- オブジェクトの正本は `meta.json` です。`index/` の索引（並べたキーの一覧）は `meta.json` から作り直せる写しで、これがあるため起動時に全部の `meta.json` を読み直さずに済み、メモリもキーの数に比例して増えません。
- 形式 v2 のドライブは、開いたときに一度だけ v3 に上げます。元には戻りません。v3 を知らない古い Pinion は、v3 のドライブを開くのを拒みます。

制限は次のとおりです。

- 冗長性がありません。ディスクが壊れるとデータを失います（保護レベル 0）。
- `pinion verify` で破損を見つけられますが、直せません。別の場所のコピーから戻します。
- あとからドライブを足して、イレイジャーコーディングの構成に変えることはできません。1 ドライブのデータディレクトリを複数ドライブの一覧に入れると、「the drive belongs to a single-drive deployment」で起動を止めます。新しい構成を作り、`pinion migrate run` で S3 API 経由でコピーします。

詳しい形式は [docs/disk-format.md](https://github.com/paps-jp/pinion/blob/main/docs/disk-format.md) にあります。

## トラブルシューティング

| メッセージ | 原因と対処 |
|---|---|
| `N drives cannot be divided into erasure sets of 2 to 16 drives` | 台数が 2〜16 のどれでも割り切れません（17 台など）。4、6、8、12、16 台のように割り切れる台数にします |
| `parity EC:N is invalid for sets of M drives (1 to K)` | `PINION_STORAGE_CLASS_STANDARD` が範囲外です |
| `none of the endpoints is this node` | このノードのホスト名とポートが一覧にありません。`--address` のポートと、ホスト名の名前解決を確かめます |
| `endpoints A and B both resolve to this node` | 一覧の 2 つのホストが、どちらもこのノードを指しています |
| `only N of M drives agree on the pool layout` | ドライブの一覧や順番が、フォーマットしたときと違います |
| `the drive belongs to a single-drive deployment` | 1 ドライブ構成のディレクトリを複数ドライブで使おうとしています。`pinion migrate run` で移します |
| 起動時に `waiting for the other nodes` が続く | ほかのノードがまだ起動していないか、つながりません。ポート、ファイアウォール、root の認証情報が全ノードで同じかを確かめます |
| S3 が `ServiceUnavailable`（quorum lost） | 読み書きに必要な台数のドライブが動いていません。`pinion admin info` で止まったドライブを確かめて戻します |
| `join refused ... invalid join secret` | トークンが古くなっています。CA のあるノードで `pinion cluster token` を実行して新しいトークンを使います |

## 関連

- [データを守る](/data-protection/)：ゴミ箱、時刻を指定した復元、保護レベル
- [レプリケーション](/replication/)：別の拠点へのコピー
- [本番での運用](/operations/)：TLS、メトリクス、ヘルスチェック
- [ユーザーと権限](/iam/)
- [MinIO からの移行](/migration/)
- [CLI リファレンス](/reference/cli/)、[環境変数](/reference/environment/)
