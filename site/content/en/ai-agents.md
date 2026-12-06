---
title: AI agents
description: Let AI agents use Pinion safely through its MCP server, with read-only defaults, writes that wait for a person's approval, dedicated policies and metadata search.
---

Pinion includes an MCP server (Model Context Protocol, the standard way for AI applications to call tools). Agents can list buckets, search objects, read text, create download links and more, all as tools. **The default is read-only.** Even when you allow writes, an agent's write **does not run until a person approves it**. This page covers dedicated keys for agents, MCP client configuration, the approval of writes and the metadata search syntax.

## Create a key for the agent

Do not give an agent the root key; create a user for it. Two built-in policies are made for AI agents:

| Policy | What it allows |
|---|---|
| `agent-readonly` | Read every bucket; no writes, no deletes |
| `agent-sandbox` | Read every bucket; write only below `agents/<user name>/` in any bucket; no deletes |

1. Create the user. The secret is generated and shown once.

   ```sh
   pinion admin user add local agent --policy agent-readonly
   pinion admin user add local builder --policy agent-sandbox
   ```

   ```text
   Added user `builder` (policies: agent-sandbox).
   ```

2. Optionally create a key that expires (a service account).

   ```sh
   pinion admin svcacct add local --parent builder --expiry 8h
   ```

3. On the machine that runs the agent, register an alias for that key.

   ```sh
   pinion alias set agent http://127.0.0.1:9000 builder SECRET_KEY
   ```

> [!TIP]
> Enable the trash on buckets the agent touches (`pinion trash enable local/BUCKET --days 7d`). Deleted or overwritten data can then be brought back with `pinion restore local/BUCKET --ago 1h`. See [Protect data](/data-protection/).

## Use the MCP server over stdio

`pinion mcp ALIAS` is an MCP server that talks over standard input and output; the AI client starts it as a child process. It acts with the alias's key and can do only what that key is allowed to do.

### Claude Desktop

Add this to `claude_desktop_config.json`:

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

Desktop apps may not inherit your shell's PATH, so an absolute path in `command` is the safe choice. You can also pass the alias as an environment variable instead of keeping it in the CLI configuration:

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

To share it with a project, put the same shape into `.mcp.json`:

```json
{
  "mcpServers": {
    "pinion": { "command": "pinion", "args": ["mcp", "agent"] }
  }
}
```

### Other MCP clients

Any client that can register a stdio MCP server works. The command is `pinion mcp ALIAS` with these flags:

| Flag | Default | Meaning |
|---|---|---|
| `--allow-write` | off | Offer the write tools; calls wait for approval |
| `--no-approval` | off | With `--allow-write`, run writes immediately; only against dev-mode servers (`pinion server --dev`, `pinion dev`) |
| `--session ID` | the value of `PINION_AGENT_SESSION` | Name of the agent session, recorded with approval requests and in the audit log |

Supported MCP protocol revisions: `2025-11-25`, `2025-06-18`, `2025-03-26` and `2024-11-05`.

## Tools

### Read tools (always available)

| Tool | What it does |
|---|---|
| `list_buckets` | List buckets |
| `list_objects` | List objects and common prefixes; `delimiter` defaults to `/` (browse like folders), `""` lists flat; `max` defaults to 100, at most 1000 |
| `search_objects` | Search by key, size, age, Content-Type, user metadata and tags (see "Metadata search" below), and by contents with `text:WORD` in buckets with text search (bundles list their matching documents, `perObject` and `perGroup`); `limit` defaults to 50, at most 1000; continue with `after` |
| `count_documents` | Count the documents of a bucket with text search (the lines of bundles, one per other object), optionally holding a `text:` term, within a time range, by day in a time zone and by group; needs `s3:GetObject` on the whole bucket, with no Deny on a part of it |
| `stat_object` | Size, ETag, Content-Type, metadata and tag count |
| `get_object_text` | Read a UTF-8 text object; `maxBytes` defaults to 64 KiB, at most 1 MiB; binary objects are refused with a pointer to `presign_get` |
| `list_versions` | Versions and delete markers (up to 1000) |
| `presign_get` | A time-limited download URL; 1 hour by default, at most 7 days. Anyone with the URL can download the object until it expires |
| `server_status` | Version, protection level and buckets (needs `admin:ServerInfo`) |
| `doctor` | Connectivity, clock, TLS, auth and protection checks with hints (stdio only) |

### Write tools (only with `--allow-write`)

| Tool | What it does |
|---|---|
| `put_object_text` | Create or overwrite a UTF-8 text object (at most 1 MiB) |
| `delete_object` | Delete an object; recoverable when the trash or versioning is on |
| `copy_object` | Copy an object on the server |
| `set_object_tags` | Replace an object's tags (at most 10) |
| `create_bucket` | Create a bucket |
| `approval_status` | Show the state of an approval request and its result |

## Approve writes

With `--allow-write`, write tools still do not run right away.

