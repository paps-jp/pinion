# MinIO のディスク形式（観察記録）

止めた MinIO のドライブを Pinion から直接読めるように、MinIO が書き出したファイルを調べた記録です。**MinIO のソースコードは読んでいません**（AGENTS.md の第 1 条）。

調べ方は次のとおりです。

1. 公開されている MinIO のイメージを Docker で動かします。
2. 中身の分かるオブジェクトを S3 API で書き込みます。
3. 書き出されたファイルを外から観察します。

手順は `scripts/minio-observe.sh` にあり、書き込むオブジェクト（コーパス）は `internal/minioformat/corpus_test.go` に定義しています。観察で得たドライブの中身は `internal/minioformat/testdata/corpus.tar.gz` に残しています。`internal/minioformat` のテストでは、この中身をデコードした結果が、S3 から読み出した結果（`manifest.json`）と一致することを確かめています。

- **観察した版**：`RELEASE.2026-08-04T00-00-00Z`（pgsty/minio。コミュニティによる MinIO のフォーク）
- **構成**：1 ドライブ（`xl-single`）、4 ドライブ（EC 2+2）、8 ドライブ（EC 4+4）
- **書いたもの**：
  - 大きさ：0 バイト、12 バイト、100 KiB、200 KiB、3 MiB
  - マルチパート（2 パート）
  - 日本語のキー、階層のあるキー
  - ユーザーメタデータ、タグ
  - バージョン付きのバケット（3 版と削除マーカー、最新が削除マーカーのもの）
  - バケットのポリシーとタグ
  - 標準のヘッダー（Cache-Control、Content-Disposition、Content-Encoding、Content-Language、Expires）
  - Object Lock のバケット（GOVERNANCE の保持期間とリーガルホールド付きのオブジェクト）

この文書の内容は観察した版についてのものです。ほかの版では違う可能性があります。

## ドライブの構成

```
<drive>/
  .minio.sys/format.json                      デプロイメントとセットの構成（JSON）
  .minio.sys/buckets/<bucket>/.metadata.bin/  バケットの設定（それ自体が 1 つのオブジェクト）
  .minio.sys/config/config.json/              サーバーの設定（KMS なしでは平文の JSON）
  .minio.sys/config/iam/                      IAM（下の「IAM」。KMS なしでは平文の JSON）
  .minio.sys/{tmp,multipart}/                 作業用（取り込みでは読まない）
  <bucket>/<key...>/xl.meta                   オブジェクトのメタデータ（全バージョン）
  <bucket>/<key...>/<data-dir UUID>/part.N    データ（埋め込みでない場合）
```

- **キー**：そのままディレクトリの階層になります。`dir/nested/key.bin` は `obs/dir/nested/key.bin/xl.meta` です。
- **オブジェクトかどうか**：`xl.meta` を含むディレクトリがオブジェクトです。
- **データのディレクトリ**：各バージョンの `DDir`（データディレクトリの UUID）が指すディレクトリです。中にはファイル（`part.N`）しかないので、キーの一覧には現れません。
- **キーの下のキー**：MinIO は、既存のキー `a` の下に `a/b` を書くことを受け付け、GET でも返します。ただし、MinIO の一覧（ListObjects）には `a/b` も `a/` も出てきません。ディスク上では、`a/xl.meta` と並んで `a/b/xl.meta` が置かれます。取り込みでは、データが失われないように、これらも一覧に含めて移します。
- **一覧の順序**：S3 の一覧はキーのバイト順です（`a` < `a-b` < `a.b` < `a/b` < `a0`）。ディレクトリを素直にたどると、`a/b` が `a-b` より先に出てしまいます。そこで取り込みでは、ディレクトリ `a` を「キー `a`」と「`a/` 以下」の 2 つに分けて並べ、正しい順序で一覧します（`WalkKeys`。全件を集めずに、指定の位置から読み始めます）。

### format.json

