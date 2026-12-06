---
title: よくある質問
description: ライセンス、MinIO との違い、対応していない機能、本番での利用、Windows、不具合の報告など、Pinion についてよく聞かれる質問と答えです。
---

Pinion を使い始める前に、よく聞かれる質問をまとめました。ここにない質問は、[GitHub の Issue](https://github.com/paps-jp/pinion/issues) で聞いてください。

## ライセンスは何ですか。商用で使えますか

`MIT OR Apache-2.0` です。MIT ライセンスと Apache License 2.0 のうち、好きな方を選べます。商用での利用、改変、再配布、フォークは自由です。条件は各ライセンスの本文（[LICENSE-MIT](https://github.com/paps-jp/pinion/blob/main/LICENSE-MIT)、[LICENSE-APACHE](https://github.com/paps-jp/pinion/blob/main/LICENSE-APACHE)）を見てください。

## 誰が開発していますか

[特定非営利活動法人ぱっぷす（PAPS）](https://www.paps.jp)が開発しています。Pinion は MinIO, Inc. とは関係のない、独立したプロジェクトです。「MinIO」は MinIO, Inc. の商標です。

## MinIO のコードを使っていますか

使っていません。Pinion は、MinIO のサーバーと `mc` のソースコードを読まずに作っています（クリーンルーム方式）。動きは、AWS が公開している S3 の資料と、クライアントから外側を観察した結果だけを根拠にしています。テストでは、Apache-2.0 の SDK（`aws-sdk-go-v2`、`minio-go`）を使っています。

## MinIO の代わりにそのまま使えますか

多くの場面で置き換えられるように作っています。

- `MINIO_ROOT_USER`、`MINIO_VOLUMES` などの環境変数を、そのまま受け付けます。
- `server /data --console-address :9001` や `server /data{1...4}` などの起動の書き方が、そのまま動きます。
- ヘルスチェックの URL（`/minio/health/live`、`/minio/health/ready`）とメトリクスのパスが同じです。
- CLI は `MC_HOST_<別名>` を読みます。

一方で、ディスク上のデータ形式は違い、`mc admin` の管理コマンドにも対応していません。詳しくは [S3 互換性](/compat/)と[環境変数リファレンス](/reference/environment/)を見てください。

## MinIO のデータディレクトリをそのまま読めますか

そのままでは読めません。Pinion のディスク上の形式は MinIO の形式（`xl.meta`）と互換がありません。移行には次の方法があります。

- `pinion migrate run`：S3 API を通してコピーします。MinIO が動いたままで使えます。
- `pinion migrate import`：止めた MinIO のドライブから直接読み込みます。
- `pinion server --minio-takeover`：止めた MinIO のドライブをその場で読みながら配信し、変更だけを Pinion のデータディレクトリに書きます。MinIO のファイルは書き換えません。

手順は [MinIO からの移行](/migration/)にあります。

## 対応していない機能は何ですか

主なものは次のとおりです。

- ACL（`private` 以外の付与）。代わりにバケットポリシーと IAM ポリシーを使います。
- Signature Version 2（HTML フォームからのアップロードのポリシーを除く）と SigV4a。
- ストレージクラスの移行（ライフサイクルの Transition）。
- バケットのアクセスログ（`PutBucketLogging`）。監査ログは OpenTelemetry で出します。
- `mc admin` 互換の管理 API。管理には `pinion admin` を使います。

未対応の操作には、理由を書いた `NotImplemented` エラーを返します。ceph/s3-tests での結果は [S3 互換性](/compat/)にあります。

## 本番で使えますか

{{version}} は 1.0 の候補版（リリース候補）です。機能はそろっていますが、まだ正式版ではありません。本番で使う前に、自分の使い方で十分に試し、データのバックアップ（別の場所へのレプリケーションや `pinion admin backup-config`）を用意してください。更新の前には、リリースノートで形式の変更を確かめてください（[インストール](/install/#アップグレード)）。

## Windows で動きますか

動きます。Windows の amd64 と arm64 向けのバイナリを配布しています。`pinion service install` で Windows のサービスとして動かせます。詳しくは[Windows のサービスとして動かす](/install/#windows-のサービスとして動かす)を見てください。

## データと鍵はどこに保存されますか

引数でドライブを指定しないと、データは `~/.pinion/data` に、自動で作った root の鍵は `~/.pinion/credentials.json` に保存します。CLI の接続先の別名は `~/.pinion/config.json` です。IAM のユーザーやポリシーは、データのディレクトリの中（`.pinion.sys/`）に暗号化して保存します。一覧は[インストール](/install/#ファイルの置き場所)にあります。

## root のパスワードを変えるにはどうしますか

新しいパスワードを `PINION_ROOT_PASSWORD` に、古いパスワードを `PINION_ROOT_PASSWORD_OLD` に設定して、一度だけ起動します。IAM の情報、レプリケーションの送り先の認証情報、AI エージェントの承認リクエストは root の鍵から作った鍵で暗号化しているため、古いパスワードで読み、新しいパスワードで暗号化し直します。次からは `PINION_ROOT_PASSWORD_OLD` は不要です。分散構成では、全ノードで同じ値を使います。root のパスワードを変えると、発行済みの一時的な鍵（STS）はすべて使えなくなります。

## ポート 9000 や 9001 がほかのプログラムに使われています

S3 API は `--address`（`PINION_ADDRESS`）、Web Console は `--console-address`（`PINION_CONSOLE_ADDRESS`）で待ち受け先を変えます。

```sh
pinion server --address :9100 --console-address :9101
```

Console の既定のポート 9001 が使われているときは、Console なしで起動し、ログに警告を出します。

## SignatureDoesNotMatch エラーが出ます

多くの場合、クライアントが仮想ホスト形式（バケット名をホスト名に入れる形）でアクセスしています。クライアントをパス形式にするか、サーバーに `PINION_DOMAIN` を設定してください。プロキシが Host ヘッダーを書き換えている場合や、シークレットキーが違う場合にも出ます。設定例は[クライアントからの利用](/client/)にあります。

## 1 台のサーバーでも、ディスクの故障に備えられますか

1 台のサーバーに複数のドライブ（4 台以上を勧めます）をつなぎ、`pinion server /data{1...4}` のように起動すると、イレイジャーコーディングでデータを分けて保存し、ドライブが壊れても読めるようになります。ドライブが 1 台だけのとき（保護レベル 0）は冗長性がないので、別の場所へのレプリケーションを組み合わせてください。詳しくは[分散構成](/distributed/)と[データを守る](/data-protection/)を見てください。

## 不具合はどこに報告すればよいですか

[GitHub の Issue](https://github.com/paps-jp/pinion/issues) に報告してください。次の情報があると、原因を早く見つけられます。

- `pinion version` の出力（版、コミット、OS、データ形式の版）
- 構成（ドライブとノードの数、Docker かどうか、TLS の有無）
- 再現の手順と、期待した結果・実際の結果
- エラーの全文（S3 のエラーコードと `hint`）と、`pinion doctor ALIAS` の出力

鍵、パスワード、社外に出せないデータは、Issue に書かないでください。

## 関連

- [クイックスタート](/quickstart/)
- [インストール](/install/)
- [S3 互換性](/compat/)
- [MinIO からの移行](/migration/)
- [クライアントからの利用](/client/)
- [環境変数リファレンス](/reference/environment/)
