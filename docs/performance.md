# 性能の計測

Pinion の性能は 3 つの層で測ります。改善の前後で同じマシンで測り、差を数字で示してください（AGENTS.md）。

| 層 | 何を測るか | 場所 |
|---|---|---|
| 部品 | Reed–Solomon、シャードの読み書き（ハッシュ込み）、SigV4 検証 | `internal/erasure/bench_test.go`、`internal/auth/bench_test.go` |
| バックエンド | 単一ドライブと erasure セットの PUT / GET / 劣化時 GET / HEAD / LIST（サイズ別、fsync あり・なし）。両方に同じワークロードを使う | `internal/storage/storagebench`、各バックエンドの `bench_test.go` |
| S3 リクエスト | HTTP ハンドラー、署名検証、本文の検査、バックエンド、レスポンスまで通しで | `internal/s3/bench_test.go` |
| 負荷試験 | 実際のサーバーに warp で並列に負荷をかける（レイテンシの分布も出る） | `scripts/bench.sh` |

## 実行方法

```sh
# Go のベンチマーク（-count 6 で回して benchstat で比べる）
go test -run '^$' -bench . -benchmem -count 6 \
  ./internal/erasure/ ./internal/auth/ ./internal/storage/disk/ ./internal/storage/erasure/ ./internal/s3/ > new.txt
go run golang.org/x/perf/cmd/benchstat@latest old.txt new.txt

# 一部だけ
go test -run '^$' -bench 'Set/Put/4KiB' -benchmem ./internal/storage/erasure/
PINION_BENCH_DRIVES=8 go test -run '^$' -bench Set -benchmem ./internal/storage/erasure/   # 8 ドライブ（EC 4+4）
PINION_BENCH_DRIVES=4 go test -run '^$' -bench S3 -benchmem ./internal/s3/               # S3 経由で erasure セット
PINION_BENCH_FSYNC=0  go test -run '^$' -bench S3 -benchmem ./internal/s3/               # fsync なし

# warp（Docker。この checkout からイメージを作る）
scripts/bench.sh
DRIVES=4 scripts/bench.sh
DURATION=1m CONCURRENT=64 WORKLOADS="put:4KiB get:1MiB" scripts/bench.sh
TARGET=host:9000 ACCESS_KEY=... SECRET_KEY=... scripts/bench.sh   # 既存のサーバー（比較用）
```

- warp は公開されている `minio/warp` イメージ（v1.3.1 に固定）を実行するだけで、ソースは使いません。
- 結果は `bench-results/<日時>/` に出ます（git の対象外）。ワークロードごとに要約（`.txt`）と warp のデータ（`.json.zst`）があり、`warp cmp` で 2 回の結果を比べられます（`scripts/bench.sh` の先頭のコメント）。
- CI はすべてのベンチマークを 1 回だけ実行して、壊れていないことを確かめます（時間は測りません）。
- **ディスクの空きに注意してください。** warp は get・mixed の前に既定で 2,500 個のオブジェクトを書き込みます（16 MiB なら 39 GiB、erasure セットではその約 2 倍）。Docker Desktop ではこれが仮想ディスクのファイルに書かれ、消しても自動では縮みません。そのため `scripts/bench.sh` は、get・stat・list・mixed の準備データを 1 ワークロードあたり `PREP_GIB`（既定 2 GiB）に抑えます。また、結果を置くディスクの空きが `MIN_FREE_GIB`（既定 30 GiB）を切ると止まります。PUT は `DURATION` の間、全速で書き続けます（30 秒で最大 10 GiB 程度）。大きな試験は本物のサーバーで `TARGET=...` を使って流してください。
- Go のベンチマークも一時ディレクトリ（Windows では C: の `%TEMP%`）に書き込みます。1 つのベンチマークが終わるたびに消えますが、16 MiB の PUT では 1 回に数 GB を使います。

### 数字を読むときの注意

