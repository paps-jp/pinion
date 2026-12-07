---
title: ユーザーと権限
description: root の鍵を配らずに、用途ごとのユーザー・グループ・ポリシー・サービスアカウント・一時的な鍵で S3 へのアクセスを絞ります。
---

Pinion は、AWS の IAM と同じ考え方で「誰が・何に・何をしてよいか」を決めます。root の鍵はサーバーの管理だけに使い、アプリや CI には必要な権限だけを持つ鍵を渡します。こうしておくと、鍵が漏れたときの被害が小さくなり、鍵を止めるときも 1 つずつ止められます。このページでは、ユーザー、グループ、ポリシー、バケットポリシー、サービスアカウント、STS の一時的な鍵、OpenID Connect によるシングルサインオン、管理 API の使い方を説明します。ユーザー、グループ、ポリシー、サービスアカウントは、Console の[「ユーザーと権限」](/console/#ユーザーと権限)ページでも作ったり変えたりできます。

## アクセスの決まり方

リクエストが届くと、Pinion は署名から「誰か」を決め、その人のポリシーとバケットポリシーを見て、許可するかどうかを決めます。

| 種類 | 鍵の作り方 | 権限 |
|---|---|---|
| root | 起動時の環境変数、または自動生成 | すべて（ポリシーで制限されません） |
| ユーザー | `pinion admin user add` | 本人に付けたポリシーと、所属する有効なグループのポリシー |
| サービスアカウント | `pinion admin svcacct add` | 親のユーザーの権限。インラインポリシーでさらに絞れます |
| 一時的な鍵（STS） | `AssumeRole`・`AssumeRoleWithWebIdentity` | 呼び出したユーザー、または ID トークンが示すポリシー。期限付き |
| 匿名（署名なし） | なし | バケットポリシーで `Principal` が `"*"` の許可だけ |

判定の順番は次のとおりです。

1. root の鍵なら、すべて許可します。
2. ユーザーのポリシーとバケットポリシーのどちらかに、当てはまる `Deny`（明示的な拒否）があれば拒否します。
3. どちらかに当てはまる `Allow` があれば許可します。
4. どれにも当てはまらなければ拒否します（暗黙の拒否）。

拒否したときは、`AccessDenied` のエラーに理由を書いた `hint` を付けて返します。たとえば「`alice is not allowed to s3:PutObject on arn:aws:s3:::home/x; attach a policy that allows it`」のように、足りない権限名がわかります。

## root の認証情報

root の鍵は、起動時に次の順番で決まります。

1. 環境変数 `PINION_ROOT_USER` と `PINION_ROOT_PASSWORD`（MinIO と同じ `MINIO_ROOT_USER`・`MINIO_ROOT_PASSWORD`、古い `MINIO_ACCESS_KEY`・`MINIO_SECRET_KEY` も使えます）。
2. 設定ディレクトリの `credentials.json`（既定は `~/.pinion/credentials.json`。`PINION_CONFIG_DIR` で場所を変えられます）。
3. どちらもなければ、ユーザー名 `admin` とランダムなパスワードを作り、`credentials.json` に権限 0600 で保存します。

`--dev` で起動したときは、環境変数がなければ `pinionadmin` / `pinionadmin` を使います。

| 項目 | 条件 |
|---|---|
| root のユーザー名 | 3 文字以上 |
| root のパスワード | 8 文字以上 |
| 複数ノード | 全ノードで同じ値にします（ノード間の通信の署名と、IAM データの暗号化に使うため） |

> [!WARNING]
> root の鍵をアプリや CI に配らないでください。root はバケットポリシーの明示的な拒否も受けません。用途ごとにユーザーかサービスアカウントを作ります。

### root のパスワードを変える

IAM のデータは root のパスワードから作った鍵で暗号化しています。そのため、パスワードを変えるときは、一度だけ古いパスワードも渡して起動し、新しい鍵で暗号化し直します。

1. サーバーを止めます。複数ノードなら全ノードを止めます。
2. 新しいパスワードと、古いパスワードを設定して起動します。

   ```sh
   export PINION_ROOT_USER=admin
   export PINION_ROOT_PASSWORD='new-long-password'
   export PINION_ROOT_PASSWORD_OLD='old-long-password'   # MINIO_ROOT_PASSWORD_OLD も使えます
   pinion server /data
   ```

3. 起動できたら、`PINION_ROOT_PASSWORD_OLD` を設定から消します。次からは新しいパスワードだけで起動します。
4. alias や監視の設定に入っている root の鍵を、新しいものに変えます。

古いパスワードを渡さずに起動すると、サーバーは次のエラーで止まります。

```text
pinion: Error: load IAM data: IAM data cannot be decrypted with the current root password; start once with PINION_ROOT_PASSWORD_OLD set to the previous root password to re-encrypt it
```

> [!CAUTION]
> パスワードを変えると、発行済みの一時的な鍵（STS と Console のサインイン）はすべて使えなくなります。`PINION_ROOT_PASSWORD_OLD` を付けて起動すると、root のパスワードで暗号化して保存しているもの（IAM のデータ、レプリケーションの送り先の認証情報、AI エージェントの承認リクエスト）をすべて暗号化し直します。

## ユーザーを作る

ユーザーの名前は、そのままアクセスキーになります。シークレットキーを省くと自動で作り、一度だけ表示します。

1. ユーザーを作り、ポリシーを付けます。

   ```sh
   pinion admin user add local alice --policy readonly
   ```

   ```text
   Added user `alice` (policies: readonly).
   Secret key: acnLahRAvPtqihYGDLihmNZHZo8aDAk3aBjvtjhz   (shown once; store it now)
   ```

2. 表示されたシークレットキーを、パスワード管理ツールなどに保存します。あとから表示する方法はありません。
3. 一覧で確かめます。

   ```sh
   pinion admin user ls local
   ```

   ```text
   enabled   alice                    readonly
   ```

| コマンド | 内容 |
|---|---|
| `pinion admin user add ALIAS AK [SK] [--policy p1,p2]` | ユーザーを作ります。`SK` を省くと自動で作ります |
| `pinion admin user ls ALIAS` | 一覧を表示します（シークレットは表示しません） |
| `pinion admin user info ALIAS AK` | 1 人の状態とポリシーを表示します。本人は自分の情報を見られます |
| `pinion admin user set-policy ALIAS AK p1,p2` | 付けるポリシーを置き換えます |
| `pinion admin user disable ALIAS AK` / `enable` | 一時的に止める・戻す。止めたユーザーのサービスアカウントと一時的な鍵も使えなくなります |
| `pinion admin user rm ALIAS AK` | 削除します。グループからも外し、サービスアカウントも消します |

- アクセスキーは 3〜128 文字の英数字と `=,.@_+-` です。
- シークレットキーは 8〜256 文字です。
- 存在しないポリシーを付けようとするとエラーになります。

ユーザーのシークレットキーを変えるコマンドはありません。管理 API の `PATCH /users/{accessKey}` に `secretKey` を渡して変えます（[管理 API](#管理-api) を見てください）。

## グループでまとめる

同じ権限を持つ人が多いときは、グループにポリシーを付けます。ユーザーの権限は「本人のポリシー」と「所属する有効なグループのポリシー」を合わせたものです。

```sh
pinion admin group add local devs --members alice,bob --policy readwrite
pinion admin group set-members local devs alice,bob,carol   # メンバーを置き換える
pinion admin group set-policy local devs readwrite,diagnostics
pinion admin group disable local devs                       # グループの権限を一時的に外す
pinion admin group ls local
```

```text
enabled   devs                 members: alice,bob,carol  policies: readwrite,diagnostics
```

- メンバーに指定できるのは、作成済みのユーザーだけです。
- `disable` にしたグループのポリシーは、メンバーの権限から外れます。
- ポリシーは `pinion admin policy attach local NAME --group devs` でも付けられます。

## 組み込みポリシー

最初から 7 つのポリシーがあります。最初の 5 つは MinIO と同じ名前です。組み込みポリシーは変更も削除もできません。

| 名前 | 許可すること |
|---|---|
| `readwrite` | すべてのバケットへの、すべての S3 操作（`s3:*`） |
| `readonly` | 一覧と読み出し（`s3:ListAllMyBuckets`、`s3:ListBucket`、`s3:ListBucketVersions`、`s3:GetBucketLocation`、`s3:GetObject`、`s3:GetObjectVersion`、`s3:GetObjectTagging`） |
| `writeonly` | 書き込みだけ（`s3:PutObject`） |
| `consoleAdmin` | すべての S3 操作と、すべての管理操作（`admin:*`） |
| `diagnostics` | サーバー情報の参照（`admin:ServerInfo`）だけ |
| `agent-readonly` | AI エージェント向け。`s3:Get*` と `s3:List*` を許可し、`s3:Put*`・`s3:Delete*`・`s3:Abort*`・`s3:Restore*` を明示的に拒否します |
| `agent-sandbox` | AI エージェント向け。すべてを読めて、書き込みは各バケットの `agents/<ユーザー名>/` の下だけ。削除（`s3:Delete*`）は明示的に拒否します |

`pinion admin policy info local readonly` で中身の JSON を見られます。AI エージェントでの使い方は [AI エージェント](/ai-agents/) にあります。

## 独自のポリシーを書く

ポリシーは AWS と同じ形式の JSON です。例として、`home` バケットの中で「自分の名前のフォルダーだけ読み書きできる」ポリシーを作ります。

1. ポリシーのファイルを書きます。

   ```json
   {
     "Version": "2012-10-17",
     "Statement": [
       {
         "Effect": "Allow",
         "Action": ["s3:ListBucket"],
         "Resource": ["arn:aws:s3:::home"]
       },
       {
         "Effect": "Allow",
         "Action": ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"],
         "Resource": ["arn:aws:s3:::home/${aws:username}/*"]
       }
     ]
   }
   ```

2. 名前を付けて登録し、ユーザーに付けます。

   ```sh
   pinion admin policy create local home-rw ./home-rw.json
   pinion admin policy attach local home-rw --user bob
   ```

   ```text
   Created policy `home-rw`.
   Policy `home-rw` attached to user `bob`.
   ```

3. bob の鍵で試します。`home/bob/` の下には書けて、ほかの人のフォルダーには書けません。

   ```text
   `f.txt` -> `bob/home/bob/f.txt` (3B)
   pinion: AccessDenied: Access Denied.
     hint: bob is not allowed to s3:PutObject on arn:aws:s3:::home/alice/f.txt; attach a policy that allows it (e.g. `pinion admin policy attach`).
   ```

同じ名前で `create` すると、中身を置き換えます。付いているユーザーやグループがあるポリシーは削除できません（`PolicyInUse`）。先に `pinion admin policy detach` で外します。

### ポリシーの書き方

| 要素 | 内容 |
|---|---|
| `Version` | `"2012-10-17"` |
| `Statement` | 文の配列。1 つだけなら配列にしなくてもかまいません |
| `Effect` | `Allow` か `Deny` |
| `Action` / `NotAction` | 操作名（`s3:GetObject` など）。`*` と `?` のワイルドカードが使えます。大文字と小文字は区別しません |
| `Resource` / `NotResource` | 対象の ARN。バケットは `arn:aws:s3:::BUCKET`、オブジェクトは `arn:aws:s3:::BUCKET/KEY`、管理操作は `arn:pinion:admin:::*` |
| `Principal` / `NotPrincipal` | バケットポリシーでだけ使います（[バケットポリシー](#バケットポリシー)） |
| `Condition` | 条件。下の表を見てください |

`s3:ListBucket` はバケットの ARN（`arn:aws:s3:::home`）に、`s3:GetObject` などはオブジェクトの ARN（`arn:aws:s3:::home/*`）に対して判定します。両方が必要なときは、上の例のように文を分けます。

### 条件（Condition）

使える演算子は次のとおりです。`ForAnyValue:` と `ForAllValues:` の前置き、`IfExists` の後置きも使えます。

- 文字列：`StringEquals`、`StringNotEquals`、`StringEqualsIgnoreCase`、`StringNotEqualsIgnoreCase`、`StringLike`、`StringNotLike`
- 数値：`NumericEquals`、`NumericNotEquals`、`NumericLessThan`、`NumericLessThanEquals`、`NumericGreaterThan`、`NumericGreaterThanEquals`
- 日時（RFC 3339）：`DateEquals`、`DateNotEquals`、`DateLessThan`、`DateLessThanEquals`、`DateGreaterThan`、`DateGreaterThanEquals`
- そのほか：`IpAddress`、`NotIpAddress`、`Bool`、`Null`

条件キーは次のものが使えます。

| キー | 値 |
|---|---|
| `aws:SourceIp` | 接続元の IP アドレス（`IpAddress` で CIDR と比べます） |
| `aws:SecureTransport` | HTTPS なら `true` |
| `aws:CurrentTime` | 現在の時刻（UTC） |
| `aws:UserAgent`、`aws:Referer` | リクエストのヘッダー |
| `aws:username`、`aws:userid` | ユーザー名（サービスアカウントは親のユーザー名） |
| `s3:prefix`、`s3:delimiter`、`s3:max-keys` | 一覧のパラメーター |
| `s3:versionid` | 指定したバージョン ID |
| `s3:x-amz-server-side-encryption` など | リクエストヘッダー。`x-amz-server-side-encryption`、`-aws-kms-key-id`、`-customer-algorithm`、`x-amz-copy-source`、`x-amz-metadata-directive`、`x-amz-acl`、`x-amz-storage-class`、`x-amz-object-lock-mode`、`-retain-until-date`、`-legal-hold`、`-remaining-retention-days` |
| `s3:RequestObjectTag/<キー>`、`s3:RequestObjectTagKeys` | 書き込みで付けるタグ（`x-amz-tagging`） |
| `s3:ExistingObjectTag/<キー>` | 既存のオブジェクトに付いているタグ |

> [!NOTE]
> リバースプロキシを通すと、`aws:SourceIp` はプロキシの IP アドレスになります。Pinion は `X-Forwarded-For` を読みません。

### ポリシー変数

`Resource` と `NotResource`、文字列の条件（`StringEquals`、`StringLike` など `String...` の演算子）の値の中では、`${aws:username}` と `${aws:userid}` がリクエストしたユーザーの名前に置き換わります。サービスアカウントでは親のユーザー名、OpenID Connect の一時的な鍵ではセッション名（[OpenID Connect](#openid-connect-でシングルサインオンする)）になります。

たとえば次の文で、どのユーザーも `home` バケットの自分のフォルダーだけを一覧できるようにできます。

```json
{
  "Effect": "Allow",
  "Action": ["s3:ListBucket"],
  "Resource": ["arn:aws:s3:::home"],
  "Condition": {"StringLike": {"s3:prefix": ["${aws:username}/*"]}}
}
```

### 管理操作の権限

管理 API と管理コマンドは、`admin:` で始まる操作名で判定します。リソースは `arn:pinion:admin:::*` です。

| 操作名 | 使う場面 |
|---|---|
| `admin:ServerInfo` | `pinion admin info`、`pinion doctor` |
| `admin:ListUsers`、`admin:CreateUser`、`admin:GetUser`、`admin:UpdateUser`、`admin:DeleteUser` | ユーザーの管理 |
| `admin:ListGroups`、`admin:CreateGroup`、`admin:GetGroup`、`admin:UpdateGroup`、`admin:DeleteGroup` | グループの管理 |
| `admin:ListPolicies`、`admin:GetPolicy`、`admin:CreatePolicy`、`admin:DeletePolicy` | ポリシーの管理 |
| `admin:ListServiceAccounts`、`admin:CreateServiceAccount`、`admin:UpdateServiceAccount`、`admin:RemoveServiceAccount` | ほかの人のサービスアカウントの管理 |
| `admin:ConfigBackup`、`admin:ConfigRestore` | 設定のバックアップと復元 |
| `admin:Heal`、`admin:Chaos`、`admin:Cluster` | 修復・検査、障害の注入、クラスタの管理 |
| `admin:KMS`、`admin:Replication`、`admin:Lifecycle`、`admin:Notify`、`admin:Plugins` | 鍵の管理、レプリケーション、ライフサイクル、通知、プラグイン |
| `admin:Prometheus` | 署名付きリクエストでのメトリクスの取得 |
| `admin:Topology` | トポロジー（このサーバー、レプリケーションでつながっているサーバー、保護の点検）の取得 |
| `admin:ApproveAgentAction` | AI エージェントの書き込みの承認 |

例として、監視の担当者にサーバー情報とメトリクスだけを許すポリシーは次のようになります。

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {"Effect": "Allow", "Action": ["admin:ServerInfo", "admin:Prometheus"], "Resource": ["arn:pinion:admin:::*"]}
  ]
}
```

## バケットポリシー

バケットポリシーは、バケットに直接付けるポリシーです。署名のないリクエスト（匿名）に権限を与えられるのは、バケットポリシーだけです。

- すべての文に `Principal` が必要です。`"*"` は全員（匿名を含む）、`{"AWS": ["alice"]}` は特定のユーザーです。`arn:aws:iam::...:user/alice` の形でもかまいません。
- `Resource` には、そのバケット自身とその中のオブジェクトだけを書けます。違反すると `MalformedPolicy` になります。
- 設定は S3 の `PutBucketPolicy`（`aws s3api put-bucket-policy` など）、`pinion apply`、Console のセットアップウィザード（「静的配信」）で行えます。

### 匿名での公開読み出し

`www` バケットのオブジェクトを、誰でもダウンロードできるようにします。一番簡単なのは `pinion.yaml` に書く方法です。

1. `pinion.yaml` を書きます。

   ```yaml
   version: 1
   buckets:
     - name: www
       policy: public-read      # すべてのオブジェクトを公開する
       # publicRead: [assets/]  # 一部の prefix だけ公開するときはこちら
   ```

2. 適用します。

   ```sh
   pinion apply -f pinion.yaml local
   ```

3. 署名なしで取得できることを確かめます。

   ```sh
   curl -I http://127.0.0.1:9000/www/index.html     # 200 OK
   curl http://127.0.0.1:9000/www/                  # 一覧は 403 AccessDenied
   ```

`public-read` が許すのは `s3:GetObject` だけです。一覧（`s3:ListBucket`）は公開しません。S3 の API で直接設定するときは、次の JSON を `PutBucketPolicy` で送ります。

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {"Effect": "Allow", "Principal": "*", "Action": ["s3:GetObject"], "Resource": ["arn:aws:s3:::www/*"]}
  ]
}
```

`GetBucketPolicyStatus` は、条件のない `Principal: "*"` の許可があると `IsPublic: true` を返します。

### 明示的な拒否

`Deny` は、ほかのどの `Allow` よりも優先します。たとえば、`secure` バケットへの HTTP（暗号化なし）でのアクセスをすべて拒否するには、次のバケットポリシーを付けます。

```yaml
version: 1
buckets:
  - name: secure
    policy:
      Version: "2012-10-17"
      Statement:
        - Sid: DenyPlainHTTP
          Effect: Deny
          Principal: "*"
          Action: ["s3:*"]
          Resource: ["arn:aws:s3:::secure", "arn:aws:s3:::secure/*"]
          Condition:
            Bool:
              aws:SecureTransport: "false"
```

`readwrite` を持つユーザーでも、HTTP では拒否されます。

```text
pinion: AccessDenied: Access Denied.
  hint: alice is explicitly denied s3:ListBucket on arn:aws:s3:::secure by a policy.
```

> [!NOTE]
> root の鍵には、バケットポリシーの `Deny` も効きません。root を使わない運用にしてから拒否のルールを作ってください。

## サービスアカウント

サービスアカウントは、ユーザー（または root）に従属する別の鍵です。アプリや CI ごとに作り、要らなくなったら消します。

- 権限は親のユーザーと同じです。インラインポリシーを付けると、親の権限とインラインポリシーの両方が許すことだけができます。
- 親のユーザーを無効にしたり削除したりすると、サービスアカウントも使えなくなります。
- ユーザーは、管理の権限がなくても自分のサービスアカウントを作り・一覧し・消せます。

1. 範囲を絞るインラインポリシーを書きます（例：`home/bob/` の読み出しだけ）。

   ```json
   {"Version": "2012-10-17", "Statement": [{"Effect": "Allow", "Action": ["s3:GetObject"], "Resource": ["arn:aws:s3:::home/bob/*"]}]}
   ```

2. 24 時間で切れる鍵を作ります。

   ```sh
   pinion admin svcacct add local --parent bob --name ci-reader --policy ./ro-home.json --expiry 24h
   ```

   ```text
   enabled   QyinWbLeccfBXze5xVUS   parent: bob  name: ci-reader  expires: 2026-12-01T04:54:33+09:00
   Access key: QyinWbLeccfBXze5xVUS
   Secret key: EbVEnTf95tOkWC7tRVG86khoHwP56k4ZrrAyV0mw   (shown once; store it now)
   ```

| フラグ | 既定 | 意味 |
|---|---|---|
| `--parent USER` | 呼び出した人（root なら root） | 親のユーザー |
| `--name N` | なし | 見分けるための名前 |
| `--description TEXT` | なし | 説明 |
| `--policy FILE` | なし | インラインポリシーの JSON ファイル |
| `--expiry DURATION` | 期限なし | 有効期間。Go の期間の書き方（`24h`、`168h`、`90m`）。`7d` のような日数は使えません |

そのほかのコマンドは `pinion admin svcacct ls ALIAS [--parent USER]`、`info ALIAS AK`、`disable ALIAS AK`、`enable ALIAS AK`、`rm ALIAS AK` です。期限が過ぎた鍵は自動で使えなくなります。

## 一時的な認証情報（STS）

Pinion は S3 と同じポートで、STS の `AssumeRole` と `AssumeRoleWithWebIdentity` に答えます（`POST /`、AWS と同じ形式）。返す鍵は期限付きで、`X-Amz-Security-Token`（SDK の `session_token`）と一緒に使います。AWS SDK や minio-go がそのまま使えます。

| パラメーター | 既定 | 内容 |
|---|---|---|
| `DurationSeconds` | 3600（1 時間） | 900（15 分）〜43200（12 時間） |
| `Policy` | なし | セッションポリシー（16 KiB まで）。さらに権限を絞ります |
| `RoleSessionName` | ユーザー名 | セッションの名前 |
| `RoleArn` | 不要 | Pinion は使いません。SDK が必須とする場合は任意の値を渡します |

一時的な鍵はサーバーに状態を持ちません。root の鍵から作った鍵で封をしたトークンなので、クラスタのどのノードでも使えます。root のパスワードを変えると、すべて失効します。

### AssumeRole

IAM ユーザー（またはサービスアカウント）の長期の鍵で署名して呼ぶと、その人の権限を持つ一時的な鍵が返ります。一時的な鍵で `AssumeRole` を呼ぶことはできません。元のユーザーを無効にすると、発行済みの一時的な鍵も使えなくなります。

```python
import boto3, json

sts = boto3.client("sts", endpoint_url="http://127.0.0.1:9000",
                   aws_access_key_id="alice", aws_secret_access_key="ALICE_SECRET",
                   region_name="us-east-1")
r = sts.assume_role(
    RoleArn="arn:aws:iam::000000000000:role/pinion",   # 使われません
    RoleSessionName="nightly",
    DurationSeconds=900,
    Policy=json.dumps({"Version": "2012-10-17", "Statement": [
        {"Effect": "Allow", "Action": ["s3:GetObject"], "Resource": ["arn:aws:s3:::www/*"]}]}),
)
c = r["Credentials"]
print(c["AccessKeyId"], c["Expiration"], r["AssumedRoleUser"]["Arn"])

s3 = boto3.client("s3", endpoint_url="http://127.0.0.1:9000",
                  aws_access_key_id=c["AccessKeyId"], aws_secret_access_key=c["SecretAccessKey"],
                  aws_session_token=c["SessionToken"], region_name="us-east-1")
```

```text
PTSHFLRO2WFFHROK55NN 2026-11-29 20:10:12+00:00 arn:pinion:sts:::assumed-role/alice/nightly
```

一時的な鍵のアクセスキーは `PTS` で始まります。aws CLI なら `aws sts assume-role --endpoint-url http://127.0.0.1:9000 --role-arn arn:aws:iam::000000000000:role/pinion --role-session-name nightly` で同じことができます。

### AssumeRoleWithWebIdentity

OpenID プロバイダーが発行した ID トークンを渡すと、トークンが示すポリシーの一時的な鍵が返ります。署名は不要です。先に [OpenID Connect](#openid-connect-でシングルサインオンする) の設定が必要です。

```sh
aws sts assume-role-with-web-identity --endpoint-url https://s3.example.com \
  --role-arn arn:aws:iam::000000000000:role/pinion \
  --role-session-name ci \
  --web-identity-token "$ID_TOKEN"
```

- 受け付ける署名方式は RS256/384/512、PS256/384/512、ES256/384/512、EdDSA です。`none` と `HS*` は拒否します。
- `iss` はプロバイダーの issuer、`aud`（または `azp`）は `PINION_IDENTITY_OPENID_CLIENT_ID` と一致する必要があります。`exp` と `nbf` も確かめます。
- 与えるポリシーは、claim（既定は `policy`）に書かれた名前のうち、Pinion に存在するものです。1 つもなければ `AccessDenied` になります。
- セッション名と `${aws:username}` は、`RoleSessionName`、なければ `PINION_IDENTITY_OPENID_USERNAME_CLAIM` の claim、なければ `preferred_username`、`email`、`sub` の順に決まります。

## OpenID Connect でシングルサインオンする

Keycloak、Entra ID、Google、Okta などの OpenID プロバイダーをつなぐと、Console に「シングルサインオン（OpenID）でサインイン」のボタンが出て、`AssumeRoleWithWebIdentity` も使えるようになります。ユーザーを Pinion に登録する必要はありません。

1. プロバイダーにクライアント（アプリ）を登録します。リダイレクト URI は `https://<Console のホスト>:9001/api/oidc/callback` です。
2. ID トークンに、Pinion のポリシー名を入れる claim を足します。名前は既定で `policy` です。値は文字列の配列か、カンマ区切りの文字列にします。claim はトークンの最上位に置きます（入れ子の claim は読めません）。全員に同じポリシーを与えるなら、この手順の代わりに `PINION_IDENTITY_OPENID_ROLE_POLICY` を使います。
3. 環境変数を設定して起動します。

   ```sh
   export PINION_IDENTITY_OPENID_CONFIG_URL=https://idp.example.com/realms/main/.well-known/openid-configuration
   export PINION_IDENTITY_OPENID_CLIENT_ID=pinion
   export PINION_IDENTITY_OPENID_CLIENT_SECRET='client-secret'
   pinion server /data --certs-dir /etc/pinion/certs
   ```

4. Console を開き、「シングルサインオン（OpenID）でサインイン」を押します。プロバイダーでサインインすると Console に戻ります。

| 環境変数 | 既定 | 意味 |
|---|---|---|
| `PINION_IDENTITY_OPENID_CONFIG_URL` | なし | プロバイダーの discovery URL（`.../.well-known/openid-configuration`）。設定すると OpenID Connect が有効になります |
| `PINION_IDENTITY_OPENID_CLIENT_ID` | なし | クライアント ID。トークンの `aud` か `azp` に含まれている必要があります |
| `PINION_IDENTITY_OPENID_CLIENT_SECRET` | なし | Console が認可コードを交換するときのシークレット。公開クライアントなら省けます（PKCE は常に使います） |
| `PINION_IDENTITY_OPENID_CLAIM_NAME` | `policy` | ポリシー名が入っている claim |
| `PINION_IDENTITY_OPENID_ROLE_POLICY` | なし | claim を読まずに、すべての正しいトークンに与えるポリシー（カンマ区切り） |
| `PINION_IDENTITY_OPENID_SCOPES` | `openid,profile,email` | Console が要求するスコープ |
| `PINION_IDENTITY_OPENID_REDIRECT_URI` | リクエストから組み立てた `<Console の URL>/api/oidc/callback` | プロバイダーに登録するコールバックの URL を固定します |
| `PINION_IDENTITY_OPENID_USERNAME_CLAIM` | `preferred_username`、`email`、`sub` の順 | セッション名と `${aws:username}` に使う claim |

`PINION_IDENTITY_OPENID_USERNAME_CLAIM` 以外は、`MINIO_IDENTITY_OPENID_*` の名前でも同じ意味で使えます。

- Console のサインインは、認可コードフローに PKCE・state・nonce を付けて行います。ブラウザーに鍵は渡しません。
- Console のセッションは 12 時間で切れます。ポリシーが `admin:ListUsers` を許す人には、ユーザー管理の画面も出ます。
- プロバイダーが応答しないときは `IDPCommunicationError`、トークンが正しくないときは `InvalidIdentityToken` を返します。

> [!TIP]
> リバースプロキシで TLS を終端していると、Pinion が組み立てるリダイレクト URI が `http://` になることがあります。その場合は `PINION_IDENTITY_OPENID_REDIRECT_URI` に、プロバイダーに登録したものと同じ URL を設定してください。

## IAM データの保存と暗号化

- ユーザー、グループ、ポリシー、サービスアカウントは、データディレクトリの `.pinion.sys/config/iam.json` に保存します。複数ドライブの構成では、すべてのドライブに同じものを置き、読めるうちで一番新しいものを使います。
- ファイルは、root のパスワードから HKDF-SHA256 で作った鍵を使い、AES-256-GCM で暗号化しています。root のパスワードがないと読めません。
- 複数ノードの構成では、クラスタのメタデータ（Raft）で全ノードに複製します。2 つのノードで同時に変更すると、片方は `409` で失敗します。やり直してください。詳しくは [分散構成](/distributed/) を見てください。

## 設定をバックアップする

`pinion admin backup-config` は、IAM のデータ（シークレットキーを含む）と、全バケットの設定（バージョニング、ライフサイクル、ポリシー、CORS など）を、パスフレーズで暗号化した 1 つの JSON ファイルに書き出します。オブジェクトのデータは含みません。

```sh
export BACKUP_PASS='a passphrase of 12+ characters'
pinion admin backup-config local --out pinion-config.json --passphrase-env BACKUP_PASS
```

```text
Wrote an encrypted configuration backup (IAM and bucket settings) to pinion-config.json.
```

- パスフレーズは 12 文字以上で、コマンドラインではなく環境変数から渡します（`--passphrase-env` に変数の名前を書きます）。
- 暗号化は PBKDF2-SHA256（600,000 回）で鍵を作り、AES-256-GCM で行います。
- 戻すときは `pinion admin restore-config local pinion-config.json --passphrase-env BACKUP_PASS` です。IAM のデータは丸ごと置き換え、ないバケットは作り、バケットの設定を上書きします。

> [!WARNING]
> バックアップには全ユーザーのシークレットキーが入っています。ファイルとパスフレーズは別々の場所に保管してください。

## 管理 API

CLI と Console は、`/pinion/admin/v1` の管理 API を使っています。自分のツールから直接呼ぶこともできます。

- S3 と同じポートで、S3 と同じ AWS Signature Version 4（サービス名 `s3`）で認証します。
- 権限は [管理操作の権限](#管理操作の権限) の `admin:*` で判定します。
- 本文とエラーは JSON です。エラーは `{"error":{"code","message","hint"}}` の形です。
- 仕様（OpenAPI 3.1）は [docs/api/admin-v1.json](https://github.com/paps-jp/pinion/blob/main/docs/api/admin-v1.json) にあります。動いているサーバーからも `GET /pinion/admin/v1/openapi.json` で取れます。

curl の `--aws-sigv4` で呼ぶ例です。

```sh
# ユーザーの一覧
curl --aws-sigv4 "aws:amz:us-east-1:s3" --user "admin:$ROOT_PASSWORD" \
  http://127.0.0.1:9000/pinion/admin/v1/users

# ユーザーのシークレットキーを変える
curl --aws-sigv4 "aws:amz:us-east-1:s3" --user "admin:$ROOT_PASSWORD" \
  -X PATCH -H "Content-Type: application/json" -d '{"secretKey":"new-secret-key"}' \
  http://127.0.0.1:9000/pinion/admin/v1/users/alice
```

| パス | 内容 |
|---|---|
| `GET /info` | サーバー情報（`pinion admin info`） |
| `/users`、`/users/{accessKey}` | ユーザーの一覧・作成・参照・変更（状態、シークレット、ポリシー）・削除 |
| `/groups`、`/groups/{name}` | グループの一覧・作成・参照・変更・削除 |
| `/policies`、`/policies/{name}` | ポリシーの一覧・参照・作成と置き換え（`PUT`）・削除 |
| `/service-accounts`、`/service-accounts/{accessKey}` | サービスアカウントの一覧・作成・参照・有効化と無効化・削除 |
| `GET /config/backup`、`POST /config/restore` | 設定のバックアップと復元（パスフレーズは `X-Pinion-Passphrase` ヘッダー） |
| `/heal`、`/verify`、`/chaos`、`/cluster` | 修復・検査、障害の注入、クラスタ（[分散構成](/distributed/)） |
| `/kms`、`/replication`、`/notify`、`/lifecycle/run`、`/plugins`、`/approvals`、`/search` | 鍵の管理、レプリケーション、通知、ライフサイクル、プラグイン、承認、検索 |

## 設定ファイルで管理する

ポリシー、ユーザー、グループ、バケットの設定は、`pinion.yaml` に書いて `pinion diff` と `pinion apply` で管理することもできます。何度実行しても結果は同じで、ファイルに書いていないものは消しません。書き方は [本番での運用](/operations/) の「宣言的な設定」を見てください。

## トラブルシューティング

| 症状 | 原因と対処 |
|---|---|
| `AccessDenied` で hint が「is not allowed to ...」 | どのポリシーも許可していません。hint の操作名とリソースを許すポリシーを付けます |
| `AccessDenied` で hint が「is explicitly denied ...」 | どこかの `Deny` に当てはまっています。ユーザーのポリシー、グループのポリシー、バケットポリシーを確かめます |
| 匿名のリクエストが `AccessDenied` | バケットポリシーで `Principal: "*"` に許可していません。一覧（`s3:ListBucket`）は `public-read` でも許可しません |
| `PolicyInUse` | ポリシーがユーザーかグループに付いています。`pinion admin policy detach` で外してから削除します |
| `BuiltinPolicy` | 組み込みポリシーは変えられません。別の名前で作ります |
| 起動時に `IAM data cannot be decrypted` | root のパスワードを変えました。`PINION_ROOT_PASSWORD_OLD` を付けて一度起動します |
| `--expiry` が `unknown unit "d"` | 日数は使えません。`168h` のように時間で書きます |
| STS が `InvalidIdentityToken` | `PINION_IDENTITY_OPENID_CONFIG_URL` と `PINION_IDENTITY_OPENID_CLIENT_ID`、トークンの期限を確かめます |
| STS が「The token grants no existing policy」 | claim に Pinion のポリシー名がありません。claim を足すか `PINION_IDENTITY_OPENID_ROLE_POLICY` を設定します |

## 関連

- [Web Console](/console/)：ユーザーの追加とシングルサインオン
- [本番での運用](/operations/)：TLS、メトリクス、宣言的な設定
- [分散構成](/distributed/)：複数ノードでの IAM の複製
- [AI エージェント](/ai-agents/)：`agent-readonly` と `agent-sandbox`、書き込みの承認
- [レプリケーション](/replication/)
- [CLI リファレンス](/reference/cli/)、[環境変数](/reference/environment/)、[エラーコード](/reference/errors/)