1. When the agent calls a write tool, the server checks the call **with the agent's rights**, records a plan of what would happen and returns an approval ID. Invalid arguments are rejected and nothing is recorded.
2. A person reviews the request and approves or rejects it.
3. On approval, the server runs the operation **with the agent's own key**. The agent's IAM policy still applies, so an approval cannot grant anything the policy forbids.

### Example

1. On the agent side, start the server with writes allowed.

   ```sh
   pinion mcp agent --allow-write --session ticket-123
   ```

   When the agent calls `put_object_text`, it gets this result:

   ```text
   Approval required (apr-fkwm4w5zznfikcfo, expires 2026-11-29T20:53:32Z): Write 7 bytes of text to artifacts/agents/builder/notes.md.
   Ask a person to approve it, for example with `pinion mcp approve ALIAS apr-fkwm4w5zznfikcfo`, then call approval_status with this ID. Do not retry the call.
   ```

2. On the human side, list the requests. `--status pending` shows only the waiting ones.

   ```sh
   pinion mcp approvals local
   ```

   ```text
   ID                    STATUS   REQUESTER  CREATED              SUMMARY
   apr-fkwm4w5zznfikcfo  pending  builder    2026-11-30 04:53:32  Write 7 bytes of text to artifacts/agents/builder/notes.md.
   ```

3. Approve. The operation runs at once and the result is printed. `pinion mcp reject` rejects instead; both accept several IDs.

   ```sh
   pinion mcp approve local apr-fkwm4w5zznfikcfo
   ```

   ```text
   apr-fkwm4w5zznfikcfo: done — Write 7 bytes of text to artifacts/agents/builder/notes.md.
     Wrote artifacts/agents/builder/notes.md (7 bytes, ETag 3065ee006c667d1aa68e5f54fc96e292).
   ```

4. The agent checks the outcome with `approval_status`.

A request is `pending`, `approved` (running), `rejected`, `expired`, `done` or `failed`.

### Ways to approve

- CLI: `pinion mcp approvals`, `pinion mcp approve`, `pinion mcp reject`
- Web Console: the Approvals page shown to administrators; the menu shows the number of waiting requests.
- Admin API: `POST /pinion/admin/v1/approvals/{id}/approve` (or `.../reject`)

### Approval rules

- Approving, rejecting and listing every request need `admin:ApproveAgentAction`, which the built-in `consoleAdmin` policy includes.
- The access key that made a request cannot approve it.
- Requests expire after 1 hour.
- One access key can create at most 30 requests per minute and have at most 50 pending.
- Requests, approvals, rejections and results are written to the server log and to the OpenTelemetry audit log (`event.name = pinion.mcp.approval`).

### Skip approvals on a dev server

During development, `--no-approval` skips the approval step. Pinion refuses the flag unless the server runs in dev mode.

```sh
pinion mcp local --allow-write --no-approval
```

> [!CAUTION]
> With `--no-approval`, the agent's writes run immediately. Never use it against a server with real data.

## Use the MCP server over HTTP

The server also answers MCP's Streamable HTTP transport at `/pinion/mcp` on the S3 port. The path sits below `/pinion/` because `mcp` is a valid bucket name. Use it when you cannot install `pinion` next to the agent, or for remote AI clients.

1. Create a token that expires. It holds temporary (STS) credentials, so a leaked token stops working when it expires.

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

2. Register it in the AI client.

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

   With Claude Code you can also run:

   ```sh
   claude mcp add --transport http pinion https://pinion.example.com/pinion/mcp --header "Authorization: Bearer pnmcp_..."
   ```

| `pinion mcp token` flag | Default | Meaning |
|---|---|---|
| `--expiry` | `8h` | Lifetime of the token (15 minutes to 12 hours) |
| `--policy FILE` | none | Policy JSON that narrows the rights further |
| `--allow-write` | off | Add `?write=1` to the URL, which offers the (approval-gated) write tools |

- Authentication is the bearer token or a SigV4 signature.
- Only `POST` is accepted; the server never opens a stream for GET.
- Cross-origin browser calls (an `Origin` with another host) are refused.
- The `doctor` tool is not available over HTTP.
- The `X-Pinion-Agent-Session` header names the session.

## Audit and sessions

Name the agent's session so its actions can be traced later.

- Over stdio use `--session ID` (or the `PINION_AGENT_SESSION` variable); over HTTP use the `X-Pinion-Agent-Session` header.
- S3 requests that carry an `x-pinion-agent-session` header are recorded in the OpenTelemetry audit log as `pinion.agent.session`.
- Approval requests keep the session too; see `session` in `pinion mcp approvals --output json`.

Set `OTEL_EXPORTER_OTLP_ENDPOINT` to export the audit log; see [Running in production](/operations/).

## Metadata search

`pinion search` finds objects by key, size, age, Content-Type, user metadata and tags. The same syntax works in the MCP tool `search_objects`, in the search box of the Console's bucket view and in the admin API `GET /pinion/admin/v1/search?q=...` (with optional `bucket` and `limit`). To search the contents of objects with `text:WORD`, see [Text search](/text-search/).

```sh
pinion search local 'tag.project=x AND size>1GB AND modified<7d AND key^logs/'
pinion search local/media 'type~image/* -tag.reviewed=yes' --output json
```

