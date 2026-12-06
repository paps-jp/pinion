---
title: インストール
description: リリースのバイナリ、Docker、Docker Compose、ソースからのビルドで Pinion を入れ、systemd、Windows、launchd のサービスとして動かし、更新・削除するまでの手順です。
---

Pinion は 1 つのバイナリ（`pinion`、Windows では `pinion.exe`）で、サーバーとクライアントの両方の役割を持ちます。本体は Go の標準ライブラリだけで書いていて、実行に必要なライブラリやランタイムはありません。このページでは、使う環境に合わせた入れ方と、本番に近い形で動かすための設定、更新と削除の方法を説明します。とりあえず動かしてみたいときは[クイックスタート](/quickstart/)から始めてください。

## 入れ方を選ぶ

| 方法 | 向いている用途 |
|---|---|
| [リリースのバイナリ](#リリースのバイナリを使う) | Linux・macOS・Windows の PC やサーバーに直接入れる |
| [Docker](#docker-で動かす) | コンテナで動かす。CI やテスト環境 |
| [Docker Compose](#docker-compose-で動かす) | 設定をファイルに書いて、コンテナを管理する |
| [ソースからビルド](#ソースからビルドする) | 未リリースの変更を試す。配布物のない環境 |

リリースのバイナリは、次の 6 種類を用意しています。

| OS | CPU | ファイル名 |
|---|---|---|
| Linux | amd64（x86_64） | `pinion_{{version}}_linux_amd64.tar.gz` |
| Linux | arm64（aarch64） | `pinion_{{version}}_linux_arm64.tar.gz` |
| macOS | amd64（Intel） | `pinion_{{version}}_darwin_amd64.tar.gz` |
| macOS | arm64（Apple シリコン） | `pinion_{{version}}_darwin_arm64.tar.gz` |
| Windows | amd64 | `pinion_{{version}}_windows_amd64.zip` |
| Windows | arm64 | `pinion_{{version}}_windows_arm64.zip` |

どの圧縮ファイルにも、同じ名前のディレクトリ（例：`pinion_{{version}}_linux_amd64/`）が 1 つ入っています。その中に、バイナリとライセンス（`LICENSE-MIT`、`LICENSE-APACHE`）と `README.md` があります。

> [!NOTE]
> {{version}} は 1.0 の候補版（リリース候補）です。`-rc.N` のような接尾辞の付いた版は GitHub ではプレリリースとして公開され、コンテナイメージの `latest` タグも更新しません。版を明示して使ってください。

## リリースのバイナリを使う

ファイルは [GitHub のリリース](https://github.com/paps-jp/pinion/releases)にあります。ダウンロードしたら、次の節の手順でチェックサムを確かめることを勧めます。

### Linux

1. 圧縮ファイルをダウンロードして展開します。arm64 の機械では `amd64` を `arm64` に読み替えてください。

   ```sh
   curl -LO https://github.com/paps-jp/pinion/releases/download/{{version}}/pinion_{{version}}_linux_amd64.tar.gz
   tar -xzf pinion_{{version}}_linux_amd64.tar.gz
   ```

2. フォルダーごと `/usr/local/lib/pinion` にコピーし、コマンドを PATH の通った場所にリンクします。ファイルはまとめて置いてください。テキスト検索には、`pinion` の隣にある `pinion-search-text` と `plugins/` が要ります（サーバーはリンクをたどって探します）。

   ```sh
   sudo mkdir -p /usr/local/lib/pinion /usr/local/bin
   sudo cp -R pinion_{{version}}_linux_amd64/. /usr/local/lib/pinion/
   sudo ln -sf /usr/local/lib/pinion/pinion /usr/local/bin/pinion
   ```

3. 版を表示して、動くことを確かめます。

   ```sh
   pinion version
   ```

   ```text
   pinion {{version}} (commit 45cccea, go1.27.0, linux/amd64, on-disk format v3)
   ```

   `on-disk format` は、この版が書き込むディスク上のデータ形式の版です。

### macOS

1. Apple シリコンの Mac は `darwin_arm64`、Intel の Mac は `darwin_amd64` を使います。Linux と同じく、テキスト検索がプラグインを見つけられるよう、フォルダーごと `/usr/local/lib/pinion` に置きます。

   ```sh
   curl -LO https://github.com/paps-jp/pinion/releases/download/{{version}}/pinion_{{version}}_darwin_arm64.tar.gz
   tar -xzf pinion_{{version}}_darwin_arm64.tar.gz
   sudo mkdir -p /usr/local/lib/pinion /usr/local/bin
   sudo cp -R pinion_{{version}}_darwin_arm64/. /usr/local/lib/pinion/
   sudo ln -sf /usr/local/lib/pinion/pinion /usr/local/bin/pinion
   pinion version
   ```

> [!TIP]
> ブラウザでダウンロードしたファイルは、macOS が「開発元を確認できない」として実行を止めることがあります。その場合は、中身を確かめたうえで `sudo xattr -dr com.apple.quarantine /usr/local/lib/pinion` を実行して、ダウンロードの印を外します。`curl` でダウンロードした場合は、この印は付きません。

OS の起動とともにサーバーを動かすときは、[macOS で launchd のサービスとして動かす](#macos-で-launchd-のサービスとして動かす)を見てください。

### Windows

PowerShell で次を実行します。

```powershell
irm https://paps-jp.github.io/pinion/install.ps1 | iex
```

このスクリプトは、PC に合った（amd64 か arm64 の）最新のリリースをダウンロードし、リリースの `SHA256SUMS` と照らし合わせます。そのうえで、`pinion.exe` を同梱のテキスト検索プラグインと一緒に入れ、そのフォルダーを PATH に加えます。

| 実行するユーザー | フォルダー | PATH |
|---|---|---|
| 自分 | `%LOCALAPPDATA%\Programs\pinion` | 自分の PATH |
| 管理者 | `C:\Program Files\Pinion` | すべてのユーザーの PATH |

もう一度実行すると、新しい版に更新します。管理者として実行したときは、そのフォルダーから動いている [Pinion のサービス](#windows-のサービスとして動かす)を止め、入れ替えたあとにまた起動します。版やフォルダーを選ぶときは、先に `$env:PINION_VERSION = "{{version}}"` や `$env:PINION_INSTALL_DIR = "D:\Tools\pinion"` を設定します。実行する前にスクリプトを読みたいときは、`irm https://paps-jp.github.io/pinion/install.ps1 -OutFile install.ps1` で保存してから `.\install.ps1 -Version {{version}}` と実行します（`-Dir DIR` と `-NoPath` も使えます）。

新しい PowerShell を開いて、動くことを確かめます。

```powershell
pinion version
```

手で入れるときは、zip を展開し（arm64 の PC では `windows_arm64`）、`pinion.exe` だけでなく**フォルダーの中身をすべて**コピーします。テキスト検索には、隣にある `pinion-search-text.exe` と `plugins\` が要ります。

```powershell
Invoke-WebRequest -Uri https://github.com/paps-jp/pinion/releases/download/{{version}}/pinion_{{version}}_windows_amd64.zip -OutFile pinion_{{version}}_windows_amd64.zip
Expand-Archive pinion_{{version}}_windows_amd64.zip -DestinationPath .
$dir = "$env:LOCALAPPDATA\Programs\pinion"
New-Item -ItemType Directory -Force $dir | Out-Null
Copy-Item .\pinion_{{version}}_windows_amd64\* $dir -Recurse -Force
[Environment]::SetEnvironmentVariable("Path", [Environment]::GetEnvironmentVariable("Path", "User") + ";$dir", "User")
```

Windows で使うときの注意は[後の節](#windows-で使うときの注意)にまとめています。

## チェックサムを確かめる

リリースには、すべての配布ファイルの SHA-256 を並べた `SHA256SUMS` が付いています。ダウンロードが途中で壊れていないこと、別のファイルにすり替わっていないことを確かめられます。

1. 同じリリースから `SHA256SUMS` をダウンロードします。

   ```sh
   curl -LO https://github.com/paps-jp/pinion/releases/download/{{version}}/SHA256SUMS
   ```

2. ダウンロードしたファイルと同じディレクトリで照合します。

   - Linux：

     ```sh
     sha256sum --check --ignore-missing SHA256SUMS
     ```

   - macOS：

     ```sh
     grep _darwin_arm64.tar.gz SHA256SUMS | shasum -a 256 -c
     ```

   - Windows（PowerShell）：

     ```powershell
     $file = "pinion_{{version}}_windows_amd64.zip"
     $expected = (Select-String -Path SHA256SUMS -Pattern $file -SimpleMatch).Line.Split(" ")[0]
     $actual = (Get-FileHash $file -Algorithm SHA256).Hash.ToLower()
     if ($actual -eq $expected) { "OK" } else { "MISMATCH" }
     ```

3. 一致すると、ファイル名の後ろに `OK` と表示されます（Windows の例では `OK` だけが表示されます）。

   ```text
   pinion_{{version}}_linux_amd64.tar.gz: OK
   ```

> [!WARNING]
> `FAILED` や `MISMATCH` と表示されたファイルは使わないでください。もう一度ダウンロードしても一致しないときは、[GitHub の Issue](https://github.com/paps-jp/pinion/issues) で知らせてください。

## Docker で動かす

コンテナイメージは `ghcr.io/paps-jp/pinion:{{version}}` で公開しています。同じイメージを Docker Hub でも `papsjp/pinion:{{version}}` として公開しています。linux/amd64 と linux/arm64 の両方に対応したマルチアーキテクチャのイメージです。

イメージの中身は次のとおりです（[Dockerfile](https://github.com/paps-jp/pinion/blob/main/Dockerfile)）。

| 項目 | 値 |
|---|---|
| ベースイメージ | `gcr.io/distroless/static-debian12:nonroot`（シェルやパッケージマネージャーのない最小のイメージ） |
| 実行ユーザー | `nonroot`（UID・GID は 65532） |
| バイナリ | `/usr/bin/pinion` |
| ENTRYPOINT / CMD | `["/usr/bin/pinion"]` / `["server", "/data"]` |
| データ | `/data`（VOLUME） |
| 設定ディレクトリ | `/home/nonroot/.pinion`（`PINION_CONFIG_DIR`） |
| 公開ポート | `9000`（S3 API）と `9001`（Web Console） |
| ヘルスチェック | 5 秒ごとに `pinion wait --timeout 2s http://127.0.0.1:9000` |

ENTRYPOINT が `pinion` なので、`docker run` のイメージ名の後ろには `pinion` のサブコマンドをそのまま書けます。MinIO のイメージと同じく `server /data` の形です。

### 起動する

1. root の鍵を決めて起動します。データは名前付きボリューム `pinion-data` に保存します。

   ```sh
   docker run -d --name pinion \
     -p 9000:9000 -p 9001:9001 \
     -e PINION_ROOT_USER=admin \
     -e PINION_ROOT_PASSWORD='change-me-to-a-long-secret' \
     -v pinion-data:/data \
     ghcr.io/paps-jp/pinion:{{version}}
   ```

2. 起動の表示を確かめます。

   ```sh
   docker logs pinion
   ```

   ```text
   Pinion {{version}}  (S3 compatible, MinIO compatible)
     S3 API     : http://127.0.0.1:9000
     Console    : http://127.0.0.1:9001
     Data       : /data
     Root user  : admin
     Credentials: environment
     Health     : http://127.0.0.1:9000/minio/health/ready
     Protection : level 0 - single drive, no redundancy: a disk failure loses data
     Next step  : pinion mb local/my-bucket   (alias "local" points to this server)
   ```

   表示される URL はコンテナの中から見た URL です。ホストからは `-p` で公開したポート（例では `http://localhost:9000` と `http://localhost:9001`）を使います。

3. コンテナの中の CLI で操作できます。起動時に、コンテナの中の別名 `local` が登録されています。

   ```sh
   docker exec pinion pinion mb local/photos
   docker exec pinion pinion ls local
   ```

MinIO と同じ名前の環境変数（`MINIO_ROOT_USER`、`MINIO_ROOT_PASSWORD` など）も使えます。使える環境変数の一覧は[環境変数リファレンス](/reference/environment/)にあります。

### 鍵とデータを残す

> [!WARNING]
> `PINION_ROOT_USER` と `PINION_ROOT_PASSWORD` を渡さずに起動すると、鍵を自動で作り、コンテナの中の `/home/nonroot/.pinion/credentials.json` に保存します。このディレクトリはボリュームではないため、コンテナを作り直すと別の鍵が作られます。IAM のユーザーなどの情報は root の鍵から作った鍵で暗号化して `/data` に保存しているので、鍵が変わると読めなくなります。本番では、鍵を環境変数で渡すか、`/home/nonroot/.pinion` にもボリュームをつないでください。

ホストのディレクトリをつなぐ（バインドマウント）場合は、UID 65532 が書き込めるようにしておきます。

```sh
sudo mkdir -p /srv/pinion/data
sudo chown -R 65532:65532 /srv/pinion/data
docker run -d --name pinion -p 9000:9000 -p 9001:9001 \
  -e PINION_ROOT_USER=admin -e PINION_ROOT_PASSWORD='change-me-to-a-long-secret' \
  -v /srv/pinion/data:/data \
  ghcr.io/paps-jp/pinion:{{version}}
```

名前付きボリュームは、イメージの中の `/data` の所有者を引き継ぐため、この作業はいりません。

root で動かしたサーバー（root で起動したバイナリや、`--user 0:0` で起動したコンテナ）が書いたデータは、イメージのユーザーでは開けません。このときサーバーは起動時に `permission denied` で止まり、開けなかったファイルとその所有者、2 つの直し方を表示します。データの所有者でコンテナを起動する（`--user 0:0`）か、止めてからデータを UID 65532 に渡します（`sudo chown -R 65532:65532 /srv/pinion/data`）。

### 開発やテストで使う

`--dev` を付けると、鍵が `pinionadmin` / `pinionadmin` に固定され、fsync（ディスクへの確実な書き込み）を省いて速く動きます。CI では `PINION_BUCKETS` で起動時にバケットを作れます。

```sh
docker run --rm -p 9000:9000 -e PINION_BUCKETS=artifacts,cache \
  ghcr.io/paps-jp/pinion:{{version}} server --dev /data
```

GitHub Actions 向けの使い方は [CI での利用](/ci/)を見てください。

### ヘルスチェック

イメージのヘルスチェックは、コンテナの中で `pinion wait local` を実行します。サーバーは準備ができると、別名 `local` を自分自身（スキーム、ポート、アドレス）に向けます。そのため、TLS（HTTPS）やクラスタの証明書を使っていても、`--address` でポートを変えていても、ヘルスチェックは動きます。`docker ps` の `STATUS` 欄に `(healthy)` と表示されれば準備完了です。

> [!CAUTION]
> `--no-alias` を付けたときや、設定ディレクトリに別のサーバーを指す別名 `local` がすでにあるときは、組み込みのヘルスチェックは失敗し続けます。イメージにはシェルがないので、`docker run --health-cmd` は使えません。Docker Compose の `healthcheck.test` に、`CMD` 形式でコマンドを書き直してください（例：`["CMD", "/usr/bin/pinion", "wait", "--insecure", "--timeout", "2s", "https://127.0.0.1:9000"]`）。

### イメージを自分で作る

リポジトリのルートで `docker build` を実行します。ビルドの段階で各 CPU 向けに作るので、`docker buildx` でマルチアーキテクチャのイメージも作れます。

```sh
docker build -t pinion .
docker run -p 9000:9000 -p 9001:9001 -e PINION_ROOT_USER=admin -e PINION_ROOT_PASSWORD=change-me-please pinion server /data
```

## Docker Compose で動かす

1. 次の内容で `compose.yaml` を作ります。鍵とデータの両方をボリュームに残します。

   ```yaml
   services:
     pinion:
       image: ghcr.io/paps-jp/pinion:{{version}}
       command: ["server", "/data"]
       ports:
         - "9000:9000"
         - "9001:9001"
       environment:
         PINION_ROOT_USER: admin
         PINION_ROOT_PASSWORD: ${PINION_ROOT_PASSWORD:?set PINION_ROOT_PASSWORD}
         PINION_TRASH_DEFAULT: 7d
       volumes:
         - pinion-data:/data
         - pinion-config:/home/nonroot/.pinion
       restart: unless-stopped

   volumes:
     pinion-data:
     pinion-config:
   ```

   `PINION_TRASH_DEFAULT: 7d` は、新しく作るバケットすべてで、削除・上書きしたデータを 7 日間残す設定です（[データを守る](/data-protection/)）。いらなければ消してください。

2. パスワードを `.env` ファイルに書きます。`compose.yaml` と同じディレクトリに置くと、Compose が読み込みます。

   ```ini
   PINION_ROOT_PASSWORD=change-me-to-a-long-secret
   ```

3. 起動して、状態を確かめます。

   ```sh
   docker compose up -d
   docker compose ps
   docker compose exec pinion pinion ls local
   ```

4 台のドライブに分けて保存する（イレイジャーコーディング）場合は、ボリュームを 4 つつなぎ、`command` を `["server", "/data{1...4}"]` にします。詳しくは[分散構成](/distributed/)を見てください。

## ソースからビルドする

Go 1.27 以降が必要です。外部のライブラリには依存しないので、ネットワークにつながっていなくてもビルドできます（テスト用の依存を除きます）。

```sh
git clone https://github.com/paps-jp/pinion.git
cd pinion
go build -o pinion ./cmd/pinion
./pinion version
```

Windows では `go build -o pinion.exe ./cmd/pinion` とします。`GOOS` と `GOARCH` を指定すれば、ほかの OS 向けにも作れます（例：`GOOS=linux GOARCH=arm64 go build -o pinion ./cmd/pinion`）。

このとき `pinion version` のコミットは `unknown` と表示されます。リリースと同じように版とコミットを埋め込むには、`-ldflags` を付けます。

```sh
go build -trimpath -ldflags "-s -w -X github.com/paps-jp/pinion/internal/version.Commit=$(git rev-parse --short HEAD)" -o pinion ./cmd/pinion
```

## Linux で systemd のサービスとして動かす

サーバーを OS の起動とともに立ち上げ、落ちたら再起動するには、systemd のサービスにします。ここでは専用のユーザー `pinion` で動かし、データを `/var/lib/pinion` に置く例を示します。

1. Pinion を `/usr/local/lib/pinion` に入れ、コマンドを `/usr/local/bin/pinion` にします（[Linux](#linux) の手順）。

2. 専用のユーザーと、データのディレクトリを作ります。

   ```sh
   sudo useradd --system --home-dir /var/lib/pinion --shell /usr/sbin/nologin pinion
   sudo install -d -o pinion -g pinion -m 750 /var/lib/pinion /var/lib/pinion/data
   ```

3. 設定を書く環境ファイル `/etc/pinion/pinion.env` を作ります。パスワードを含むので、root と `pinion` グループだけが読めるようにします。

   ```sh
   sudo install -d -m 755 /etc/pinion
   sudo install -m 640 -o root -g pinion /dev/null /etc/pinion/pinion.env
   sudoedit /etc/pinion/pinion.env
   ```

   ```ini
   # root の鍵（パスワードは 8 文字以上。例：openssl rand -base64 24 で作る）
   PINION_ROOT_USER=admin
   PINION_ROOT_PASSWORD=replace-with-a-long-random-secret
   # データの置き場所と、CLI の設定ディレクトリ
   PINION_VOLUMES=/var/lib/pinion/data
   PINION_CONFIG_DIR=/var/lib/pinion/config
   # 待ち受け先（既定値と同じ）
   PINION_ADDRESS=:9000
   PINION_CONSOLE_ADDRESS=:9001
   # TLS を使うときは public.crt と private.key を置いたディレクトリを指定する
   # PINION_CERTS_DIR=/etc/pinion/certs
   ```

4. ユニットファイル `/etc/systemd/system/pinion.service` を作ります。

   ```ini
   [Unit]
   Description=Pinion object storage (S3 compatible)
   Documentation=https://github.com/paps-jp/pinion
   Wants=network-online.target
   After=network-online.target

   [Service]
   Type=simple
   User=pinion
   Group=pinion
   EnvironmentFile=/etc/pinion/pinion.env
   ExecStart=/usr/local/bin/pinion server
   Restart=on-failure
   RestartSec=5s
   LimitNOFILE=65536
   NoNewPrivileges=true
   ProtectSystem=full
   PrivateTmp=true

   [Install]
   WantedBy=multi-user.target
   ```

5. サービスを有効にして起動し、状態を確かめます。

   ```sh
   sudo systemctl daemon-reload
   sudo systemctl enable --now pinion
   systemctl status pinion
   journalctl -u pinion -f
   ```

   ログの最初に、起動の表示（`S3 API`、`Console`、`Data` など）が出ます。鍵を環境変数で渡しているので、`Credentials` は `environment` になり、パスワードは表示されません。

6. 管理する人の端末から、別名を登録して使います。

   ```sh
   pinion alias set prod http://127.0.0.1:9000 admin 'replace-with-a-long-random-secret'
   pinion status prod
   ```

> [!NOTE]
> `systemctl stop` は SIGTERM を送ります。Pinion は受け付け中のリクエストを最大 10 秒待ってから終了します。fsync は本番では既定で有効です（`PINION_FSYNC=0` で切れますが、停電時にデータを失うおそれがあるため勧めません）。

複数のドライブを使うときは `PINION_VOLUMES=/mnt/disk{1...4}/pinion` のように書きます。TLS、メトリクス、ログの設定は[本番での運用](/operations/)を見てください。

## Windows のサービスとして動かす

`pinion service` で、サーバーを Windows のサービスとして登録できます。誰もサインインしていなくても OS の起動とともに立ち上がり、落ちたときは Windows が起動し直します（5 秒後、5 秒後、その後は 30 秒後）。以下のコマンドは、「管理者として実行」で開いた PowerShell で実行します。

1. Pinion をすべてのユーザー向けに入れます（`C:\Program Files\Pinion` に入り、システムの PATH に加わります。[Windows](#windows) を参照）。サービスはその場所のファイルを動かします。

   ```powershell
   irm https://paps-jp.github.io/pinion/install.ps1 | iex
   ```

2. サービスを登録します。サービス用のフラグ以外の引数は、`pinion server` に渡ります。この例ではデータを `D:\pinion-data` に置きます。データの場所を書かないときは `C:\ProgramData\pinion\data` です。

   ```powershell
   pinion service install D:\pinion-data
   ```

   サービスは LocalSystem で動きます。フォルダー `C:\ProgramData\pinion` には、設定ファイル、ログ、自動で作った鍵、CLI の設定を置きます。開けるのは SYSTEM と Administrators だけです。

3. root のユーザー名とパスワードを自分で決めるときは、最初に起動する前に `C:\ProgramData\pinion\pinion.env` に書きます（1 行に 1 つ、`KEY=VALUE`）。`PINION_ADDRESS` や `PINION_PLUGINS_DIR` など、`pinion server` の設定はどれも書けます。このファイルがなければ、サーバーが鍵を作って `C:\ProgramData\pinion\credentials.json` に保存します。

   ```ini
   PINION_ROOT_USER=admin
   PINION_ROOT_PASSWORD=replace-with-a-long-random-secret
   ```

4. サービスを起動して、状態を確かめます。

   ```powershell
   pinion service start
   pinion service status
   Get-Content C:\ProgramData\pinion\pinion.log -Tail 20 -Wait
   ```

   サーバーが起動できないとき（ポートが使われている、ドライブがないなど）は、`pinion service start` がログの最後を表示します。ログは 32 MiB を超えると `pinion.log.1` に移します。

   サービスは別名 `local` を登録しません。自分のユーザーで登録します。

   ```powershell
   pinion alias set local http://127.0.0.1:9000 admin 'replace-with-a-long-random-secret'
   ```

5. ほかのコンピューターから使えるようにします。サービスについては Windows Defender ファイアウォールが確認を出さないので、ポートを自分で開けます。

   ```powershell
   New-NetFirewallRule -DisplayName Pinion -Direction Inbound -Protocol TCP -LocalPort 9000,9001 -Action Allow
   ```

| コマンド | すること |
|---|---|
| `pinion service install [--name pinion] [--config-dir DIR] [--manual] [サーバーの引数...]` | サービスを登録する（`--manual`：OS の起動時には立ち上げない） |
| `pinion service start` / `stop` | 起動する／止まるまで待って止める |
| `pinion service status` | 状態、プロセス、起動の種類、コマンドライン、フォルダー |
| `pinion service uninstall` | 止めて登録を消す。フォルダーとデータは残る |

`--name` を使うと、複数のサーバーを並べて動かせます。それぞれに専用のフォルダー（`C:\ProgramData\名前`）とポートを使います。引数を変えるときは、`pinion service uninstall` してから登録し直します。データはそのまま残ります。`services.msc` や `Get-Service pinion` でも見られます。

## macOS で launchd のサービスとして動かす

サーバーを、誰もサインインしていなくても OS の起動とともに立ち上げ、落ちたら起動し直すには、launchd のデーモンにします。ここでは、すべてを `/usr/local/var/pinion` に置き、Mac の 1 つのアカウントでサーバーを動かす例を示します。

1. Pinion を `/usr/local/lib/pinion` に入れ、コマンドを `/usr/local/bin/pinion` にします（[macOS](#macos) の手順）。

2. サーバーを動かすアカウントを決めて（ここでは自分のアカウント。システム設定の「ユーザとグループ」で別の通常アカウントを作ると、データを自分のファイルから分けられます）、フォルダーを作ります。

   ```sh
   PINION_USER=$(whoami)
   sudo mkdir -p /usr/local/var/pinion/data /usr/local/var/pinion/config
   sudo chown -R "$PINION_USER" /usr/local/var/pinion
   sudo chmod 700 /usr/local/var/pinion
   ```

3. root のユーザー名とパスワードを自分で決めるときは、最初に起動する前に、設定フォルダーの `credentials.json` に書きます。plist には書かないでください。`/Library/LaunchDaemons` のファイルは、どのユーザーでも読めます。このファイルがなければ、サーバーが最初の起動時に作ります。

   ```sh
   sudo -u "$PINION_USER" sh -c 'umask 077; cat > /usr/local/var/pinion/config/credentials.json' <<'EOF'
   {"accessKey": "admin", "secretKey": "replace-with-a-long-random-secret"}
   EOF
   ```

4. デーモンの plist を作ります。サーバーのログは `/usr/local/var/pinion/pinion.log` に出ます。

   ```sh
   sudo tee /Library/LaunchDaemons/io.github.paps-jp.pinion.plist >/dev/null <<EOF
   <?xml version="1.0" encoding="UTF-8"?>
   <!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
   <plist version="1.0">
   <dict>
     <key>Label</key><string>io.github.paps-jp.pinion</string>
     <key>ProgramArguments</key>
     <array>
       <string>/usr/local/bin/pinion</string>
       <string>server</string>
       <string>--no-alias</string>
       <string>/usr/local/var/pinion/data</string>
     </array>
     <key>UserName</key><string>$PINION_USER</string>
     <key>EnvironmentVariables</key>
     <dict>
       <key>PINION_CONFIG_DIR</key><string>/usr/local/var/pinion/config</string>
     </dict>
     <key>RunAtLoad</key><true/>
     <key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
     <key>ThrottleInterval</key><integer>5</integer>
     <key>SoftResourceLimits</key><dict><key>NumberOfFiles</key><integer>65536</integer></dict>
     <key>StandardOutPath</key><string>/usr/local/var/pinion/pinion.log</string>
     <key>StandardErrorPath</key><string>/usr/local/var/pinion/pinion.log</string>
   </dict>
   </plist>
   EOF
   sudo chown root:wheel /Library/LaunchDaemons/io.github.paps-jp.pinion.plist
   sudo chmod 644 /Library/LaunchDaemons/io.github.paps-jp.pinion.plist
   plutil -lint /Library/LaunchDaemons/io.github.paps-jp.pinion.plist
   ```

   `pinion server` のほかの設定も、`PINION_ADDRESS` のように `EnvironmentVariables` に書きます。`KeepAlive` は、サーバーがエラーで終わったときや落ちたときに起動し直します。止めたときは起動し直しません。

5. デーモンを起動して、状態を確かめます。

   ```sh
   sudo launchctl bootstrap system /Library/LaunchDaemons/io.github.paps-jp.pinion.plist
   sudo launchctl print system/io.github.paps-jp.pinion | grep -E 'state|pid|last exit'
   tail -f /usr/local/var/pinion/pinion.log
   ```

6. 自分のユーザーで別名を登録します（デーモンは `--no-alias` で登録しません）。macOS のファイアウォールが有効なら、ほかのコンピューターからの接続を許可します。

   ```sh
   pinion alias set local http://127.0.0.1:9000 admin 'replace-with-a-long-random-secret'
   sudo /usr/libexec/ApplicationFirewall/socketfilterfw --add /usr/local/lib/pinion/pinion
   sudo /usr/libexec/ApplicationFirewall/socketfilterfw --unblockapp /usr/local/lib/pinion/pinion
   ```

| コマンド | すること |
|---|---|
| `sudo launchctl bootstrap system /Library/LaunchDaemons/io.github.paps-jp.pinion.plist` | 起動する（以後、OS の起動時にも立ち上がる） |
| `sudo launchctl bootout system/io.github.paps-jp.pinion` | 止める（サーバーに SIGTERM が届く。次の OS の起動時にはまた立ち上がる） |
| `sudo launchctl kickstart -k system/io.github.paps-jp.pinion` | 起動し直す |
| `sudo launchctl print system/io.github.paps-jp.pinion` | 状態、プロセス、最後の終了コード |

引数を変えるときは、デーモンを止めて plist を書き換え、また起動します。消すときは、止めてから plist を削除します。

## Windows で使うときの注意

- 設定ディレクトリは `%USERPROFILE%\.pinion` です（例：`C:\Users\you\.pinion`）。データの既定の置き場所は `%USERPROFILE%\.pinion\data` です。
- 既定ではすべてのネットワークで待ち受けるため、初回の起動時に Windows Defender ファイアウォールの確認が出ることがあります。この PC の中だけで使うなら `pinion server --address 127.0.0.1:9000 --console-address 127.0.0.1:9001` とします。
- 誰もサインインしていなくても動かし続けるには、サービスにします（[Windows のサービスとして動かす](#windows-のサービスとして動かす)）。
- サーバーは Ctrl+C で止まります。
- CLI でローカルのファイルを指定するときは、`C:\photos\cat.jpg` のようなドライブ名付きのパスか、`.\cat.jpg` のように `.` で始まるパスを使うと確実です。
- `pinion server --dev` の一時データは `%TEMP%` の下に作られ、終了時に消えます。

## ファイルの置き場所

Pinion が使うファイルの既定の場所です。`~` は、Linux と macOS ではホームディレクトリ、Windows では `%USERPROFILE%` です。設定ディレクトリ（`~/.pinion`）は、環境変数 `PINION_CONFIG_DIR` で変えられます。

| パス | 中身 | 変える方法 |
|---|---|---|
| `~/.pinion/data` | オブジェクトのデータ（引数でドライブを指定しなかったとき） | `pinion server DIR`、`PINION_VOLUMES` |
| `<データ>/.pinion.sys/` | IAM（ユーザー・ポリシー）やバケットの設定などの内部データ。IAM の情報は暗号化して保存 | データの場所と同じ |
| `~/.pinion/credentials.json` | 自動で作った root の鍵（権限 0600）。鍵を環境変数で渡したときと `--dev` のときは使いません | `PINION_ROOT_USER`、`PINION_ROOT_PASSWORD` |
| `~/.pinion/config.json` | CLI の接続先の別名（`pinion alias`）。サーバーは起動時にここへ `local` を登録します | `PINION_CONFIG_DIR`、`--no-alias` |
| `~/.pinion/certs/` | `public.crt` と `private.key` があれば、TLS に自動で使います | `--certs-dir`、`PINION_TLS_CERT`、`PINION_TLS_KEY` |
| `~/.pinion/certs-dev/` | `--tls` で作った開発用の自己署名証明書 | なし |
| `~/.pinion/cluster/` | `pinion cluster init` / `join` で作ったクラスタの設定と証明書 | `--cluster-dir`、`PINION_CLUSTER_DIR` |
| `~/.pinion/migrate/` | `pinion migrate` の進み具合（再開のため） | `pinion migrate` の `--state` |

> [!NOTE]
> 既定の構成では、データ（`~/.pinion/data`）が設定ディレクトリの中にあります。`~/.pinion` を消すとデータも消えます。本番では、データを専用のディスクやディレクトリに置くことを勧めます。

## アップグレード

1. [リリースノート](https://github.com/paps-jp/pinion/releases)と [CHANGELOG](https://github.com/paps-jp/pinion/blob/main/CHANGELOG.md) を読み、データ形式の変更や注意点を確かめます。

2. 設定とデータのバックアップを取ります。IAM とバケットの設定は、パスフレーズで暗号化した 1 つのファイルに書き出せます。

   ```sh
   export BACKUP_PASS='a-long-passphrase'
   pinion admin backup-config prod --out pinion-config-backup.json --passphrase-env BACKUP_PASS
   ```

3. サーバーを止め、ファイルを新しい版に入れ替えて、起動します。

   ```sh
   sudo systemctl stop pinion
   sudo mkdir -p /usr/local/lib/pinion
   sudo cp -R pinion_{{version}}_linux_amd64/. /usr/local/lib/pinion/
   sudo ln -sf /usr/local/lib/pinion/pinion /usr/local/bin/pinion   # 古い手順で pinion だけを入れていたときは、それを置き換える
   sudo systemctl start pinion
   ```

   Windows では、[インストール用のスクリプト](#windows)をもう一度実行します（Windows のサービスなら管理者として。サービスを止めてファイルを入れ替え、また起動します）。

   macOS の launchd のデーモンでは、先に止めてから、上書きではなくフォルダーごと入れ替えます（macOS は、署名された実行ファイルをその場で書き換えると実行を拒むことがあります）。

   ```sh
   sudo launchctl bootout system/io.github.paps-jp.pinion
   sudo rm -rf /usr/local/lib/pinion
   sudo mkdir -p /usr/local/lib/pinion
   sudo cp -R pinion_{{version}}_darwin_arm64/. /usr/local/lib/pinion/
   sudo launchctl bootstrap system /Library/LaunchDaemons/io.github.paps-jp.pinion.plist
   ```

   Docker Compose では、`image` のタグを新しい版に書き換えてから次を実行します。

   ```sh
   docker compose pull
   docker compose up -d
   ```

4. 版と状態を確かめます。

   ```sh
   pinion version
   pinion doctor prod
   ```

> [!CAUTION]
> 新しい版がディスク上の形式を更新すると、古い版はそのデータを読めません。たとえば v1.0.0-rc.5 からは、単一ドライブのデータを形式 v3 に更新し、それより前の版は v3 のドライブを拒否します。更新した後で古い版に戻すことは想定していないので、必ずバックアップを取ってから更新してください。v1.0.0-rc.13 では、erasure set の新しいオブジェクトの形式と、動いている間の 1 ドライブ構成の形式が変わります。[アップグレード](/operations/#アップグレード)を見てください。

> [!NOTE]
> 分散構成のローリングアップグレード（ノードを 1 台ずつ止めて更新し、止めずに続ける方法）は、まだ手順を用意していません。全ノードを止めて同じ版に入れ替えてから起動してください。

## アンインストール

1. サーバーを止めます。

   - systemd：

     ```sh
     sudo systemctl disable --now pinion
     sudo rm /etc/systemd/system/pinion.service
     sudo systemctl daemon-reload
     ```

   - Windows のサービス：`pinion service uninstall`（管理者の PowerShell で）
   - macOS の launchd：`sudo launchctl bootout system/io.github.paps-jp.pinion` のあと `sudo rm /Library/LaunchDaemons/io.github.paps-jp.pinion.plist`
   - Docker：`docker rm -f pinion`
   - Docker Compose：`docker compose down`

2. プログラムを消します（例：`sudo rm -r /usr/local/lib/pinion /usr/local/bin/pinion`。Windows では置いたフォルダーを消し、PATH から外します）。

3. データと設定を消します。必要なデータを別の場所に移してから行ってください。

   ```sh
   rm -rf ~/.pinion                      # 既定の設定ディレクトリ（既定のデータを含む）
   sudo rm -rf /var/lib/pinion /etc/pinion   # systemd の例で作ったもの
   Remove-Item -Recurse C:\ProgramData\pinion  # Windows のサービス（管理者の PowerShell で）
   sudo rm -rf /usr/local/var/pinion          # launchd の例で作ったもの
   docker volume rm pinion-data           # Docker の名前付きボリューム
   ```

> [!WARNING]
> データのディレクトリとボリュームを消すと、オブジェクトは元に戻せません。

## 関連

- [クイックスタート](/quickstart/)
- [Web Console](/console/)
- [クライアントからの利用](/client/)
- [本番での運用](/operations/)
- [分散構成](/distributed/)
- [CI での利用](/ci/)
- [環境変数リファレンス](/reference/environment/)
- [CLI リファレンス](/reference/cli/)
