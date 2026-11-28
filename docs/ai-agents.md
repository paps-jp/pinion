# AI エージェントから Pinion を使う

## MCP サーバー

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
| `stat_object` | メタデータを取得する |
| `get_object_text` | UTF-8 のテキストを読む（上限は 1 MiB。バイナリは読まない） |
| `presign_get` | 期限付きのダウンロード URL を発行する |
| `server_status` / `doctor` | 状態の確認と診断（ヒント付き） |
| `put_object_text` / `delete_object` | `--allow-write` を付けたときだけ使える。削除は、まず dry-run で結果を返し、`confirm=true` を付けて呼んだときに初めて実行する |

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