- テストのドライブは同じディスク上のディレクトリです。erasure の数字は「ドライブを分けた構成の帯域」ではなく、erasure の処理と OS のファイル操作のコストを表します。
- Windows ではウイルス対策のリアルタイム保護がファイル作成のたびに入るので、小さいオブジェクトの PUT は Linux より大幅に遅く出ます。マシンや OS が違う結果は比べないでください。
- fsync ありの数字はディスクの書き込みキャッシュの設定で大きく変わります。

## ベースライン（v1.0.0-rc.8、2026-11-30）

- マシン：Intel Core i9-12900F（24 スレッド）、メモリ 48 GB、NVMe SSD、Windows 11
- Go のベンチマーク：Windows 上で直接実行（NTFS、go1.27、`-count 1`）
- warp：Docker Desktop（WSL2 の Linux VM、ext4）上の Pinion に対して、30 秒、並列数 20

### 部品

| ベンチマーク | 2+2 | 4+2 | 8+4 | 12+4 |
|---|---|---|---|---|
| `CodecEncode`（1 MiB ブロック） | 1,499 MB/s | 1,370 MB/s | 655 MB/s | 575 MB/s |
| `CodecReconstruct`（パリティ数ぶん欠損） | 1,009 MB/s | 1,067 MB/s | 608 MB/s | 623 MB/s |
| `EncodeStream`（MD5 + RS + SHA-256、64 MiB） | 355 MB/s | 391 MB/s | 245 MB/s | 263 MB/s |
| `DecodeStream` 正常 | 1,235 MB/s | 1,098 MB/s | 1,049 MB/s | 958 MB/s |
| `DecodeStream` 劣化 | 576 MB/s | 573 MB/s | 387 MB/s | 398 MB/s |

| ベンチマーク | 時間 | 確保 |
|---|---|---|
| `VerifyHeader`（SigV4 ヘッダー署名の検証 1 回） | 7.6 µs | 79 回 / 5.9 KB |
| `SigningKey`（署名鍵の導出） | 2.6 µs | 29 回 / 2.1 KB |

### バックエンド（1 操作あたり。PUT は新しいキー）

| ワークロード | 単一ドライブ | erasure 2+2（4 ドライブ） |
|---|---|---|
| PUT 4 KiB（fsync あり / なし） | 17.2 ms / 2.8 ms | 27.9 ms / 5.7 ms |
| PUT 1 MiB（fsync あり / なし） | 51 MB/s / 281 MB/s | 29 MB/s / 109 MB/s |
| PUT 16 MiB（fsync あり / なし） | 279 MB/s / 672 MB/s | 150 MB/s / 272 MB/s |
| PUT 4 KiB 並列（fsync あり） | 3.1 ms | 7.2 ms |
| GET 4 KiB / 1 MiB / 16 MiB（1 本） | 189 µs / 2,530 MB/s / 2,962 MB/s | 430 µs / 600 MB/s / 881 MB/s |
| GET 1 MiB / 16 MiB（並列） | 6,174 MB/s / 13,870 MB/s | 1,980 MB/s / 2,411 MB/s |
| GET 1 MiB / 16 MiB（1 ドライブ停止） | — | 399 MB/s / 556 MB/s |
| GET 16 MiB の確保量 | 5 KB | 33.9 MB |
| HEAD（並列） | 29 µs | 112 µs |
| LIST 1000 件（1 万件中） | 309 µs | 148 µs |

### S3 リクエスト（Go、`internal/client` から httptest のサーバーへ）

| ワークロード | 単一ドライブ | erasure 2+2 |
|---|---|---|
| PUT 4 KiB（1 本 / 並列） | 20.3 ms / 4.3 ms | 31.3 ms / 8.1 ms |
| PUT 16 MiB | 135 MB/s | 99 MB/s |
| GET 4 KiB（並列） | 203 µs | 272 µs |
| GET 16 MiB（並列） | 1,436 MB/s | 990 MB/s |
| HEAD（並列） | 166 µs | 189 µs |
| LIST 1000 件 | 8.3 ms（56,700 回の確保） | 7.3 ms |

### warp（Docker 上の Pinion、並列数 20）

