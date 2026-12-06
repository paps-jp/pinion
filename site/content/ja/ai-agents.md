---
title: AI エージェント
description: MCP サーバーとして AI エージェントに Pinion を安全に使わせる方法（読み取り専用の既定、人の承認が必要な書き込み、専用のポリシー、メタデータ検索）を説明します。
---

Pinion には、AI エージェントが使う MCP（Model Context Protocol：AI がツールを呼び出すための標準の取り決め）のサーバーが入っています。エージェントは、バケットの一覧、オブジェクトの検索、テキストの読み取り、ダウンロード用の URL の発行などを、ツールとして呼び出せます。**既定は読み取り専用**です。書き込みを許しても、エージェントの書き込みは**人が承認するまで実行されません**。このページでは、エージェント専用の鍵の作り方、MCP クライアントの設定、書き込みの承認、メタデータ検索の書き方を説明します。

## エージェント専用の鍵を作る

エージェントには root の鍵を渡さず、専用のユーザーを作ります。AI エージェント向けに、2 つの組み込みポリシーを用意しています。

| ポリシー | できること |
|---|---|
| `agent-readonly` | すべてのバケットを読めます。書き込み・削除はできません |
| `agent-sandbox` | すべてのバケットを読めます。書き込めるのは、どのバケットでも `agents/<ユーザー名>/` の下だけです。削除はできません |

1. ユーザーを作ります。シークレットは自動で作られ、一度だけ表示されます。

   ```sh
   pinion admin user add local agent --policy agent-readonly
   pinion admin user add local builder --policy agent-sandbox
   ```

   ```text
   Added user `builder` (policies: agent-sandbox).
   ```

2. 必要なら、期限付きの鍵（サービスアカウント）を作ります。期限が来ると使えなくなります。

   ```sh
   pinion admin svcacct add local --parent builder --expiry 8h
   ```

3. エージェントを動かすマシンで、その鍵の別名を登録します。

   ```sh
   pinion alias set agent http://127.0.0.1:9000 builder SECRET_KEY
   ```

> [!TIP]
> 誤操作に備えて、エージェントが触るバケットではゴミ箱を有効にしておきます（`pinion trash enable local/BUCKET --days 7d`）。消したり上書きしたりしても、`pinion restore local/BUCKET --ago 1h` で戻せます。詳しくは[データを守る](/data-protection/)を見てください。

## MCP サーバーを使う（標準入出力）

`pinion mcp ALIAS` は、標準入出力で MCP を話すサーバーです。AI クライアントが子プロセスとして起動します。指定した別名の鍵で、その鍵の権限の範囲だけを操作します。

### Claude Desktop

`claude_desktop_config.json` に次のように書きます。

```json
{
  "mcpServers": {
    "pinion": {
      "command": "/usr/local/bin/pinion",
      "args": ["mcp", "agent"]
    }
  }
}
```

デスクトップのアプリは、シェルの PATH を引き継がないことがあります。`command` には `pinion` の絶対パスを書くと確実です。別名を設定ファイルに置かずに、環境変数で渡すこともできます。

```json
{
  "mcpServers": {
    "pinion": {
      "command": "/usr/local/bin/pinion",
      "args": ["mcp", "agent"],
      "env": { "MC_HOST_agent": "http://builder:SECRET_KEY@127.0.0.1:9000" }
    }
  }
}
```

### Claude Code

```sh
claude mcp add pinion -- pinion mcp agent
```

プロジェクトで共有するときは、`.mcp.json` に同じ形で書きます。

```json
{
  "mcpServers": {
    "pinion": { "command": "pinion", "args": ["mcp", "agent"] }
  }
}
```

### ほかの MCP クライアント

標準入出力の MCP サーバーを登録できるクライアントなら、どれでも使えます。起動するコマンドは `pinion mcp ALIAS` で、フラグは次のとおりです。

