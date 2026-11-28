# MinIO から Pinion への移行ガイド

Pinion は MinIO のディスク上のデータ形式（`xl.meta`）を直接は読みません。データは **S3 API 経由でコピー** して引き継ぎます。そのための専用コマンドが `pinion migrate` です。移行元は MinIO に限らず、S3 互換のサーバーならどれでも使えます。

## 1. 何が引き継げるか

| 項目 | 結果 | 補足 |
|---|---|---|
| バケット | ○ | 移行先に同じ名前で作成します |
| オブジェクト（最新版） | ○ | 1件ずつ、コピー元とコピー先の中身が一致することを確認します（後述） |
| Content-Type、`x-amz-meta-*` | ○ | |
| Cache-Control、Content-Disposition、Content-Encoding、Content-Language、Expires | ○ | gzip で保存されたオブジェクトも、展開せずにそのままコピーします |
| オブジェクトのタグ | ○ | |
| root の認証情報 | ○ | Pinion を同じ `MINIO_ROOT_USER` / `MINIO_ROOT_PASSWORD` で起動します |
| 接続先 URL、ポート、ヘルスチェック URL | ○ | 同じ書き方のまま使えます |
| 最終更新日時（Last-Modified） | × | コピーした時刻になります（S3 の仕様上、変更できません） |
| マルチパートで上げたオブジェクトの ETag | △ | 中身は同じですが、分割サイズが変わるため ETag の値が変わることがあります |
| 古いバージョン、削除マーカー | ○ | `--versions all` を付けると、古い順に再現します。バージョン ID は新しく振り直されますが、順番と中身はそのまま引き継がれます。付けない場合は最新版だけが移ります |
| IAM ユーザー、グループ、ポリシー、サービスアカウント | △ | 自動では移りません（MinIO の管理 API は使いません）。Pinion 側で `pinion admin user add`・`pinion admin policy add` か、`pinion apply -f pinion.yaml` で作り直します。アクセスキーとシークレットキーは MinIO と同じ値を指定できるので、アプリの設定は変えずに済みます。組み込みポリシー（`readwrite`、`readonly`、`writeonly`、`consoleAdmin`、`diagnostics`）は同じ名前です |
| バケットポリシー、ライフサイクル、CORS、通知の設定 | △ | 自動では移りません。`migrate plan` でバケットごとに警告します。Pinion も同じ S3 API に対応しているので、`pinion apply` か S3 API（`aws s3api put-bucket-policy` など）で設定し直します。Webhook の通知先は `MINIO_NOTIFY_WEBHOOK_*` をそのまま使えます |
| Object Lock（バケットの既定の保持期間） | ○ | `pinion mb --lock governance:30d` か `pinion apply` の `lock:` で同じ設定を作ってから移します。オブジェクトごとの保持期限とリーガルホールドは移しません |
| SSE（バケットの既定の暗号化） | ○ | `MINIO_KMS_SECRET_KEY` はそのまま使えます。`pinion encrypt set` で既定を設定してから移すと、移したオブジェクトも暗号化されます（MinIO で暗号化したデータは S3 API 経由で平文として読み出して移します） |
| バケットのレプリケーション | ○ | 一方向・非同期のレプリケーションに対応しています。`pinion replicate add` で設定し直します（MinIO のサイトレプリケーションと双方向レプリケーションは P3 の予定です） |
| OpenID Connect（SSO）と STS | ○ | `MINIO_IDENTITY_OPENID_CONFIG_URL`・`CLIENT_ID`・`CLIENT_SECRET`・`CLAIM_NAME`・`ROLE_POLICY`・`REDIRECT_URI` をそのまま使えます。`AssumeRole` と `AssumeRoleWithWebIdentity` に対応しています（LDAP と `AssumeRoleWithClientGrants` は未対応）。発行済みの一時的な鍵は移りません |
| Web Console | ○ | 同じ `:9001`（`--console-address`）で Pinion の Console が開きます。画面は MinIO と異なります |
| 暗号化されたオブジェクト | △ | SSE-S3 / SSE-KMS は復号した状態でコピーされます。SSE-C は鍵がないと読めないため失敗します |

## 2. 手順