| ワークロード | 1 ドライブ | 4 ドライブ（EC 2+2） |
|---|---|---|
| PUT 4 KiB | 766 obj/s（p50 25.6 ms、p99 81.5 ms） | 222 obj/s（p50 73.2 ms、p99 197 ms） |
| PUT 1 MiB | 264 MiB/s（p50 70 ms） | 59 MiB/s（p50 312 ms） |
| PUT 16 MiB | 347 MiB/s | 149 MiB/s |
| GET 4 KiB | 22,917 obj/s（p50 0.6 ms、p99 3.2 ms） | 12,621 obj/s（p50 1.3 ms、p99 4.3 ms） |
| GET 1 MiB | 4,593 MiB/s | 1,579 MiB/s |
| GET 16 MiB | 4,501 MiB/s | 1,388 MiB/s |
| STAT 4 KiB | 35,358 obj/s | 23,655 obj/s |
| LIST | 341,830 obj/s | 281,264 obj/s |
| MIXED 64 KiB（GET の割合） | 708 obj/s | 429 obj/s |

## ベースラインから読み取れること

改善の候補と、それを確かめるベンチマークです。（済）は下の「改善の記録」で対処したものです。

| 観察 | 根拠 | 確かめるベンチマーク |
|---|---|---|
| （済）erasure の書き込みは符号化より前後の処理が重い。RS の符号化だけなら 0.6〜1.5 GB/s なのに、MD5 と SHA-256 込みのストリームは 0.25〜0.39 GB/s で、全ドライブへの書き込みも 1 本の goroutine で順番に行う | `CodecEncode` と `EncodeStream` の差 | `EncodeStream`、`Set/EC*/Put/*`、warp `put` |
| （一部済）RS の符号化そのものもパリティが増えると遅い（8+4 で 655 MB/s）。1 バイトずつ表を引くループのため | `CodecEncode` | `CodecEncode`、`CodecReconstruct` |
| （一部済）4 ドライブにすると PUT 1 MiB が 4.5 分の 1、GET 16 MiB が 3.2 分の 1 になる | warp の 1 ドライブと 4 ドライブの差 | warp `DRIVES=4` |
| （済）erasure の GET はバッファを使い回していない（16 MiB の GET で 33.9 MB を確保） | `Set/EC*/Get/16MiB` の B/op | 同じ |
| （済）署名鍵の導出が SigV4 検証の 35% を占める（日付・リージョンごとにキャッシュできる） | `SigningKey` と `VerifyHeader` | `VerifyHeader` |
| erasure の HEAD は単一ドライブの 4 倍（全ドライブの `meta.json` を読んで照合する） | `Set/*/Stat` | `Set/*/Stat`、warp `stat` |
| LIST は S3 経由だとバックエンドの 27 倍かかる（XML の生成と解析。クライアント側の解析も同じプロセスで数えている） | `Set/List/1000` と `S3/List/1000` | `S3/List/1000` |
| fsync ありの小さい PUT は 1 本だと 17 ms。並列にするとグループコミットで 1 件あたり 3 ms まで下がる | `Put/4KiB/fsync` と `PutParallel` | 同じ |
| 1 ドライブ停止時の GET は正常時の 6〜7 割 | `GetDegraded` と `Get` | `GetDegraded` |

## 改善の記録

### 2026-11-30：erasure の読み書きの並列化、SigV4 の署名鍵キャッシュ

（この回の warp は準備データの上限を入れる前のスクリプトで流したため、get-16MiB の準備に 1 回あたり 39〜78 GiB を書き込んでいました。）

変更：

- erasure の書き込み：ドライブごとに goroutine を持たせ、シャードの SHA-256 と書き込みを並列に行う。次のブロックの読み込み・MD5・符号化を同時に進める（最大 3 ブロック先行）。ブロックのバッファを `sync.Pool` で使い回す。
- erasure の読み出し：1 ブロックに必要なシャードを並列に読んで検証し、次のブロックを裏で先に復号する。バッファを使い回し、データシャードをコピーせずに返す。
- Reed–Solomon：シャードを 16 KiB ずつ処理し（出力が L1 に載ったまま全入力を足し込む）、64 KiB 以上のシャードは最大 8 goroutine に分ける。係数 1 の足し込みは 8 バイト単位の XOR。乗算は 1 バイトずつ表を引くループのまま（8 バイト単位の版は計測で遅かった）。
- SigV4：署名鍵（日付・リージョン・サービスと秘密鍵で決まる）を最大 4096 件キャッシュする。