| フラグ | 既定値 | 意味 |
|---|---|---|
| `--allow-write` | オフ | 書き込みのツールを公開します。呼び出しは承認待ちになります |
| `--no-approval` | オフ | `--allow-write` と一緒に使い、承認を省いてすぐに実行します。dev モードのサーバー（`pinion server --dev`、`pinion dev`）でだけ使えます |
| `--session ID` | `PINION_AGENT_SESSION` の値 | エージェントのセッションを表す名前。承認の依頼と監査ログに残ります |

対応する MCP のプロトコルの版は `2025-11-25`、`2025-06-18`、`2025-03-26`、`2024-11-05` です。

## ツール

### 読み取りのツール（いつでも使えます）

| ツール | すること |
|---|---|
| `list_buckets` | バケットの一覧 |
| `list_objects` | オブジェクトと共通のプレフィックスの一覧。`delimiter` の既定は `/`（フォルダーのように見る）、`""` で平らな一覧。`max` の既定は 100、上限 1000 |
| `search_objects` | キー・サイズ・更新日時・Content-Type・ユーザーメタデータ・タグで検索します（下の「メタデータ検索」）。中身の検索が有効なバケットでは `text:語` で中身も探せます（束の中で当たった文書は物の下に並びます。`perObject`、`perGroup`）。`limit` の既定は 50、上限 1000。続きは `after` で取ります |
| `count_documents` | 中身の検索が有効なバケットの文書の数を数えます（束は 1 行 1 文書、それ以外は 1 物 1 文書）。`text:` の語・期間で絞り、日（時間帯を指定）とまとまりごとに分けられます。バケット全体の `s3:GetObject` が要ります（一部に Deny があると数えられません） |
| `stat_object` | サイズ、ETag、Content-Type、メタデータ、タグの数 |
| `get_object_text` | UTF-8 のテキストを読みます。`maxBytes` の既定は 64 KiB、上限 1 MiB。バイナリは読まず、`presign_get` を使うよう返します |
| `list_versions` | バージョンと削除マーカーの一覧（最大 1000 件） |
| `presign_get` | 期限付きのダウンロード URL。既定は 1 時間、最長 7 日。URL を知っている人は誰でも、期限までダウンロードできます |
| `server_status` | バージョン、保護レベル、バケット（`admin:ServerInfo` の権限が必要） |
| `doctor` | 接続・時刻・TLS・認証・保護レベルの診断と対処のヒント（標準入出力のときだけ） |

### 書き込みのツール（`--allow-write` のときだけ）

| ツール | すること |
|---|---|
| `put_object_text` | UTF-8 のテキストのオブジェクトを作るか上書きします（最大 1 MiB） |
| `delete_object` | オブジェクトを削除します。ゴミ箱やバージョニングが有効なら戻せます |
| `copy_object` | サーバーの中でオブジェクトをコピーします |
| `set_object_tags` | オブジェクトのタグを置き換えます（最大 10 個） |
| `create_bucket` | バケットを作ります |
| `approval_status` | 承認の依頼の状態と、実行した結果を見ます |

## 書き込みを承認する

`--allow-write` を付けても、書き込みのツールはすぐには実行されません。

1. エージェントがツールを呼ぶと、サーバーは**エージェントの権限で**内容を確かめ、何が起きるかの計画を記録して、承認 ID を返します。引数が誤っていれば、何も記録せずにエラーを返します。
2. 人が依頼を確かめて、承認するか却下します。
3. 承認すると、サーバーが**エージェント自身の鍵で**実行します。エージェントの IAM ポリシーはそのまま効くので、承認しても、ポリシーで許されていない操作はできません。

### 流れの例

1. エージェントの側で、書き込みを許して起動します。

   ```sh
   pinion mcp agent --allow-write --session ticket-123
   ```

   エージェントが `put_object_text` を呼ぶと、次の結果が返ります。

   ```text
   Approval required (apr-fkwm4w5zznfikcfo, expires 2026-11-29T20:53:32Z): Write 7 bytes of text to artifacts/agents/builder/notes.md.
   Ask a person to approve it, for example with `pinion mcp approve ALIAS apr-fkwm4w5zznfikcfo`, then call approval_status with this ID. Do not retry the call.
   ```