```json
{"version":"1","format":"xl","id":"<デプロイメント ID>",
 "xl":{"version":"3","this":"<このドライブの ID>",
       "sets":[["<ドライブ ID>", ...]],"distributionAlgo":"SIPMOD+PARITY"}}
```

- **`format`**：1 ドライブでは `xl-single`、複数のドライブでは `xl` です。
- **`sets`**：イレイジャーセットごとのドライブ ID の並びです。この並び順を「ドライブの位置」と呼びます。
- **オブジェクトのセット**：どのセットに置かれるかは、`distributionAlgo` で決まります。取り込みでは、すべてのセットを探すので、この計算は必要ありません。

## xl.meta

```
"XL2 "  u16 major=1  u16 minor=3      （リトルエンディアン）
bin     メタデータのブロック（MessagePack の値の並び）
uint32  チェックサム = XXH64(メタデータのブロック, seed 0) の下位 32 ビット
[埋め込みデータ]  u8 形式=1、続いて map{バージョン ID の文字列 → bin}
```

- **全体**：MessagePack（`msgpack.go`）で書かれています。
- **チェックサム**：XXH64 の公開仕様で計算した値と一致しました（`xxhash.go`）。
- **メタデータのブロックの中身**：
  - ヘッダーの版 `3`、メタデータの版 `3`、バージョンの数
  - 続いて、バージョンごとに、ヘッダーの bin とメタデータの bin の組
  - 並びは**新しい順**です。
- **バージョンのヘッダー**：要素 7 つの配列です。
  - `[バージョン ID (16 バイト), 更新時刻 (ns), 署名 (4 バイト), 種類, フラグ, n1, n2]`
  - **種類**：1 がオブジェクト、2 が削除マーカーです。
  - **フラグ**：埋め込みのときは 6、埋め込みでないときは 2 でした。
  - **n1・n2**：1 ドライブでは `0, 1`、EC では `2, 2`・`4, 4` でした。パリティ数とデータ数と思われますが、読むのには使いません。
  - **ドライブの間での一致**：ヘッダーは全ドライブで同じでした（`EcIndex` は含まれません）。そのため、ドライブの間で多数決を取るときに使います。
  - **署名**：XXH64 にも CRC32 にも一致しませんでした（未解明）。ただし、読むのには必要ありません。
- **バージョン ID**：null バージョンは 16 バイトすべてが 0 です。埋め込みデータのキーでは `"null"` になります。

### バージョンのメタデータ（オブジェクト：`Type: 1`）

```
{ "Type": 1,
  "V2Obj": { "ID", "DDir", "EcAlgo": 1, "EcM": データ数, "EcN": パリティ数,
             "EcBSize": 1048576, "EcIndex": このドライブのシャード番号 (1 始まり),
             "EcDist": [ドライブの位置ごとのシャード番号], "CSumAlgo": 1,
             "PartNums", "PartETags": nil, "PartSizes", "PartASizes",
             "Size", "MTime", "MetaSys": {...}, "MetaUsr": {...} },
  "v": <整数> }
```

- **`MetaUsr`**：S3 のメタデータを、名前をそのままの形で持っています。
  - `etag`：引用符なし。マルチパートでは `…-2` の形です。
  - `content-type`
  - `X-Amz-Meta-<名前>`：大文字と小文字は送ったとおりです。
  - `X-Amz-Tagging`：URL エンコードしたタグです。
  - `cache-control`、`content-disposition`、`content-encoding`、`content-language`、`expires`：標準のヘッダーです（小文字）。
  - `x-amz-object-lock-mode`、`x-amz-object-lock-retain-until-date`（ミリ秒付きの RFC 3339）、`x-amz-object-lock-legal-hold`（`ON`）：Object Lock の設定です。
