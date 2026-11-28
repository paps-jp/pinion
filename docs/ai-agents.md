# AI エージェントから Pinion を使う

## MCP サーバー（標準入出力）

`pinion mcp ALIAS` は、標準入出力でやり取りする MCP サーバーです。**既定は読み取り専用**で、データを変えるツールは1つも公開しません。

```json
{
  "mcpServers": {
    "pinion": { "command": "pinion", "args": ["mcp", "local"] }
  }
}
```

| ツール | 内容 |
|---|---|
| `list_buckets` / `list_objects` / `list_versions` | 一覧を取得する |
| `search_objects` | タグ・ユーザーメタデータ・サイズ・更新日時・Content-Type・キーで検索する（下の「メタデータ検索」） |
| `stat_object` | メタデータを取得する |
| `get_object_text` | UTF-8 のテキストを読む（上限は 1 MiB。バイナリは読まない） |
| `presign_get` | 期限付きのダウンロード URL を発行する |
| `server_status` / `doctor` | 状態の確認と診断（ヒント付き） |
| `put_object_text` / `delete_object` / `copy_object` / `set_object_tags` / `create_bucket` | `--allow-write` を付けたときだけ使える。**呼び出しても実行されず、人の承認待ちになる**（下の「書き込みの承認」） |
| `approval_status` | 承認待ちの依頼の状態と、実行した結果を見る |

## 書き込みの承認

`--allow-write` を付けても、エージェントの書き込みはすぐには実行されません。ツールを呼ぶと、サーバーは**エージェントの権限で内容を確かめて計画（何が起きるか）を記録**し、承認 ID を返します。人が承認したときに初めて、サーバーが**エージェント自身の鍵で**実行します。エージェントの IAM ポリシーはそのまま効くので、承認しても、ポリシーで許されていない操作はできません。

```sh
pinion mcp local --allow-write --session ticket-123     # エージェント側（--session は監査ログに残す識別子）
pinion mcp approvals local                               # 人の側：承認待ちの一覧
pinion mcp approve local apr-xxxxxxxx                    # 承認すると、その場で実行して結果を表示
pinion mcp reject local apr-yyyyyyyy
```

- 承認は Console の「承認」ページか、管理 API（`POST /pinion/admin/v1/approvals/{id}/approve`）でもできます。承認するには `admin:ApproveAgentAction`（組み込みの `consoleAdmin` に含まれます）が必要で、依頼したのと同じ鍵では承認できません。
- 依頼は 1 時間で期限が切れます。1 つの鍵から作れる依頼は 1 分に 30 件まで、承認待ちは 50 件までです。
- 依頼・承認・却下・実行の結果は、サーバーのログと OpenTelemetry の監査ログ（`event.name = pinion.mcp.approval`）に残ります。
- 開発用のサーバー（`pinion server --dev`・`pinion dev`）だけは、`--no-approval` で承認を省けます。

## MCP サーバー（HTTP）

S3 と同じポートの `/pinion/mcp` で、MCP の Streamable HTTP にも答えます（バケット名の `mcp` とぶつからないように `/pinion/` の下に置いています）。認証は SigV4 か、`pinion mcp token` が発行する Bearer トークンです。トークンの中身は期限付きの一時的な鍵（STS）なので、漏れても期限が来れば使えなくなります。

```sh
pinion mcp token local --expiry 8h --policy ./agent-policy.json   # --allow-write を付けると書き込みツール（承認制）も公開
```

```json
{
  "mcpServers": {
    "pinion": { "type": "http", "url": "https://pinion.example.com/pinion/mcp", "headers": { "Authorization": "Bearer pnmcp_..." } }
  }
}
```

ブラウザーからの別オリジンの呼び出し（`Origin` が違うもの）は拒否します。

## メタデータ検索

```sh
pinion search local 'tag.project=x AND size>1GB AND modified<7d AND meta.owner~"a*" AND key^logs/'
pinion search local/media 'type~image/* -tag.reviewed=yes' --output json
```

| 書き方 | 意味 |
|---|---|
| `key^logs/`・`key~*.jpg`・`key:report`・`report` | キーの前方一致・glob（`*` は `/` も含む）・部分一致。フィールドを書かない語はキーの部分一致 |
| `size>1GB`・`size<=512KiB` | サイズ（KB・MB・GB は 1000 倍、KiB・MiB・GiB は 1024 倍） |
| `modified<7d`・`modified>30d`・`modified>=2026-11-01` | 期間は「どれだけ前か」（`modified<7d` は 7 日以内）、日付は日時との比較 |
| `type=image/png`・`type~image/*` | Content-Type（大文字と小文字を区別しない） |
| `tag.NAME=V`・`meta.NAME~"a*"`・`meta.priority>3` | タグとユーザーメタデータ（`x-amz-meta-*`）。値が数字なら数として比べる |
| `AND`・`OR`・`NOT`（または `-`）・`( )` | 組み合わせ。並べただけの条件は AND |

検索は、各ノードがメモリに持つ一覧用のインデックスを調べます（ディスク上のメタデータから作り直せるので、別の保存場所は持ちません）。結果は、呼び出した鍵が `s3:ListBucket` を許されているバケットに限られます。管理 API の `GET /pinion/admin/v1/search`、Console のバケット画面の検索欄、MCP の `search_objects` からも使えます。

## 安全に使うための設定

1. **エージェント専用の鍵を使う**：root の鍵は渡しません。
   ```sh
   pinion admin user add local agent --policy agent-readonly          # 読み取りだけ
   pinion admin user add local builder --policy agent-sandbox         # agents/builder/ の下にだけ書ける。削除はできない
   pinion admin svcacct add local --parent builder --expiry 8h        # 期限付きの鍵
   ```
2. **ゴミ箱を有効にする**：`pinion trash enable local/BUCKET --days 7d`。誤操作しても `pinion restore local/BUCKET --ago 1h` で戻せます。
3. **書き込みの前にフックを挟む**：`PINION_HOOK_PUT_ENDPOINT` で、命名規則や内容の検査を強制できます。
4. **機械が読める出力を使う**：すべてのコマンドで `--output json` が使えます。エラーには `hint` が付きます（[errors.md](reference/errors.md)）。

## リファレンス

- [CLI](reference/cli.md)
- [環境変数](reference/environment.md)
- [エラーコード](reference/errors.md)
- [管理 API の OpenAPI](api/admin-v1.json)
- [pinion.yaml の JSON Schema](schema/pinion.schema.json)
- [プラグインのマニフェストの JSON Schema](schema/pinion-plugin.schema.json)
