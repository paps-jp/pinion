---
title: Web Console
description: Use the Web Console to work with buckets and objects in the browser and to manage users, the protection level and AI agent approvals.
---

The Web Console is the management UI built into `pinion server`. In a browser you can create buckets, upload and download files, browse version history, set up the trash and add users, with nothing else to install. The UI is available in Japanese and English and follows the operating system's dark mode. Every action in the Console is processed as an S3 or admin API request signed with the signed-in user's own key, so permissions, hooks and notifications apply exactly as for the CLI and the SDKs.

## Open the Console

1. Start the server.

   ```sh
   pinion server
   ```

2. The `Console` line of the startup banner shows the Console URL.

   ```text
   Pinion {{version}}  (S3 compatible, MinIO compatible)
     S3 API     : http://127.0.0.1:9000
     Console    : http://127.0.0.1:9001
     ...
   ```

3. Open [http://localhost:9001](http://localhost:9001) in a browser. The sign-in page appears.

> [!NOTE]
> The Console listens on a port of its own. Opening the S3 API port (`9000` by default) in a browser does not show the Console.

### Change the listen address

| Flag | Environment variable | Default | Meaning |
|---|---|---|---|
| `--console-address` | `PINION_CONSOLE_ADDRESS` (`MINIO_CONSOLE_ADDRESS`) | `:9001` | Console listen address (`host:port`); `off` disables it |
| none | `PINION_BROWSER` (`MINIO_BROWSER`) | none | `off` disables the Console |

```sh
pinion server --console-address :9443            # use another port
pinion server --console-address 127.0.0.1:9001   # reachable only from this machine
```

When the default `:9001` is taken by another program, the server logs a warning and starts without the Console. When you set the address explicitly (for example with `--console-address`) and that port is not available, the server refuses to start.

When the server has TLS (`--certs-dir`, `PINION_TLS_CERT` and so on), the Console uses the same certificate and serves HTTPS; the `Console` line of the banner then shows `https://`.

## Sign in

### With access keys

1. Enter an access key and a secret key. Either of these works:

   - the root credentials printed at startup (`Root user` and `Password`); generated credentials are also saved in `~/.pinion/credentials.json`;
   - the keys of an IAM user (created with `pinion admin user add` or on the Console's Users & access page).

2. Click Sign in. The bucket list opens.

Wrong keys show "the access key or secret key is wrong". After repeated failures from the same address, the Console answers more and more slowly, which makes guessing keys impractical.

### With single sign-on (OpenID Connect)

When the server is connected to an OpenID Connect provider (Keycloak, Entra ID, Google, Okta and others), the sign-in page shows a "Sign in with single sign-on (OpenID)" button.

1. Start the server with at least these variables:

   ```sh
   PINION_IDENTITY_OPENID_CONFIG_URL=https://idp.example.com/.well-known/openid-configuration \
   PINION_IDENTITY_OPENID_CLIENT_ID=pinion \
   PINION_IDENTITY_OPENID_CLIENT_SECRET=... \
   pinion server /data
   ```

2. Register `https://<console host>/api/oidc/callback` as a redirect URI at the provider.

3. Click the button, sign in at the provider and you return to the Console.

The Console runs the authorization code flow (with PKCE, state and nonce), verifies the ID token and exchanges it for temporary credentials (STS keys). The keys never reach the browser. The policies come from the token's `policy` claim (change the name with `PINION_IDENTITY_OPENID_CLAIM_NAME`) or from `PINION_IDENTITY_OPENID_ROLE_POLICY`. Accounts that name no policy known to the server cannot sign in. See [Users and permissions](/iam/) and the [environment variable reference](/reference/environment/) for all settings.

### Sessions

- The session is kept in a cookie (`HttpOnly`, `SameSite=Strict`) and lasts 12 hours. With single sign-on it ends earlier if the temporary credentials expire first.
- Sessions live in the server's memory. Restarting the server signs everyone out.
- To sign out, click the avatar (the circle with your initial) at the top right and choose Sign out.

## Layout

- **App bar**: the logo, an object search box that covers every bucket, a help icon (a link to About this server) and the avatar menu. The menu shows the user name, the role (Admin or User), the language selector and Sign out.
- **Sidebar**: Buckets, Search, Setup, Protection, Topology, Cluster, Users & access, Approvals and About this server. Topology, Cluster and Approvals are shown to administrators only; Approvals shows the number of pending requests. Users & access shows other users only to administrators; everyone else sees their own access keys there.
- **Language**: the first visit follows the browser language (Japanese for `ja`, English otherwise). Switch it in the avatar menu or at the top right of the sign-in page; the choice is saved in the browser.
- **Dark mode**: follows the operating system (browser) setting automatically. There is no switch in the Console.
- **Small screens**: on phones the sidebar folds away and opens from the menu button in the app bar.
- **Keyboard**: Ctrl+K (Command+K on macOS) or `/` jumps to the search box; Esc closes menus.

An administrator here is root or a user allowed to list IAM users (`admin:ListUsers`). Users with the built-in `consoleAdmin` policy are administrators.

## Buckets

The Buckets page lists every bucket with these columns:

| Column | Contents |
|---|---|
| Name | Click to open the object list of the bucket |
| Created | When the bucket was created |
| Versioning | On, Suspended or Off |
| Trash | Number of days deleted and overwritten data is kept, or Off |
| Public | Public when a bucket policy lets anyone read it |

- **Create**: in the Create bucket form at the bottom, enter a name, pick a purpose (template) and click Create. The purposes are the same as in the [setup wizard](#setup-wizard), plus Plain for a bucket without extra settings. Names are 3 to 63 characters of lowercase letters, digits, `.` and `-`, starting and ending with a letter or digit.
- **Delete**: click Delete on the row. Only empty buckets can be deleted; to delete a bucket with its contents, use `pinion rb --force`.

## Bucket settings

A bucket has two tabs: Objects (below) and Settings. The Settings tab has one panel per setting:

- **Versioning**: Enable, or Suspend (overwrites and deletes then keep no previous version; existing versions stay). A bucket with Object Lock cannot suspend it.
- **Trash**: enter a number of days (1 to 3650) and click Apply. This enables versioning and adds a rule that removes old versions after that many days. Disable removes the rule; versioning stays enabled (in S3, versioning can only be suspended once it was enabled).
- **Object Lock**: pick GOVERNANCE (users with `s3:BypassGovernanceRetention` can lift it) or COMPLIANCE (nobody can, root included) and a number of days. The default retention applies to versions written afterwards. On a bucket without Object Lock, this enables it (and versioning) for good; the Console asks first. Remove default retention takes the default away and keeps the locks already set. See [Object Lock](/object-lock/).
- **Lifecycle rules**: the bucket's own rules, with what each does. Add rule takes a name, a key prefix and any of: delete objects after N days, delete old versions after N days (optionally keeping the newest N), clean up unfinished uploads after N days. A rule with the same name is replaced. Rules with tag or size conditions are shown but are set with `pinion lifecycle set`. The trash rules are managed by the Trash panel.
- **Replication**: the destinations this bucket is copied to. Add destination picks one of the targets registered on the [Protection](#protection) page, optionally a key prefix and whether deletes are replicated too; it enables versioning. Send existing objects queues what is already in the bucket (`pinion replicate resync`). See [Replication](/replication/).
- **Quota**: the upper limit on the size of the bucket (see [Bucket quotas](/operations/#bucket-quotas)).
- **Access (bucket policy)**: the bucket policy as JSON. Write a policy opens an editor (starting from a public-read policy), Make readable by anyone sets one in a click, and Remove policy deletes it.

Every change is an S3 request signed with your key, so a user without the permission (for example `s3:PutBucketObjectLockConfiguration`) gets `AccessDenied`.

## Work with objects

Click a bucket name to open its objects. Keys are shown as folders split at `/`, and the breadcrumbs at the top take you back up.

- **Upload**: drop files on the box below the list, or click choose files. You can select several files at once. Each file is stored under the prefix you are viewing, with its file name as the key.
- **Preview**: images, video, audio, PDF and text (`.txt`, `.md`, `.json`, `.csv`, `.log`, source code and more) open in place when you click the name or Preview. The left and right arrow keys (or ‹ › at the top) move to the previous and next file of the list. Text shows the first 256 KiB. HTML and SVG are shown without running scripts (as text, or as an image).
- **Download**: click Download on the row.
- **Delete**: click Delete on the row. In a bucket with versioning (the trash), this only adds a delete marker and the earlier versions remain.
- **History**: click History to list the versions of the key (version ID, latest and delete marker badges, size, modification time). You can download an old version or delete a version permanently. Deleting a version cannot be undone.
- **Search in the bucket**: the search box above the list searches this bucket only, with the same syntax as [Search](#search).

Restoring from the trash and rewinding to a point in time are covered in [Protect data](/data-protection/).

> [!NOTE]
> The list is shown in pages. Per page sets 50, 100, 200, 500 or 1,000 entries (100 by default, remembered by the browser); Next, Previous and First move between pages. A folder with millions of entries only reads the page shown. History shows the first 2,000 versions.

## Search

Search in the sidebar, or the search box in the app bar, finds objects in every bucket by key, size, modification time, content type, tags and user metadata. Terms separated by spaces must all match.

| Example | Meaning |
|---|---|
| `size>100MB` | larger than 100 MB |
| `modified<7d` | modified within the last 7 days |
| `key^logs/` | key starts with `logs/` |
| `tag.project=x` | tag `project` is `x` |
| `type=image/png` | content type is `image/png` |

Results come 200 at a time; Show more loads the next page. Each result has a Download link. The same search is available as `pinion search` in the CLI and as the MCP tool `search_objects` for AI agents (see [AI agents](/ai-agents/)). In buckets with text search, Search contents too finds words in the contents of objects as well (see [Text search](/text-search/)).

## Setup wizard

On the Setup page, pick a purpose, enter a bucket name and click Create. Pinion creates the bucket with the settings for that purpose.

| Purpose | Settings |
|---|---|
| CI artifacts | A lifecycle rule that expires objects after 30 days and cleans up stale multipart uploads after 7 days |
| Backups | Versioning, a 30-day trash and Object Lock (GOVERNANCE mode, 30-day default retention) |
| Static website | A bucket policy that lets anyone read objects (`s3:GetObject` for `Principal: "*"`); writing still needs a key |
| Data lake | Versioning with a 7-day trash |

> [!WARNING]
> In a bucket created with Backups, Object Lock keeps every version from being deleted or overwritten for 30 days after it is written. Only administrators with `s3:BypassGovernanceRetention` can make an exception. See [Object Lock](/object-lock/).

## Protection

The Protection page shows how well this server protects its data, as a level from 0 to 4.

| Level | State |
|---|---|
| 0 | 1 node, 1 drive. No redundancy: a disk failure loses data |
| 1 | 1 node, erasure-coded drives. Survives disk failures |
| 2 | Erasure coding across nodes. Survives disk and node failures |
| 3 | Plus the trash on every bucket and offsite replication. Also protects against mistakes and site outages |
| 4 | Plus an immutable copy with Object Lock. Also protects against ransomware |

Next steps lists what raises the level. Buckets without a trash get an Enable (7 days) button that sets a 7-day trash at once.

Administrators also see three panels:

- **Backups between servers**: backups to and from other Pinion servers. **Receive backups** shows a one-time receiving code. **Set up a backup** takes that code from the other server, then lets you choose the buckets to send, whether buckets created later are sent too, and whether deletions are applied to the backup. Each link shows the state of every bucket and has **Add buckets** and **Stop**. On the receiving side, **Stop receiving** disables the link's keys. See [Set up backups in the Console](/replication/#set-up-backups-in-the-console).
- **Replication destinations**: the S3 servers buckets can be copied to (another Pinion, MinIO, AWS S3 and so on), with their queue, failures, lag and last error. Register destination takes a name, the endpoint, the destination bucket (which must exist), a key that can write there, and optionally a region and a CA certificate. Which buckets are copied is set in each bucket's Settings. Removing a destination stops the replication of the buckets that use it.
- **Configuration backup**: download IAM and the settings of every bucket as a file encrypted with a passphrase of at least 12 characters (the same file as `pinion admin backup-config`), or restore one. A restore replaces the current users and policies and creates missing buckets; object data is not part of the backup.

On multi-drive servers the page also shows each drive's state and free space, and the healing counters with the time of the last full check. `pinion status` in the CLI shows the same information.

## Topology

Administrators only. The page is a map: this server in the middle, and around it the Pinion servers on the same network, the servers of **Backups between servers** and the replication destinations registered by hand.

- **Boxes.** A dashed box is a Pinion found on the network that is not linked. A grey box is an S3-compatible server registered by hand. Each box gives the name and one word of state; select it for the rest (address, version, buckets). The page asks the network when it opens and every 30 seconds. **Add a server** adds one the network does not show.
- **Wires.** A wire is a backup; data flows the way the arrow points. Its color gives the state (green, amber, red; grey when it cannot be checked), and the box says the same in words. A wire that is sending moves. A dotted wire is a request waiting for approval, with its number.
- **Drag to link.** Drag from **This server** to a Pinion box to send backups there. The other server's administrator compares a number and approves (see [Replication](/replication/#draw-a-wire-on-topology)). With a keyboard or a touch screen, select the box and press **Send backups here**.
- **Requests.** A request from another server to send its backups here shows at the top of the page, and as a count next to **Topology** in the side bar. **Review** shows its number with **Approve** and **Decline**.
- **Card.** Select a box (select it again to close the card): the state of each bucket in one sentence, with **Add buckets**, **Stop** and **Open its Console**.

**More details** (folded at first) holds the earlier views:

- **Summary**: replication (OK, the replication lag, retrying or down), how long earlier versions are kept (the shortest bucket) and Object Lock.
- **Diagram**: the servers that send replicas here on the left, this server in the middle, the servers it sends to on the right. A solid arrow is replication. Its color gives the state (green, amber, red; grey when it cannot be checked), and the second line of each box says the same in words. A target turns amber while versions wait to be retried or the replication lag is an hour or longer, and red once versions have waited to be retried for 10 minutes.
- **Details**: select a box or a row of the server list. For this server: free space, the replication lag, the protection level, every bucket pair that is replicated (queue, waiting to retry, failed, done, replication lag, send time, workers, delete markers, resync), the settings of each bucket and the endpoints. For another server: what this server knows about it. What only the other server knows (its version, its free space, the settings of its buckets) reads *not available*.
- **Protection against ransomware**: seven checks, the most effective first. A check this server cannot judge on its own reads *Cannot be checked*; it counts neither as passed nor as failed.

A destination registered by hand is shown as an S3-compatible server even when it is a Pinion. The map and the details read `GET /pinion/admin/v1/topology` (permission `admin:Topology`). Linking, approving and stopping need the permission `admin:Replication`. The settings of destinations registered by hand are changed on the Protection page.

A server in a container knows neither the name of its host nor the addresses the container publishes. Without settings the page shows the address the browser used: as the name when the host name is a container id, and as the Console endpoint. The S3 addresses are marked as those inside the container. `PINION_SERVER_NAME` and `PINION_SERVER_URL` set the name and the S3 endpoint to show. Several rules that send a bucket to the same target are shown as one row, with their number.

## Cluster

Administrators only. The page shows how the server stores its data and runs the maintenance jobs:

- **Nodes**: on a distributed deployment, every node with its state and its role in the metadata group (leader, voter, learner), and the metadata state. Remove member takes a node that will not come back out of the metadata membership (`pinion cluster remove`); the Console asks you to type the node URL first. On a single node, the page says so.
- **Drives**: every drive with its state and free space.
- **Heal and verify**: the last job (when it started and ended, how many objects it checked, the counts by result and the objects that were not fine). Start heal checks every object, or one bucket, and rebuilds damaged or missing fragments from the other drives; Verify only checks. Read the contents too also reads and checks the data (slower). A running job can be stopped, and the panel follows it until it ends. The same jobs run with `pinion admin heal` and `pinion verify`.
- **Pools**: on a server with several pools and on a distributed deployment, every pool with its state, layout, data and the progress of a decommission. Decommission moves the pool's keys to the other pools in the background (the Console asks you to type the pool number); it shows while another pool takes data. Cancel stops it. See [Decommission a pool](/distributed/#decommission-a-pool).
- **New servers**: the new servers running `pinion join` (no token) on the network, with their address, drives and version. Tick them, enter the code each one shows, and Add as a pool or Add as a witness; the progress then shows under Add nodes. Find by address finds a server that is not listed. With none waiting, the panel shows the command to run on a new server. See [From the Console](/distributed/#from-the-console-new-servers-on-the-network-simplest).
- **Add nodes**: on a cluster created with `pinion cluster init`, choose how many machines and which drives, and Start:
  - the panel shows the `pinion join` line and the `docker run` to copy, the machines that joined and whether they answer;
  - once all of them run, the pool is added and the panel closes;
  - before you start, it shows about how much space the pool adds and whether it survives a machine stopping.
  - Clusters started with a hand-written node list get the two commands instead. See [Add nodes to a distributed deployment](/distributed/#add-nodes-to-a-distributed-deployment).
- **Protect across machines**: on a distributed deployment, the data that one machine stopping makes unreadable, and the re-layout into one pool over every machine (`pinion cluster relayout`): the new pool's shape, the space it takes, and what each machine writes to its drives, with a speed limit and the option to empty the expired trash first. Start, change the limit and stop from there; the panel follows the progress. With two machines it offers to add a witness and shows its `pinion join` line. See [Protect data across machines](/distributed/#protect-data-across-machines).
- **Pool tiers**: Make cold puts a pool in the cold tier (HDDs: new objects go elsewhere, lifecycle Transitions to `COLD` move old ones there); Make standard undoes it. See [SSDs and HDDs](/distributed/#ssds-and-hdds-the-cold-tier).
- **Add machines**: on a server that runs alone with two drives or more, the `pinion cluster init` line that makes it node 1 of a cluster, and the next steps. On a single server, drives and pools are otherwise set by the command line it starts with.

## Users and access

The Users & access page has four tabs for administrators. Every change is sent to the admin API with your own key, so it needs the same permissions as `pinion admin` (see [Users and permissions](/iam/)).

- **Users**: the IAM users with their status, policies and groups.
  - **Add user**: enter an access key (user name), tick the policies and groups, and click Create. The secret key is generated and shown only once; use Copy and store it somewhere safe.
  - **Edit**: change the user's policies and groups.
  - **New secret**: replace the secret key. The old one stops working at once, and the new one is shown once.
  - **Disable or enable**: a disabled user's keys stop working. **Delete** removes the user.
- **Groups**: create a group with its members and policies, edit them, disable it (its policies then grant nothing) or delete it. Deleting a group keeps its users.
- **Policies**: the built-in and your own policies, with the users and groups that use each. Add policy opens an editor with a JSON template; Edit changes your own policies. A built-in policy can only be viewed, and Copy as new starts a policy from it. A policy still attached to a user or group cannot be deleted; detach it first.
- **Access keys**: service accounts, further keys that act with their owner's rights. Create one for a user (or root), with an optional name, description, expiry date and a policy that narrows it further; the secret key is shown once. Disable, enable or delete a key at any time.

Users who are not administrators see only the Access keys tab, with their own keys: they can create keys for an app or CI and delete them, without asking an administrator.

## Approvals

Administrators only. Writes by AI agents that run `pinion mcp --allow-write` wait until a person approves them. Pending requests are listed here; Approve and run executes the request with the agent's own permissions, and Reject drops it. Show all includes requests that were already run or rejected. See [AI agents](/ai-agents/).

## About this server

Shows the version, uptime, number of buckets and IAM users, protection level, commit, deployment ID, region, drives and whether development mode is on. Only administrators see the server details; other users see the name they are signed in as.

## How requests are signed

For every action from the browser, the Console server builds an S3 or admin API request, signs it with SigV4 using the signed-in user's key, and hands it to the S3 handler in the same process. As a result:

- What a user can do in the Console is decided by their IAM policies and the bucket policies. A `readonly` user who tries to create a bucket gets the same `AccessDenied` as in the CLI, with a hint naming the permission that is missing.
- Write hooks, event notifications, metrics and the audit log work as for any other client.
- The source IP address is the browser's address.

The Console API requires the `X-Pinion-Console` header on every request other than GET, which blocks cross-site request forgery (CSRF). The Console pages cannot be embedded in other sites (`X-Frame-Options: DENY`).

## Disable the Console

Start the server with either of these. The S3 API is not affected.

```sh
pinion server --console-address off
PINION_BROWSER=off pinion server
```

The `Console` line disappears from the startup banner.

## Run behind a reverse proxy

The Console works behind a reverse proxy such as nginx. It has no proxy-specific settings, though (no path prefix and no handling of `X-Forwarded-*` headers), so keep the following in mind:

- **Serve it at the root (`/`) of its own host name**, for example `https://console.example.com/`. The return address after single sign-on assumes `/`, so a sub-path such as `https://example.com/console/` is not supported.
- **Pin the single sign-on redirect URI.** When the proxy terminates TLS, Pinion sees plain HTTP and builds an `http://` URI. Set `PINION_IDENTITY_OPENID_REDIRECT_URI=https://console.example.com/api/oidc/callback`.
- **The cookie's `Secure` attribute** is set only when Pinion itself receives TLS. To encrypt the hop between the proxy and Pinion as well, configure TLS on Pinion too.
- **The source IP address** is the proxy's address. The sign-in slowdown after failures and IP conditions in bucket policies see the proxy's address.
- **Upload size**: a Console upload sends one file in one request. Raise the proxy's body size limit to the largest file you upload (at most 5 GiB).
- **Several nodes**: sessions live in each server's memory, so when one name balances over the Consoles of several nodes, keep each user on the same node (sticky sessions).

An nginx example:

```text
server {
    listen 443 ssl;
    server_name console.example.com;
    ssl_certificate     /etc/nginx/tls/console.crt;
    ssl_certificate_key /etc/nginx/tls/console.key;

    client_max_body_size 5g;

    location / {
        proxy_pass http://127.0.0.1:9001;
        proxy_set_header Host $host;
        proxy_request_buffering off;
        proxy_read_timeout 300s;
    }
}
```

## Limits

- Uploads from the Console go one file at a time, up to 5 GiB per file (the limit of a single PUT). For larger files or whole folders, use the CLI (`pinion cp --recursive`, which switches to multipart upload automatically) or an SDK.
- The object list shows 50 to 1,000 entries per page (100 by default; Next moves on), History up to 2,000 versions, and Search 200 results per page.
- Default encryption, event notifications and replication rules with tag filters cannot be configured in the Console. Use the CLI or the API.

## Troubleshooting

| Symptom | Cause and fix |
|---|---|
| `http://localhost:9001` does not open | Check that the banner has a `Console` line. If not, port 9001 was taken and the Console was disabled (the log says `the web console is disabled: its port is in use`). Choose another port with `--console-address` |
| Cannot sign in | Check the root credentials in the startup banner or in `~/.pinion/credentials.json`. If the server was started with `PINION_ROOT_USER` and friends, use those values |
| Actions fail with "Access Denied." | The user's policies lack the permission. Grant the permission named in the hint, for example with `pinion admin policy attach` |
| No single sign-on button | Check that the server was started with `PINION_IDENTITY_OPENID_CONFIG_URL` |
| "Your account has no Pinion policy" after single sign-on | Put the name of a policy that exists on the server in the token claim (`policy` by default), or set `PINION_IDENTITY_OPENID_ROLE_POLICY` |
| Signed out after a server restart | Sessions are kept in memory. Sign in again |

## Related

- [Quickstart](/quickstart/)
- [Users and permissions](/iam/)
- [Protect data](/data-protection/)
- [Object Lock](/object-lock/)
- [AI agents](/ai-agents/)
- [Operations](/operations/)
- [Environment variable reference](/reference/environment/)