- **`MetaSys`**：
  - `x-minio-internal-inline-data: "true"`：データを xl.meta に埋め込んだことを表します。
  - `X-Minio-Internal-actual-size`：マルチパートのときに付く、10 進の文字列です。
  - **未対応のもの**：暗号化や圧縮をしたオブジェクトは、ここに印が付くと考え、取り込みでは扱いません（印の名前は未観察です）。
- **`PartSizes` と `PartASizes`**：保存したときの大きさと、元の大きさです。暗号化も圧縮もしていなければ同じ値でした。

### 削除マーカー（`Type: 2`）

`{"Type": 2, "DelObj": {"ID", "MTime", "MetaSys": {}}, "v": …}`

## データ（part.N と埋め込み）

- **ブロックの分け方**：
  - パートを `EcBSize`（1 MiB）ごとのブロックに分けます。
  - 各ブロックを `EcM` 個のデータシャードに分けます。シャード 1 つの大きさは ⌈ブロックの長さ / EcM⌉ で、足りない分は 0 で埋まります。
  - 最後のブロックは短くなります（例：3 MiB + 123 バイトの最後のブロックは 123 バイトで、2 つに分けると 62 バイトずつ）。
- **シャードのファイル**：ブロックごとに `[ハッシュ 32 バイト][シャードの断片]` を並べたものです。
  - 例：1 ドライブで 3 MiB + 123 バイトのとき、ファイルの大きさは 3145851 + 4 × 32 です。
- **ハッシュ（`CSumAlgo: 1`）**：
  - SHA-256、SHA-512/256、MD5、SHA-1 のどれとも一致しませんでした。
  - 鍵付きのハッシュと考えられます（公開資料では HighwayHash と説明されています）。鍵が分からないため、**検証はしません**。
  - 代わりに、次の 2 つで中身の正しさを確かめます。
    1. パリティを計算し直してシャードと突き合わせる（1 つだけ壊れたシャードは、特定して直す）
    2. ETag（MD5）を比べる
- **シャードの置き場所**：ドライブの位置 p のドライブには、シャード `EcDist[p]` が入っています。`EcDist` は、オブジェクトごとに回転した並びでした（例：`[4 1 2 3]`）。
- **パリティ**：
  - 中身の分かるデータで観察しました。データシャードを 0x01 と 0x00 にしたとき、2+2 構成のパリティの行列は `[[3,2],[2,3]]` でした。
  - これは GF(2^8)（多項式 0x11d）上のヴァンデルモンド行列を系統化したものと同じで、Pinion の `internal/erasure` と**一致**します。
  - 4+4 構成でも、全オブジェクトのパリティが一致しました。
- **埋め込み**：
  - 小さいオブジェクトは、各ドライブの xl.meta の末尾に、そのドライブのシャードのファイルと同じ形で入ります。
  - 観察では、1 ドライブあたりのシャードが 100 KiB なら埋め込み、200 KiB なら別ファイルでした。
  - 0 バイトのオブジェクトは、データを持ちません。

## バケットの設定（.metadata.bin）

`.minio.sys/buckets/<bucket>/.metadata.bin` は、通常のオブジェクトと同じ形で保存されています（バケット名 `.minio.sys`、キー `buckets/<bucket>/.metadata.bin`）。

- **中身の構成**：`u16 形式=1, u16 版=1`（リトルエンディアン）のあとに、MessagePack の map が続きます。
- **持っている値**：`Name`、`Created`、`LockEnabled`
- **設定の文書**：`PolicyConfigJSON`、`LifecycleConfigXML`、`VersioningConfigXML`、`ObjectLockConfigXML`、`TaggingConfigXML`、`EncryptionConfigXML`、`NotificationConfigXML`、`ReplicationConfigXML`、`QuotaConfigJSON`、`BucketTargetsConfigJSON` など。
  - **S3 の XML・JSON をそのまま**持っています。設定していないものは空の bin です。
- **時刻**：`*UpdatedAt` と `Created` は拡張型 5 で、中身は 12 バイト（秒 8 バイト＋ナノ秒 4 バイト、ビッグエンディアン）です。

