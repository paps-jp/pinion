# Using Pinion from AI agents

## MCP server (stdio)

`pinion mcp ALIAS` is an MCP server that talks over standard input and output. **The default is read-only**: it offers no tool that changes data.

```json
{
  "mcpServers": {
    "pinion": { "command": "pinion", "args": ["mcp", "local"] }
  }
}
```

| Tool | What it does |
|---|---|
| `list_buckets` / `list_objects` / `list_versions` | List buckets, objects and versions |
| `search_objects` | Search by tags, user metadata, size, modification time, Content-Type and key ("Metadata search" below), and by contents with `text:WORD` in buckets with text search; the matching documents of bundles (JSON Lines) are listed under their objects (`perObject`, `perGroup`) |
| `count_documents` | Count the documents of a bucket with text search, optionally holding a `text:` term, by day (in a time zone) and group |
| `stat_object` | Get the metadata |
| `get_object_text` | Read UTF-8 text (at most 1 MiB; binary objects are not read) |
| `presign_get` | Create a time-limited download URL |
| `server_status` / `doctor` | Check the state and run diagnostics (with hints) |
| `put_object_text` / `delete_object` / `copy_object` / `set_object_tags` / `create_bucket` | Available only with `--allow-write`. **A call does not run; it waits for a person's approval** ("Approve writes" below) |
| `approval_status` | Show the state of a pending request and the result of running it |

## Approve writes

Even with `--allow-write`, an agent's writes do not run right away. When the agent calls a tool, the server **checks the call with the agent's rights, records a plan (what would happen)** and returns an approval ID. Only when a person approves does the server run the operation **with the agent's own key**. The agent's IAM policy still applies, so an approval cannot allow an operation the policy forbids.

```sh
pinion mcp local --allow-write --session ticket-123     # agent side (--session is an identifier recorded in the audit log)
pinion mcp approvals local                               # human side: list pending requests
pinion mcp approve local apr-xxxxxxxx                    # approving runs the operation at once and prints the result
pinion mcp reject local apr-yyyyyyyy
```

- You can also approve on the Console's Approvals page or through the admin API (`POST /pinion/admin/v1/approvals/{id}/approve`). Approving needs `admin:ApproveAgentAction` (included in the built-in `consoleAdmin`), and the key that made a request cannot approve it.
- Requests expire after 1 hour. One key can create at most 30 requests per minute and have at most 50 pending.
- Requests, approvals, rejections and results are written to the server log and to the OpenTelemetry audit log (`event.name = pinion.mcp.approval`).
- Only dev servers (`pinion server --dev`, `pinion dev`) allow skipping approval with `--no-approval`.

## MCP server (HTTP)

The server also answers MCP's Streamable HTTP at `/pinion/mcp` on the S3 port (it sits below `/pinion/` so it does not clash with a bucket named `mcp`). Authentication is SigV4 or a bearer token created by `pinion mcp token`. The token holds temporary (STS) credentials that expire, so a leaked token stops working when it expires.

```sh
pinion mcp token local --expiry 8h --policy ./agent-policy.json   # with --allow-write the (approval-gated) write tools are offered too
```

```json
{
  "mcpServers": {
    "pinion": { "type": "http", "url": "https://pinion.example.com/pinion/mcp", "headers": { "Authorization": "Bearer pnmcp_..." } }
  }
}
```

Cross-origin browser calls (a different `Origin`) are refused.

## Metadata search

```sh
pinion search local 'tag.project=x AND size>1GB AND modified<7d AND meta.owner~"a*" AND key^logs/'
pinion search local/media 'type~image/* -tag.reviewed=yes' --output json
```

| Syntax | Meaning |
|---|---|
| `key^logs/`, `key~*.jpg`, `key:report`, `report` | Key prefix, glob (`*` also matches `/`) and substring. A word without a field matches keys that contain it |
| `size>1GB`, `size<=512KiB` | Size (KB, MB and GB are multiples of 1000; KiB, MiB and GiB multiples of 1024) |
| `modified<7d`, `modified>30d`, `modified>=2026-11-01` | An age means "how long ago" (`modified<7d` is within the last 7 days); a date is compared with the time |
| `type=image/png`, `type~image/*` | Content-Type (case-insensitive) |
| `tag.NAME=V`, `meta.NAME~"a*"`, `meta.priority>3` | Tags and user metadata (`x-amz-meta-*`). Numeric values compare as numbers |
| `AND`, `OR`, `NOT` (or `-`), `( )` | Combining terms. Terms next to each other are joined with AND |

The search reads the in-memory listing index of each node (the index is rebuilt from the metadata on disk, so there is no separate store). Results are limited to buckets where the calling key is allowed `s3:ListBucket`. Search is also available through the admin API `GET /pinion/admin/v1/search`, the search box of the Console's bucket view and the MCP tool `search_objects`.

## Settings for safe use

1. **Use a dedicated key for the agent**: do not give it the root key.
   ```sh
   pinion admin user add local agent --policy agent-readonly          # read only
   pinion admin user add local builder --policy agent-sandbox         # can write only below agents/builder/; cannot delete
   pinion admin svcacct add local --parent builder --expiry 8h        # a key that expires
   ```
2. **Enable the trash**: `pinion trash enable local/BUCKET --days 7d`. Mistakes can be undone with `pinion restore local/BUCKET --ago 1h`.
3. **Put a hook in front of writes**: `PINION_HOOK_PUT_ENDPOINT` can enforce naming rules and content checks.
4. **Use machine-readable output**: every command supports `--output json`. Errors carry a `hint` ([errors.md](reference/errors.md)).

## Reference

- [CLI](reference/cli.md)
- [Environment variables](reference/environment.md)
- [Error codes](reference/errors.md)
- [OpenAPI for the admin API](api/admin-v1.json)
- [JSON Schema for pinion.yaml](schema/pinion.schema.json)
- [JSON Schema for plugin manifests](schema/pinion-plugin.schema.json)