2. 人の側で、承認待ちの一覧を見ます。`--status pending` で承認待ちだけに絞れます。

   ```sh
   pinion mcp approvals local
   ```

   ```text
   ID                    STATUS   REQUESTER  CREATED              SUMMARY
   apr-fkwm4w5zznfikcfo  pending  builder    2026-11-30 04:53:32  Write 7 bytes of text to artifacts/agents/builder/notes.md.
   ```

3. 承認します。その場で実行し、結果を表示します。却下するときは `pinion mcp reject` です。ID は複数並べられます。

   ```sh
   pinion mcp approve local apr-fkwm4w5zznfikcfo
   ```

   ```text
   apr-fkwm4w5zznfikcfo: done — Write 7 bytes of text to artifacts/agents/builder/notes.md.
     Wrote artifacts/agents/builder/notes.md (7 bytes, ETag 3065ee006c667d1aa68e5f54fc96e292).
   ```

4. エージェントは `approval_status` で結果を確かめます。

依頼の状態は、`pending`（承認待ち）、`approved`（承認済みで実行中）、`rejected`（却下）、`expired`（期限切れ）、`done`（実行済み）、`failed`（実行に失敗）のどれかです。

### 承認する方法

- CLI：`pinion mcp approvals`、`pinion mcp approve`、`pinion mcp reject`
- Web Console：管理者に表示される「承認」ページ。承認待ちの件数がメニューに出ます。
- 管理 API：`POST /pinion/admin/v1/approvals/{id}/approve`（却下は `.../reject`）

### 承認の決まり

- 承認・却下と、すべての依頼の一覧には、`admin:ApproveAgentAction` の権限が必要です。組み込みの `consoleAdmin` に含まれます。
- 依頼したのと同じアクセスキーでは承認できません。
- 依頼は 1 時間で期限が切れます。
- 1 つのアクセスキーが作れる依頼は 1 分に 30 件まで、承認待ちは 50 件までです。
- 依頼・承認・却下・実行の結果は、サーバーのログと、OpenTelemetry の監査ログ（`event.name = pinion.mcp.approval`）に残ります。

### dev サーバーで承認を省く

開発中は、`--no-approval` で承認を省けます。サーバーが dev モードでないと、Pinion はこのフラグを拒否します。

```sh
pinion mcp local --allow-write --no-approval
```

> [!CAUTION]
> `--no-approval` では、エージェントの書き込みがそのまま実行されます。本物のデータがあるサーバーでは使わないでください。

## MCP サーバーを使う（HTTP）

サーバーは、S3 と同じポートの `/pinion/mcp` で、MCP の Streamable HTTP にも答えます。バケット名の `mcp` とぶつからないよう、`/pinion/` の下に置いています。エージェントのマシンに `pinion` を入れられないときや、リモートの AI クライアントからつなぐときに使います。

1. 期限付きのトークンを作ります。トークンの中身は一時的な鍵（STS）なので、漏れても期限が来れば使えなくなります。

   ```sh
   pinion mcp token agent --expiry 8h --policy ./agent-policy.json
   ```

   ```text
   MCP endpoint : https://pinion.example.com/pinion/mcp
   Bearer token : pnmcp_...
   Expires      : 2026-11-30 13:00:00

   Add it to your AI client as a Streamable HTTP MCP server with the header
     Authorization: Bearer <token>
   The token carries this key's rights (narrowed by --policy) until it expires.
   ```

2. AI クライアントに登録します。

   ```json
   {
     "mcpServers": {
       "pinion": {
         "type": "http",
         "url": "https://pinion.example.com/pinion/mcp",
         "headers": { "Authorization": "Bearer pnmcp_..." }
       }
     }
   }
   ```

   Claude Code なら、次のコマンドでも登録できます。

   ```sh
   claude mcp add --transport http pinion https://pinion.example.com/pinion/mcp --header "Authorization: Bearer pnmcp_..."
   ```