Each match is printed as modification time, size and bucket/key; a summary goes to stderr.

```sh
pinion search local/fixtures 'key^docs/ OR size<5'
```

```text
2026-11-30 04:53:00        8B  fixtures/docs/a.json
2026-11-30 04:53:07        3B  fixtures/x.txt
2 match(es), 3 object(s) scanned
```

| Flag | Default | Meaning |
|---|---|---|
| `--limit` | `100` | Maximum number of matches (1-10000) |
| `--all` | off | Return every match, beyond the limit |

Results are limited to buckets the caller may list (`s3:ListBucket`). The search reads the in-memory listing index of each node; the index is rebuilt from the metadata on disk, so there is no separate store.

### Fields

| Field | Aliases | Compared with |
|---|---|---|
| `key` | `name`, `path` | The key (case-sensitive) |
| `size` | | Size; `KB`, `MB`, `GB`, `TB`, `PB` are powers of 1000, `KiB`, `MiB`, `GiB`, `TiB`, `PiB` powers of 1024 |
| `modified` | `mtime`, `lastmodified`, `age` | Modification time: an age (`30s`, `10m`, `12h`, `7d`, `2w`, `1y`), a date (`2026-11-01`, UTC) or an RFC 3339 time |
| `type` | `contenttype`, `content-type` | Content-Type (case-insensitive; parameters after `;` are ignored) |
| `etag` | | ETag (case-insensitive) |
| `bucket` | | Bucket name |
| `tag.NAME` | | Value of the tag `NAME` |
| `meta.NAME` | | Value of the user metadata `x-amz-meta-NAME`; `NAME` is case-insensitive |

### Operators

| Operator | Meaning | Example |
|---|---|---|
| `=` (`==`), `!=` | Equal, not equal | `tag.env=prod` |
| `>`, `>=`, `<`, `<=` | Comparison | `size>=512KiB` |
| `~` | Glob (`*` matches any run of characters including `/`, `?` one character) | `key~*.jpg` |
| `^` | Prefix | `key^logs/2026/` |
| `:` | Contains | `key:report` |

- A word without a field matches keys that contain it (`report` equals `key:report`).
- Quote values with spaces as `"..."`; `\` escapes the next character.
- `size` and `modified` accept only `=`, `!=`, `>`, `>=`, `<`, `<=`.
- An age means "how long ago": `modified<7d` is newer than 7 days, `modified>30d` older than 30 days.
- A date alone covers the whole day: `modified=2026-11-01` matches objects changed that day, `modified>2026-11-01` from the next day on.
- Numeric tag and metadata values compare as numbers (`meta.priority>3`).
- Objects without the tag or metadata match only `!=`.

### Combining terms

| Syntax | Meaning |
|---|---|
| `A AND B`, `A B` | Both; terms next to each other are joined with AND |
| `A OR B` | Either |
| `NOT A`, `-A` | Not matching |
| `( ... )` | Grouping |

`NOT` binds tightest, then `AND`, then `OR`. `AND`, `OR` and `NOT` may be written in lowercase.

A syntax error says where it is and gives an example:

```text
pinion: InvalidQuery: search query: unknown field "foo.bar"; use key, size, modified, type, etag, bucket, tag.NAME or meta.NAME (at character 1)
  hint: Example: tag.project=x AND size>1GB AND modified<7d AND key^logs/
```

## Machine-readable output and docs

- Every command supports `--output json`, one JSON document per line. Exit codes are 0 (success), 1 (error) and 2 (usage error); see [CI and tests](/ci/).
- Errors carry a `hint` that says how to fix them: the `<Hint>` element and the `X-Pinion-Hint` header in S3 XML errors, the `hint` field with `--output json`. The codes are listed in [Error codes](/reference/errors/).
- A summary for AI tools, [docs/llms.txt](https://github.com/paps-jp/pinion/blob/main/docs/llms.txt), is in the repository.
- Destructive commands have safety rails: `pinion rm --recursive` refuses to run without `--force`, and `--dry-run` shows what would be removed.

## Troubleshooting

- **The agent cannot write**: check that it runs with `--allow-write`. Even then, nothing runs until a person approves. If an approved request ends `failed`, check that the agent's policy allows the operation (`agent-sandbox` writes only below `agents/<user name>/`).
- **`SelfApproval`**: the request is being approved with the key that made it. Approve with a person's key.
- **`SlowDown`**: the key has 50 pending requests or made more than 30 in a minute. Decide the pending requests first.
- **`ApprovalExpired`**: more than an hour has passed. Ask the agent to make the call again.
- **HTTP `401`**: the token expired or its user was disabled. Create a new one with `pinion mcp token`.

## Related

- [Identity and access](/iam/)
- [Protect data](/data-protection/)
- [Event notifications and hooks](/events/): `PINION_HOOK_PUT_ENDPOINT` enforces naming rules and content checks on agent writes too.
- [Running in production](/operations/)
- [CLI reference](/reference/cli/)
- [Error codes](/reference/errors/)
