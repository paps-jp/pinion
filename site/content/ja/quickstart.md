---
title: クイックスタート
description: Pinion をダウンロードしてサーバーを起動し、バケットを作ってファイルを置くまでを 5 分でたどります。
---

## 1. ダウンロードする

[GitHub のリリース](https://github.com/paps-jp/pinion/releases)から、使っている OS と CPU に合うファイルを選んで展開します。中身は、コマンドの `pinion`（Windows では `pinion.exe`）と、その隣に置くテキスト検索のプラグインです。まとめて置いてください。

```sh
# Linux（amd64）の例
curl -LO https://github.com/paps-jp/pinion/releases/download/{{version}}/pinion_{{version}}_linux_amd64.tar.gz
tar -xzf pinion_{{version}}_linux_amd64.tar.gz
sudo mkdir -p /usr/local/lib/pinion
sudo cp -R pinion_{{version}}_linux_amd64/. /usr/local/lib/pinion/
sudo ln -sf /usr/local/lib/pinion/pinion /usr/local/bin/pinion
pinion version
```

Windows では、代わりに PowerShell で次を実行します。

```powershell
irm https://paps-jp.github.io/pinion/install.ps1 | iex
```

Docker で動かす場合や、macOS の手順、Windows の詳しい手順は[インストール](/install/)を見てください。

## 2. サーバーを起動する

```sh
pinion server
```

引数を付けずに起動すると、次のように動きます。

- データを `~/.pinion/data` に保存します。
- root の鍵（アクセスキーとシークレットキー）を作り、`~/.pinion/credentials.json` に保存します。
- この PC の CLI から使えるよう、接続先の別名（alias）`local` を登録します。

起動すると、接続先と次にやることが表示されます。

```text
Pinion {{version}}  (S3 compatible, MinIO compatible)
  S3 API     : http://127.0.0.1:9000
  Console    : http://127.0.0.1:9001
  Data       : /home/you/.pinion/data
  Root user  : admin
  Password   : MgUEttPNstYCW6yzR7mR8XBXh5BmT2a6
  Credentials: /home/you/.pinion/credentials.json (generated)
  Health     : http://127.0.0.1:9000/minio/health/ready
  Protection : level 0 - single drive, no redundancy: a disk failure loses data
  Next step  : pinion mb local/my-bucket   (alias "local" points to this server)
```

> [!TIP]
> 鍵を自分で決めるときは、`PINION_ROOT_USER` と `PINION_ROOT_PASSWORD`（MinIO と同じ `MINIO_ROOT_USER` と `MINIO_ROOT_PASSWORD` でもかまいません）を設定してから起動します。パスワードは 8 文字以上にします。

## 3. バケットを作ってファイルを置く

別の端末を開いて、`pinion` コマンドで操作します。`local/` で始まるパスは、手順 2 で登録した `local` のサーバーを指します。

```sh
pinion mb --trash 7d local/photos       # バケットを作る（削除・上書きしたデータを 7 日間残す）
pinion cp ./cat.jpg local/photos/       # ファイルを置く
pinion ls local/photos                  # 一覧を見る
pinion cat local/photos/cat.jpg > copy.jpg   # 取り出す
pinion rm local/photos/cat.jpg          # 消す（ゴミ箱から戻せます）
```

```text
Bucket created successfully `local/photos`. Trash enabled (7 days).
`./cat.jpg` -> `local/photos/cat.jpg` (182KiB)
[2026-11-30 10:00:00 JST]   182KiB cat.jpg
```

フォルダごと送るときは `--recursive` を付けます。

```sh
pinion cp --recursive ./site/ local/www/
```

## 4. 管理画面を開く

ブラウザで [http://localhost:9001](http://localhost:9001) を開き、手順 2 で表示された `Root user` と `Password` でサインインします。バケットとオブジェクトの操作、ユーザーの追加、保護レベルの確認ができます。詳しくは [Web Console](/console/) を見てください。

## 5. ほかの S3 クライアントからつなぐ

Pinion は S3 と同じ API を話すので、aws CLI や各言語の SDK がそのまま使えます。接続先（エンドポイント）を `http://127.0.0.1:9000` にし、パス形式（path-style）でアクセスします。

```sh
export AWS_ACCESS_KEY_ID=admin
export AWS_SECRET_ACCESS_KEY=MgUEttPNstYCW6yzR7mR8XBXh5BmT2a6
export AWS_REGION=us-east-1
aws --endpoint-url http://127.0.0.1:9000 s3 ls s3://photos
```

Python（boto3）・Go・JavaScript などの例は[クライアントからの利用](/client/)にあります。

## 次にやること

- [データを守る](/data-protection/)：ゴミ箱、時刻を指定した復元、保護レベル。
- [ユーザーと権限](/iam/)：root の鍵を配らずに、用途ごとのユーザーを作ります。
- [分散構成](/distributed/)：4 台以上のドライブに分けて保存し、ディスクが壊れてもデータを失わないようにします。
- [本番での運用](/operations/)：TLS、メトリクス、診断、設定ファイル。