| `pinion mcp token` のフラグ | 既定値 | 意味 |
|---|---|---|
| `--expiry` | `8h` | トークンの期限（15 分〜12 時間） |
| `--policy FILE` | なし | 権限をさらに絞るポリシーの JSON |
| `--allow-write` | オフ | URL に `?write=1` を付け、書き込みのツール（承認制）も公開します |

- 認証は、Bearer トークンか SigV4 の署名です。
- 受け付けるのは `POST` だけです。サーバーからのストリーム（GET）は開きません。
- ブラウザーからの別オリジンの呼び出し（`Origin` のホストが違うもの）は拒否します。
- HTTP では `doctor` のツールは使えません。
- `X-Pinion-Agent-Session` ヘッダーで、セッションの名前を渡せます。

## 監査とセッション

エージェントの操作を後から追えるように、セッションの名前を付けられます。

- 標準入出力では `--session ID`（または環境変数 `PINION_AGENT_SESSION`）、HTTP では `X-Pinion-Agent-Session` ヘッダーで渡します。
- S3 のリクエストに `x-pinion-agent-session` ヘッダーを付けると、OpenTelemetry の監査ログに `pinion.agent.session` として記録されます。
- 承認の依頼にもセッションが残り、`pinion mcp approvals --output json` の `session` で確かめられます。

監査ログを送るには `OTEL_EXPORTER_OTLP_ENDPOINT` を設定します。[本番での運用](/operations/)を見てください。

## メタデータ検索

`pinion search` は、キー・サイズ・更新日時・Content-Type・ユーザーメタデータ・タグでオブジェクトを探します。MCP の `search_objects`、Console のバケット画面の検索欄、管理 API の `GET /pinion/admin/v1/search?q=...`（`bucket`、`limit` も指定可）からも同じ書き方で使えます。オブジェクトの中身を `text:語` で探すときは、[中身の検索](/text-search/)を見てください。

```sh
pinion search local 'tag.project=x AND size>1GB AND modified<7d AND key^logs/'
pinion search local/media 'type~image/* -tag.reviewed=yes' --output json
```

結果は「更新日時・サイズ・バケット/キー」の形で表示し、最後に件数を標準エラー出力に出します。

```sh
pinion search local/fixtures 'key^docs/ OR size<5'
```

```text
2026-11-30 04:53:00        8B  fixtures/docs/a.json
2026-11-30 04:53:07        3B  fixtures/x.txt
2 match(es), 3 object(s) scanned
```

| フラグ | 既定値 | 意味 |
|---|---|---|
| `--limit` | `100` | 返す件数の上限（1〜10000） |
| `--all` | オフ | 上限を超えても、最後まで返します |

結果は、呼び出した鍵が `s3:ListBucket` を許されているバケットに限られます。検索は、各ノードがメモリに持つ一覧用のインデックスを調べます。このインデックスはディスク上のメタデータから作り直せるので、別の保存場所は持ちません。

### フィールド

| フィールド | 別名 | 比べる対象 |
|---|---|---|
| `key` | `name`、`path` | キー（大文字と小文字を区別します） |
| `size` | | サイズ。`KB`・`MB`・`GB`・`TB`・`PB` は 1000 倍、`KiB`・`MiB`・`GiB`・`TiB`・`PiB` は 1024 倍 |
| `modified` | `mtime`、`lastmodified`、`age` | 更新日時。期間（`30s`、`10m`、`12h`、`7d`、`2w`、`1y`）か、日付（`2026-11-01`、UTC）か、RFC 3339 の日時 |
| `type` | `contenttype`、`content-type` | Content-Type（大文字と小文字を区別しません。`;` 以降は無視します） |
| `etag` | | ETag（大文字と小文字を区別しません） |
| `bucket` | | バケット名 |
| `tag.NAME` | | タグ `NAME` の値 |
| `meta.NAME` | | ユーザーメタデータ（`x-amz-meta-NAME`）の値。`NAME` の大文字と小文字は区別しません |

### 演算子