S3 の XML のままなので、Pinion の S3 API にそのまま渡して設定し直せます。
- Object Lock を有効にして作ったバケットは `LockEnabled` が true で、`ObjectLockConfigXML` に `<ObjectLockEnabled>Enabled</ObjectLockEnabled>` が入ります。バージョニングの XML は空のままでした（Object Lock があればバージョニングは有効、と読みます）。

## IAM（.minio.sys/config/iam）

KMS なしの MinIO（RELEASE.2025-09-07 と、それより前の版）で観察しました。どれも `.minio.sys` の中の 1 つのオブジェクトで、中身は平文の JSON です。

- **ユーザー**：`config/iam/users/<名前>/identity.json` が `{"version":1,"credentials":{"accessKey":…,"secretKey":…,"status":"on"},"updatedAt":…}`、`config/iam/policydb/users/<名前>.json` が `{"version":1,"policy":"readwrite,diagnostics",…}`（ポリシー名をカンマで区切る）。
- **サービスアカウント**：`config/iam/service-accounts/<アクセスキー>/identity.json`。`credentials` に `accessKey`、`secretKey`、`sessionToken`、`expiration`（期限なしは `1970-01-01T00:00:00Z`）、`status`（`on`/`off`）、`parentUser`、`name` があり、古いものには `claims` もあります。
  - `sessionToken` は JWT（HS512）で、本体（2 つ目の部分）に `accessKey`、`parent`、`sa-policy` が入ります。`sa-policy` が `embedded-policy` のときは `sessionPolicy` にポリシーの文書が base64 で入り、親の権限をさらに絞ります。`inherited-policy` のときは親の権限そのままです。
  - サービスアカウントのポリシーを変えたあと、JWT の本体は新しいポリシーになり、`credentials.claims` の `sessionPolicy` は古いまま残っていました。Pinion は JWT の本体を先に読み、読めないときだけ `claims` を使います。署名は確かめません（ファイルそのものを信頼する）。
  - 親が root のサービスアカウントは、`parentUser` が MinIO の root のアクセスキーです。
  - root のサービスアカウントには `policydb` の項目はありませんでした。
- **その他**：`config/iam/format.json`。

`--minio-takeover` は起動のたびに、ユーザーとサービスアカウントを Pinion の IAM に取り込みます（`internal/minioformat/iam.go`、`internal/server/server.go`）。Pinion に同じアクセスキーがあれば、そのままにします。`sa-policy` が分からないもの、埋め込みのポリシーが読めないもの、親が Pinion にないものは、元より広い権限にならないよう取り込みません。

## 取り込み

`pinion migrate import DRIVE... TARGET` が、この形式を読んで Pinion に取り込みます（[migration-from-minio.md](migration-from-minio.md) の 7.）。`internal/minioformat.Backend` が読み取り専用の `storage.SetBackend` として振る舞い、Pinion の S3 API を通して `migrate run` がそれを読みます。

## 分かっていないこと・対象外のもの

| 項目 | 状態 |
|---|---|
| ブロックのハッシュの鍵 | 不明。パリティと ETag で代わりに確かめる |
| バージョンのヘッダーの署名 | 不明（読むのには不要） |
| IAM のグループ、独自ポリシー、KMS で暗号化した IAM | 未観察 |
| SSE で暗号化したオブジェクト、圧縮したオブジェクト | 未観察。読み取りでは `ErrUnsupported` を返し、S3 経由の `migrate` で移す |
| マルチパートのアップロードの途中のもの（`.minio.sys/multipart`） | 取り込まない |
| 古い形式（`xl.json`、xl.meta 1.3 より前）と、ほかの版 | 未観察。読み取りでは `ErrUnsupported` を返す |
| 複数のサーバープール | 未観察（ドライブごとの format.json で読める見込み） |
| レプリケーションの状態 | 未観察 |