```sh
# 0) 接続先の別名を登録する（mc の MC_HOST_* 環境変数もそのまま使える）
pinion alias set minio http://old-minio:9000 ACCESS_KEY SECRET_KEY
pinion server /data &               # 移行先。起動すると別名 "local" が自動で登録される

# 1) 事前診断：何が移せて、何が失われるかを確認する
pinion migrate plan minio local

# 2) 初回のコピー（MinIO は動かしたままでよい。途中で止まっても再実行で続きから）
pinion migrate run minio local --workers 8            # バージョン履歴も移すなら --versions all

# 3) 切り替え：MinIO への書き込みを止めて、差分だけをコピーする
pinion migrate sync minio local --remove

# 4) アプリの接続先を Pinion に切り替える
```

- どのコマンドも `--dry-run` で、実際には何も変更せずに事前確認できます。
- `--output json` を付けると、1件ごとに JSON で出力します。CI や AI エージェントから扱いやすくなります。
- `ALIAS/BUCKET` の形で指定すると、1つのバケットだけを移行できます。複数を指定する場合は `--buckets a,b` を使います。

## 3. コピーした中身が正しいことの確認方法

`migrate run` と `migrate sync` は、オブジェクトを1件コピーするたびに次を確認します。
1. コピー元から読み出したバイト数が、Content-Length と一致すること。
2. 通常のアップロードで作られた（マルチパートでない）、暗号化されていないオブジェクトは、読み出したバイト列の MD5 が、コピー元の ETag と一致すること。
3. コピー元から読み出したバイト列の CRC64NVME が、Pinion が保存した後に計算した CRC64NVME と一致すること（末端から末端までの照合）。

一致しなかった場合は失敗として扱い、自動で最大3回まで再試行します。

## 4. 再実行したときのスキップ判定

移行先にすでにあるオブジェクトのうち、次の両方を満たすものはコピーせずにスキップします。
- サイズが同じであること
- ETag が同じ、または移行先のほうが更新日時が新しいこと

そのため、途中で止まっても同じコマンドを再実行すれば、続きからコピーできます。

## 5. `mc mirror` を使う場合

Pinion は minio-go（`mc` が内部で使うライブラリ）でテスト済みです。そのため `mc mirror minio/bucket local/bucket` でもコピーはできるはずです。ただし `pinion migrate` と違い、移行前の診断と、コピー後の中身の照合はありません。

## 6. 検証状況

- Pinion 同士の移行：自動テスト済み（`internal/migrate/migrate_test.go`）。
- **実際の MinIO からの移行：検証済み（2026-11-28、社内の MinIO・1台構成。応答の Server ヘッダーは `MinIO`）**
  - 移行前の診断（`plan`）で、次を正しく検出しました。
    - バケットポリシー
    - ライフサイクル
    - バージョニングが有効なこと（古いバージョン 3、削除マーカー 1）
    - マルチパートで上げたオブジェクト（1件）
    - タグ付きのオブジェクト
  - `run` で5件・17MB をコピーし、5件とも、コピー元から読んだ中身と Pinion に保存された中身の一致を確認しました。対象は次のとおりです。
    - マルチパートで上げた 17MB のオブジェクト
    - 日本語とスペースを含むキー
    - 空のオブジェクト
    - バージョニングが有効なバケットの最新版
  - Content-Type、`x-amz-meta-*`、Cache-Control、タグも、そのまま引き継がれました。
  - 2回目の `run` はすべてスキップされ、`sync --remove` では更新1件と削除1件が反映されました。
  - `mc mirror` での移行は未検証です（`mc` を用意できなかったため）。
- 検証テストは `internal/migrate/minio_e2e_test.go` にあります。移行元の MinIO に、ランダムな名前のバケットを2つだけ作り、最後に削除します。次のどちらかの方法で実行します。

```sh
pinion alias set minio http://<minio>:9000 ACCESS_KEY SECRET_KEY   # 鍵をコマンドに直接書かずに済む
PINION_E2E_MINIO_ALIAS=minio go test -tags e2e -run MinIO -v ./internal/migrate/
```

または、環境変数で接続先と鍵を直接渡す場合：

```sh
PINION_E2E_MINIO_URL=http://127.0.0.1:9000 PINION_E2E_MINIO_USER=... PINION_E2E_MINIO_PASSWORD=... \
  go test -tags e2e -run MinIO -v ./internal/migrate/
```