ディスク形式は変わりません。Go のベンチマークは `-count 5〜6` を benchstat で比べた中央値、warp は 1 回ずつ（30 秒）です。

| ベンチマーク | 変更前 | 変更後 | 差 |
|---|---|---|---|
| `VerifyHeader` | 7.68 µs / 79 回確保 | 4.86 µs / 51 回確保 | −37% |
| `CodecEncode` 2+2 / 8+4 | 1.44 GiB/s / 614 MiB/s | 5.07 GiB/s / 2.37 GiB/s | 3.5 倍 / 3.9 倍（並列化による。1 CPU では変わらない） |
| `EncodeStream` 2+2 / 8+4 | 323 / 239 MiB/s | 830 / 787 MiB/s | 2.6 倍 / 3.3 倍、確保は −89〜97% |
| `DecodeStream` 4+2 正常 / 劣化 | 1.06 GiB/s / 501 MiB/s | 4.27 GiB/s / 2.08 GiB/s | 4.0 倍 / 4.1 倍、確保は −99.9% |
| `Set/EC2+2/Put/1MiB`（fsync あり / なし） | 21.9 / 81.3 MiB/s | 82.4 / 144 MiB/s | 3.8 倍 / 1.8 倍 |
| `Set/EC2+2/Put/16MiB`（fsync あり / なし） | 114 / 231 MiB/s | 204 / 569 MiB/s | 1.8 倍 / 2.5 倍 |
| `Set/EC2+2/Put/4KiB/fsync`、`PutParallel/4KiB` | 10.4 ms、7.85 ms | 28.6 ms、7.44 ms | 有意差なし（fsync のばらつきが大きい） |
| `Set/EC2+2/Get/1MiB` / `16MiB` | 414 / 706 MiB/s | 1,225 / 1,865 MiB/s | 3.0 倍 / 2.6 倍 |
| `Set/EC2+2/GetParallel/16MiB` | 2.10 GiB/s | 5.50 GiB/s | 2.6 倍 |
| `GetDegraded/16MiB` | 601 MiB/s | 1,812 MiB/s | 3.0 倍 |
| `S3/Put/1MiB`（4 ドライブ） | 22.5 MiB/s | 65.5 MiB/s | 2.9 倍 |
| `S3/Put/16MiB`（4 ドライブ） | 109 MiB/s | 115 MiB/s | 有意差なし |
| `S3/Get/16MiB` / `GetParallel/16MiB`（4 ドライブ） | 491 MiB/s / 1.07 GiB/s | 865 MiB/s / 1.63 GiB/s | 1.8 倍 / 1.5 倍 |
| warp GET 1 MiB / 16 MiB（4 ドライブ） | 1,579 / 1,388 MiB/s | 2,843 / 2,667 MiB/s | 1.8 倍 / 1.9 倍（p50 は 11.5 → 6.3 ms、216 → 110 ms） |
| warp PUT 4 KiB / 1 MiB / 16 MiB（4 ドライブ） | 222 obj/s / 59 / 149 MiB/s | 318 obj/s / 71 / 132 MiB/s | +43% / +19% / −11%（1 回ずつの計測。並列 20 の PUT は Docker のディスクの書き込みと fsync で頭打ち） |

残っていること（次の候補）：

- 1 本の PUT は MD5（ETag、直列にしか計算できない）と、S3 の本文検査（CRC64NVME、`Content-MD5` があれば MD5 をもう一度）で頭打ちになる。`S3/Put/16MiB` が変わらないのはこのため。
- 乗算そのものの速さ（1 CPU で約 1.5 GB/s）は純 Go の表引きの限界。これ以上は SIMD（アセンブリ、または `simd/archsimd` の正式化を待つ）が必要。
- 遅いドライブを待たずにパリティで読む（ヘッジ）や読み込みのタイムアウトはまだない。