| 演算子 | 意味 | 例 |
|---|---|---|
| `=`（`==`）・`!=` | 等しい・等しくない | `tag.env=prod` |
| `>`・`>=`・`<`・`<=` | 大小 | `size>=512KiB` |
| `~` | glob（`*` は `/` を含む任意の文字列、`?` は 1 文字） | `key~*.jpg` |
| `^` | 前方一致 | `key^logs/2026/` |
| `:` | 部分一致 | `key:report` |

- フィールドを書かない語は、キーの部分一致です（`report` は `key:report` と同じ）。
- 空白を含む値は `"..."` で囲みます。`\` で次の 1 文字をそのまま書けます。
- `size` と `modified` に使えるのは `=`・`!=`・`>`・`>=`・`<`・`<=` だけです。
- 期間は「どれだけ前か」を表します。`modified<7d` は 7 日以内、`modified>30d` は 30 日より前です。
- 日付だけを書くと、その日全体と比べます。`modified=2026-11-01` はその日のうちに更新されたもの、`modified>2026-11-01` は翌日以降です。
- タグとメタデータの値が数字なら、数として比べます（`meta.priority>3`）。
- そのタグやメタデータを持たないオブジェクトは、`!=` のときだけ当てはまります。

### 組み合わせ

| 書き方 | 意味 |
|---|---|
| `A AND B`、`A B` | 両方。並べただけでも AND です |
| `A OR B` | どちらか |
| `NOT A`、`-A` | 当てはまらないもの |
| `( ... )` | まとめる |

`NOT` が最も強く、次に `AND`、最後に `OR` の順に結び付きます。`AND`・`OR`・`NOT` は小文字でもかまいません。

書き方を間違えると、場所と例を付けて返します。

```text
pinion: InvalidQuery: search query: unknown field "foo.bar"; use key, size, modified, type, etag, bucket, tag.NAME or meta.NAME (at character 1)
  hint: Example: tag.project=x AND size>1GB AND modified<7d AND key^logs/
```

## 機械が読みやすい出力とドキュメント

- すべてのコマンドで `--output json` が使えます。結果は 1 行に 1 つの JSON です。終了コードは 0（成功）、1（エラー）、2（使い方の誤り）です。詳しくは [CI とテスト](/ci/)を見てください。
- エラーには、対処方法を書いた `hint` が付きます。S3 の XML のエラーでは `<Hint>` 要素と `X-Pinion-Hint` ヘッダー、`--output json` では `hint` フィールドです。コードの一覧は[エラーコード](/reference/errors/)にあります。
- AI 向けの要約 [docs/llms.txt](https://github.com/paps-jp/pinion/blob/main/docs/llms.txt) が、リポジトリにあります。
- 破壊的な操作には安全装置があります。`pinion rm --recursive` は `--force` がないと実行せず、`--dry-run` で何が消えるかを確かめられます。

## トラブルシューティング

- **エージェントが書き込めない**：`--allow-write` を付けて起動しているかを確認します。付けていても、承認されるまでは実行されません。承認後に `failed` になったときは、エージェントのポリシーがその操作を許しているかを確認します（`agent-sandbox` なら `agents/<ユーザー名>/` の下だけです）。
- **`SelfApproval` で承認できない**：依頼したのと同じ鍵で承認しようとしています。人の鍵で承認してください。
- **`SlowDown` になる**：承認待ちが 50 件に達したか、1 分に 30 件を超えました。承認待ちの依頼を片付けます。
- **`ApprovalExpired` になる**：1 時間を過ぎました。エージェントにもう一度呼んでもらいます。
- **HTTP で `401` になる**：トークンの期限が切れたか、元のユーザーが無効になっています。`pinion mcp token` で作り直します。

## 関連

- [ユーザーと権限](/iam/)
- [データを守る](/data-protection/)
- [イベント通知とフック](/events/)：`PINION_HOOK_PUT_ENDPOINT` で、エージェントの書き込みにも命名規則や内容の検査を強制できます。
- [本番での運用](/operations/)
- [CLI リファレンス](/reference/cli/)
- [エラーコード](/reference/errors/)
