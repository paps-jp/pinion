---
title: 中身の検索
description: 同梱のプラグイン pinion-search-text で、オブジェクトの中身（テキスト・HTML・JSON・PDF・Office）や、JSON Lines の束の文書を pinion search 'text:語' で探す方法を説明します。
---

Pinion は、キーやメタデータだけでなく、オブジェクトの中身も検索できます。`pinion search local/docs 'text:請求書 AND modified<30d'` で、その言葉を含むオブジェクトが見つかります。[メタデータの条件](/ai-agents/#メタデータ検索)とも自由に組み合わせられます。中身の検索は、管理者がバケットごとに入れます。入れるまでは何も索引しません。このページでは、入れ方、検索の書き方、束（クローラーが集めたページなど、多くの文書を 1 つに入れたファイル）、文書の数え方、暗号化・分散構成・遅いドライブとの組み合わせを説明します。

## しくみ

検索の処理は、Pinion に同梱のプラグイン `pinion-search-text` がします。リリースのアーカイブでは `pinion` の隣に、コンテナのイメージにも入っています。サーバーを起動すると、Pinion が子プロセスとして起動します。プラグインが止まっても、`text:` を含む検索が `SearchUnavailable` で失敗するだけで、ほかの機能はそのまま動きます。

- **中身は Pinion が送ります。** プラグインはオブジェクトを読まず、認証情報も持ちません。中身の検索を入れたバケットで、オブジェクトが書かれたり変わったりすると Pinion がその中身を送り、消されると削除を送ります。入れる前からあるオブジェクトは、後追い（バックフィル）で送ります。
- **辞書を使いません。** 日本語や中国語など空白で区切らない文字は 2 文字と 3 文字の窓に、ほかの言語は単語に分けます。人名や新しい言葉も探せます。
- **見つかったものは、本文と照らし合わせます。** 索引は取り出した本文（1 オブジェクト 1 MiB まで）を持っています。文字がばらばらに出てくるだけのオブジェクトは結果に出ません。結果には、見つかった所の前後の文も出ます。
- **索引はサーバーの中に置きます。** 場所は `.pinion.sys/plugin-data/search-text/` で、Pinion のシステムデータと一緒です。なくなったり壊れたりしたら、オブジェクトから作り直します。

プラグインを読み込まないときは、`PINION_BUNDLED_PLUGINS=off` にします。

## バケットに入れる

```sh
pinion search-text enable local/docs
```

```text
docs: 12480 objects (3.1GiB); about 9800 look like text (1.4GiB).
The index will take about 1.2GiB of disk and 25 minutes to build (estimates).
Enable text search for docs? [y/N] y
Text search enabled for docs. Indexing runs in the background: pinion search-text status local/docs
Search with: pinion search local/docs 'text:WORD'
```

先に見積もりが出ます。`--yes` を付けると、確認を飛ばします。索引は裏で作られ、進むにつれて検索で見つかるオブジェクトが増えます。

```sh
pinion search-text status local          # すべてのバケットの進み具合・索引した数・飛ばした数・索引の大きさ
pinion search-text skipped local/docs    # 索引できなかったオブジェクトと、その理由
pinion search-text reindex local/docs --yes            # 索引を捨てて作り直す
pinion search-text reindex local/docs --prefix inbox/  # あるプレフィックスの下を送り直す
pinion search-text disable local/docs    # 止めて、索引を捨てる
```

[管理画面](/console/)では、バケットのページの「中身の検索」で同じことができます。検索のページには「中身も探す」のチェックがあります。

入れる・切る・作り直すのは、管理者だけです（権限 `admin:TextIndex`）。

## 検索する

```sh
pinion search local/docs 'text:請求書'
pinion search local/docs 'text:"quarterly report" AND type=application/pdf'
pinion search local 'text:見積書 modified<30d key^sales/'      # 中身の検索を入れたすべてのバケット
pinion search local/docs 'text:請求書' --sort key               # 関連する順ではなく、キーの順
```

```text
2026-11-28 09:12:40  182.4KiB  docs/2026/11/invoice-0412.pdf  (title, body)
    title: 11月分の[請求書]をお送りします
    body: 下記のとおり[請求書]を発行いたします。お支払い期限は
```

見つかった言葉は、見つかった欄ごとに [ ] で囲んで表示します。

- `text:語` には、文字か数字が 2 つ以上要ります。空白を含む言葉は引用符で囲みます（`text:"new york"`）。
- `text:` は、メタデータ検索と同じように、ほかのどの条件とも組み合わせられます（`AND`・`OR`・`NOT`・かっこ）。
- 全角と半角、大文字と小文字、カタカナとひらがなは同じものとして探します。長音の「ー」は無視します（`ラメン` で「ラーメン」が見つかります）。日本語の文字の間の空白や改行も無視します（`山田花子` で「山田 花子」が見つかります）。
- どの結果も 1 つの `text:` を満たす検索では、関連する順に並びます。表題に見つかったものが先で、次に見出し・説明・画像の説明・本文の順です。単語の途中で切れていないものが先、新しいオブジェクトが先です。`--sort key` を付けるとキーの順に並びます。ほかの検索（たとえば `text:A OR size>1GB`）も、キーの順です。
- 結果には、検索した人が読めるオブジェクト（`s3:ListBucket` に加えて `s3:GetObject`）だけが出ます。
- 検索の言葉は、URL やログに残しません。CLI・管理画面・MCP の `search_objects` は、`text:` を含む検索を `POST /pinion/admin/v1/search` の本文で送ります。`GET /search` は、`text:` を含む検索を断ります（`TextSearchNeedsPost`）。

## 索引するもの

| 種類 | 読むところ |
|---|---|
| テキスト・CSV・ログ | 本文 |
| Markdown | 前付け（front matter）の表題と説明、見出し、画像の説明、本文 |
| HTML・XML | 表題、見出し、meta の説明、画像の説明、本文（script と style は飛ばします） |
| JSON・JSON Lines | 文字列の値（`title`・`name`・`description` などは欄になります） |
| Word・Excel・PowerPoint（docx・xlsx・pptx） | プロパティ、見出し、スライドの表題、本文、ノート |
| PDF | テキスト層（日本語・中国語・韓国語の CID フォントを含む） |

- テキストの形式は UTF-8 だけです。
- 50 MiB を超えるオブジェクトは送りません。
- Office と PDF は、別のプロセスが時間の上限（30 秒）とメモリの上限（1 GiB）付きで読みます。壊れたファイルや悪意のあるファイルでも、プラグインは止まりません。
- 暗号化されたファイル（パスワード付きの PDF や Office）、壊れたファイル、ほかの形式（画像、アーカイブなど）は飛ばします。`pinion search-text skipped` で、理由ごとに確かめられます。

## 束：1 つのオブジェクトに多くの文書

1 つのオブジェクトに多くの文書が入っていることがあります。たとえばクローラーは、集めたページを 1 行に 1 つの JSON にして、1 時間に 1 つのファイルに書きます。そうしたオブジェクトを束の決まりのファイルに書くと、1 行が 1 つの文書になり、文書ごとに探し、並べ、表示します。

```json
{"bundles": [{"match": "crawl/*.jsonl", "key": "url", "group": "site", "time": "fetched_at",
              "fields": {"title": "title", "heading": ["h1", "ld.name"], "description": "meta_description", "body": "text"},
              "attrs": ["lang", "status"]}]}
```

```sh
pinion search-text enable local/crawl --bundles bundles.json
```

| 項目 | 意味 |
|---|---|
| `match` | 束のオブジェクトのキー。`*` はどんな文字の並びにも（スラッシュも）、`?` は 1 文字に合います |
| `key` | 文書を見分ける値（URL など）の項目 |
| `group` | 省略可。文書のまとまり（サイトなど）の項目。`--per-group` と数えるときに使います |
| `time` | 省略可。文書の時刻（RFC 3339、または Unix 秒かミリ秒） |
| `fields` | 欄（`title`・`heading`・`description`・`alt`・`body`）ごとの項目。1 つの名前か、文字をつなげる名前の並び。`a.b` で入れ子の項目を指します |
| `attrs` | 文書と一緒に返す項目（索引はしません） |

別の束の決まりで入れ直すと、索引を作り直します。

束のバケットを検索すると、合う文書を含む束が、その文書と一緒に返ります。

```sh
pinion search local/crawl 'text:請求書'                    # 束ごとに 10 件まで
pinion search local/crawl 'text:請求書' --per-object 100
pinion search local/crawl 'text:請求書' --per-group 3      # サイトごとに 3 件まで
pinion search local/crawl 'text:請求書' --all-documents    # 同じキーの文書をすべて
```

- 同じキーの文書は、いちばん新しいものだけを返します。`--all-documents` を付けると、すべて返します。
- オブジェクトを書き直すと、その束の文書はまとめて入れ替わります。消すと、まとめて消えます。
- **縮めた束**：束は gzip で縮めてもかまいません（全体で 1 つのメンバーでも、1 行ごとのメンバーでも。行を書き足していく書き手は 1 行ごとになります）。中身の先頭で見分けるので、Content-Type は問いません。`"match": "crawl/*.jsonl.gz"` と書きます。展開した大きさは 1 つの束で 256 MiB まで、1 行で 16 MiB までです。
- **N グラムの取り込み**：ほかで N グラムに分けた文書を、本文なしで取り込めます。キーが `.ngt` で終わるオブジェクトです。ほかの文書と同じように探したり数えたりできますが、前後の文は出ません。形式は、プラグインの README（`plugins/search-text/README.md`）にあります。

## 文書を数える

```sh
pinion search-text count local/crawl 'text:請求書' --by day,group --tz Asia/Tokyo
pinion search-text count local/crawl --by group --from 2026-12-01 --to 2026-12-01 --dedupe
```

`count` は文書（束の行。ほかのオブジェクトは 1 つで 1 件）を数えます。`text:` を 1 つ付けると、それを含む文書だけを数えます。タイムゾーンでの日ごと、まとまりごとに分けられ、多い順に出ます（1,000 行まで。`--limit`）。

- `--from` と `--to` には、日付（両端の日を含む）か RFC 3339 の時刻（`--to` は含まない）を書きます。
- `--dedupe` を付けると、同じキーの文書を行ごとに 1 件と数えます。
- `--verify` を付けると、検索と同じように本文と照らし合わせます。付けないと索引だけで数えるので速いですが、文字がばらばらに出てくるだけの文書も数えることがあります。
- 数えるには、バケット全体に `s3:ListBucket` と `s3:GetObject` が要り、一部にでも Deny があってはいけません。数は中身について教えてしまうからです。

AI エージェントからは、MCP の `count_documents` で同じことができます。

## 暗号化したバケット

既定の暗号化（SSE-S3、または組み込みの KMS での SSE-KMS）をかけたバケットでも、中身の検索を入れられます。Pinion がオブジェクトを復号して中身を送り、プラグインは索引を暗号化します。鍵は Pinion がバケットごとに作って呼び出しのたびに渡し、ディスクには書きません。暗号化をかける前に作った索引や、別の鍵で作った索引は、作り直します。

## 分散構成

[分散構成](/distributed/)では、索引を持つのは 1 台、メタデータのリーダーです。どのノードも、自分を通して書かれたオブジェクトの中身をそこへ送り、検索や数えるのもそこへ回します。`pinion search-text status` に、そのノードが出ます。

リーダーが替わると、新しいリーダーがオブジェクトから索引を作り直します（最後に索引を持っていたノードなら、そのまま使います）。終わるまで、検索の結果は欠けます。大きいバケットでは、入れたときと同じくらいかかります。

## 速いドライブと遅いドライブ

オブジェクトが遅いドライブへ移っても、中身の検索はそのまま使えます。

- [cold のプール](/distributed/#ssd-と-hdd-を組み合わせる)を使うと、ライフサイクルの Transition（`COLD`）で、古いオブジェクトを版ごと HDD へ移せます。移ったオブジェクトも索引に残り、前と同じように見つかります。移すだけでは、索引を作り直しません。
- 検索は索引を読み、オブジェクトは読みません。オブジェクトが遅いドライブにあっても、検索は速いままです。索引は、Pinion のシステムデータと一緒の場所にあります。

## 管理 API

どれも `/pinion/admin/v1` の下で、S3 のリクエストと同じように署名します。

| リクエスト | すること |
|---|---|
| `GET /text-index` | すべてのバケットの状態 |
| `GET /text-index/BUCKET` | バケットの状態 |
| `PUT /text-index/BUCKET` | 入れる（本文は省略できます。`{"bundles": [...]}`。`?dryRun=true` で見積もりだけ） |
| `DELETE /text-index/BUCKET` | 切って、索引を捨てる |
| `GET /text-index/BUCKET/skipped` | 索引できなかったオブジェクトと理由 |
| `POST /text-index/BUCKET/reindex` | 作り直す、またはプレフィックスの下を送り直す |
| `POST /search` | 検索（本文：`{"bucket": "docs", "q": "text:語", "limit": 100}`） |
| `POST /search/count` | 数える（本文：`{"bucket": "crawl", "q": "text:語", "by": ["day", "group"], "tz": "Asia/Tokyo"}`） |

## エラー

| エラー | 原因と直し方 |
|---|---|
| `TextSearchNotEnabled` | そのバケットに中身の検索が入っていません。管理者が `pinion search-text enable` で入れます。 |
| `SearchUnavailable` | プラグインが動いていません。`pinion plugin status` と、`PINION_BUNDLED_PLUGINS` が `off` でないことを確かめます。 |
| `TextSearchNeedsPost` | `GET /search` に `text:` が入っています。`POST /search` の本文で送ります。 |
| `InvalidQuery: a text: term needs at least 2 letters or digits` | 言葉を長くします。 |
| 「checking the text took too long」 | `--verify` で数える文書が多すぎます。期間を狭めるか、`--verify` なしで数えます。 |
