---
title: Identity and access
description: Give every application its own users, groups, policies, service accounts or temporary credentials instead of handing out the root key.
---

Pinion decides who may do what on which resource with the same model as AWS IAM. Keep the root key for administering the server and give applications and CI only the rights they need: a leaked key then does less damage, and you can revoke one key without touching the others. This page covers users, groups, policies, bucket policies, service accounts, STS temporary credentials, single sign-on with OpenID Connect, and the admin API. Users, groups, policies and service accounts can also be created and changed on the Console's [Users & access](/console/#users-and-access) page.

## How access is decided

For every request Pinion identifies the caller from the signature, then evaluates the caller's policies and the bucket policy.

| Identity | Created with | Rights |
|---|---|---|
| root | environment at startup, or generated | everything (never restricted by policies) |
| user | `pinion admin user add` | the user's policies plus those of the enabled groups it belongs to |
| service account | `pinion admin svcacct add` | the parent user's rights, optionally narrowed by an inline policy |
| temporary credentials (STS) | `AssumeRole`, `AssumeRoleWithWebIdentity` | the calling user's rights, or the policies named in the ID token; they expire |
| anonymous (unsigned) | none | only what a bucket policy allows to `Principal` `"*"` |

The evaluation order is:

1. The root key is always allowed.
2. If a matching `Deny` (an explicit deny) exists in the identity's policies or in the bucket policy, the request is denied.
3. If a matching `Allow` exists in either, the request is allowed.
4. Otherwise it is denied (an implicit deny).

A denied request returns `AccessDenied` with a `hint` that names the missing permission, for example `alice is not allowed to s3:PutObject on arn:aws:s3:::home/x; attach a policy that allows it`.

## Root credentials

The root key is resolved at startup in this order:

1. The environment variables `PINION_ROOT_USER` and `PINION_ROOT_PASSWORD` (the MinIO names `MINIO_ROOT_USER` and `MINIO_ROOT_PASSWORD`, and the older `MINIO_ACCESS_KEY` and `MINIO_SECRET_KEY`, also work).
2. `credentials.json` in the configuration directory (default `~/.pinion/credentials.json`; `PINION_CONFIG_DIR` moves it).
3. Otherwise the user `admin` with a random password is generated and saved to `credentials.json` with mode 0600.

With `--dev` and no environment variables, the root key is `pinionadmin` / `pinionadmin`.

| Item | Requirement |
|---|---|
| root user | at least 3 characters |
| root password | at least 8 characters |
| multiple nodes | the same values on every node (they sign inter-node traffic and encrypt the IAM data) |

> [!WARNING]
> Do not give the root key to applications or CI. Root is not even subject to an explicit deny in a bucket policy. Create a user or a service account per purpose.

### Rotate the root password

IAM data is encrypted with a key derived from the root password. To change the password, start once with both the new and the old password so the data is re-encrypted under the new one.

1. Stop the server (on a cluster, stop every node).
2. Start with the new password and the old one.

   ```sh
   export PINION_ROOT_USER=admin
   export PINION_ROOT_PASSWORD='new-long-password'
   export PINION_ROOT_PASSWORD_OLD='old-long-password'   # MINIO_ROOT_PASSWORD_OLD also works
   pinion server /data
   ```

3. Once it is up, remove `PINION_ROOT_PASSWORD_OLD` from the configuration. From now on start with the new password only.
4. Update aliases and monitoring that use the root key.

Without the old password the server refuses to start:

```text
pinion: Error: load IAM data: IAM data cannot be decrypted with the current root password; start once with PINION_ROOT_PASSWORD_OLD set to the previous root password to re-encrypt it
```

> [!CAUTION]
> Changing the password revokes every temporary credential already issued (STS and console sign-ins). `PINION_ROOT_PASSWORD_OLD` re-encrypts everything sealed with the root password: the IAM data, the credentials of replication targets and the approval requests of AI agents.

## Create users

A user's name is its access key. If you omit the secret key, Pinion generates one and shows it once.

1. Create the user and attach a policy.

   ```sh
   pinion admin user add local alice --policy readonly
   ```

   ```text
   Added user `alice` (policies: readonly).
   Secret key: acnLahRAvPtqihYGDLihmNZHZo8aDAk3aBjvtjhz   (shown once; store it now)
   ```

2. Store the secret key, for example in a password manager. It cannot be shown again.
3. Check the list.

   ```sh
   pinion admin user ls local
   ```

   ```text
   enabled   alice                    readonly
   ```

| Command | What it does |
|---|---|
| `pinion admin user add ALIAS AK [SK] [--policy p1,p2]` | creates a user; without `SK` the secret is generated |
| `pinion admin user ls ALIAS` | lists users (secrets are never shown) |
| `pinion admin user info ALIAS AK` | shows one user's status and policies; users may read their own entry |
| `pinion admin user set-policy ALIAS AK p1,p2` | replaces the attached policies |
| `pinion admin user disable ALIAS AK` / `enable` | suspends or restores a user; its service accounts and temporary credentials stop working too |
| `pinion admin user rm ALIAS AK` | deletes the user, removes it from groups and deletes its service accounts |

- Access keys are 3 to 128 characters of letters, digits and `=,.@_+-`.
- Secret keys are 8 to 256 characters.
- Attaching a policy that does not exist is an error.

There is no command to change a user's secret key. Send `secretKey` to `PATCH /users/{accessKey}` of the admin API instead (see [Admin API](#admin-api)).

## Group users

When many people need the same rights, attach the policies to a group. A user's rights are its own policies plus the policies of every enabled group it belongs to.

```sh
pinion admin group add local devs --members alice,bob --policy readwrite
pinion admin group set-members local devs alice,bob,carol   # replace the members
pinion admin group set-policy local devs readwrite,diagnostics
pinion admin group disable local devs                       # suspend the group's policies
pinion admin group ls local
```

```text
enabled   devs                 members: alice,bob,carol  policies: readwrite,diagnostics
```

- Members must be existing users.
- The policies of a disabled group no longer apply to its members.
- `pinion admin policy attach local NAME --group devs` attaches a policy to a group as well.

## Built-in policies

Seven policies exist from the start. The first five use MinIO's names. Built-in policies cannot be changed or deleted.

| Name | Allows |
|---|---|
| `readwrite` | every S3 action (`s3:*`) on every bucket |
| `readonly` | listing and reading (`s3:ListAllMyBuckets`, `s3:ListBucket`, `s3:ListBucketVersions`, `s3:GetBucketLocation`, `s3:GetObject`, `s3:GetObjectVersion`, `s3:GetObjectTagging`) |
| `writeonly` | writing only (`s3:PutObject`) |
| `consoleAdmin` | every S3 action and every admin action (`admin:*`) |
| `diagnostics` | server information only (`admin:ServerInfo`) |
| `agent-readonly` | for AI agents: allows `s3:Get*` and `s3:List*`, explicitly denies `s3:Put*`, `s3:Delete*`, `s3:Abort*` and `s3:Restore*` |
| `agent-sandbox` | for AI agents: reads everything, writes only below `agents/<user name>/` in each bucket, explicitly denies deletes (`s3:Delete*`) |

`pinion admin policy info local readonly` prints the JSON of a policy. [AI agents](/ai-agents/) explains how the agent policies are used.

## Write your own policies

Policies are AWS-style JSON documents. As an example, create a policy that lets every user read and write only the folder named after them in the `home` bucket.

1. Write the policy file.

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

2. Store it under a name and attach it to a user.

   ```sh
   pinion admin policy create local home-rw ./home-rw.json
   pinion admin policy attach local home-rw --user bob
   ```

   ```text
   Created policy `home-rw`.
   Policy `home-rw` attached to user `bob`.
   ```

3. Try it with bob's key: writes below `home/bob/` succeed, writes to someone else's folder fail.

   ```text
   `f.txt` -> `bob/home/bob/f.txt` (3B)
   pinion: AccessDenied: Access Denied.
     hint: bob is not allowed to s3:PutObject on arn:aws:s3:::home/alice/f.txt; attach a policy that allows it (e.g. `pinion admin policy attach`).
   ```

Running `create` with an existing name replaces the document. A policy attached to a user or group cannot be deleted (`PolicyInUse`); detach it first with `pinion admin policy detach`.

### Policy elements

| Element | Meaning |
|---|---|
| `Version` | `"2012-10-17"` |
| `Statement` | an array of statements (a single object is also accepted) |
| `Effect` | `Allow` or `Deny` |
| `Action` / `NotAction` | action names such as `s3:GetObject`; `*` and `?` wildcards work; case-insensitive |
| `Resource` / `NotResource` | ARNs: `arn:aws:s3:::BUCKET` for a bucket, `arn:aws:s3:::BUCKET/KEY` for objects, `arn:pinion:admin:::*` for admin actions |
| `Principal` / `NotPrincipal` | bucket policies only (see [Bucket policies](#bucket-policies)) |
| `Condition` | conditions, see below |

`s3:ListBucket` is checked against the bucket ARN (`arn:aws:s3:::home`) and object actions such as `s3:GetObject` against object ARNs (`arn:aws:s3:::home/*`). When you need both, use separate statements as in the example.

### Conditions

These operators are supported, with the `ForAnyValue:` and `ForAllValues:` prefixes and the `IfExists` suffix:

- strings: `StringEquals`, `StringNotEquals`, `StringEqualsIgnoreCase`, `StringNotEqualsIgnoreCase`, `StringLike`, `StringNotLike`
- numbers: `NumericEquals`, `NumericNotEquals`, `NumericLessThan`, `NumericLessThanEquals`, `NumericGreaterThan`, `NumericGreaterThanEquals`
- dates (RFC 3339): `DateEquals`, `DateNotEquals`, `DateLessThan`, `DateLessThanEquals`, `DateGreaterThan`, `DateGreaterThanEquals`
- others: `IpAddress`, `NotIpAddress`, `Bool`, `Null`

These condition keys are available:

| Key | Value |
|---|---|
| `aws:SourceIp` | the client's IP address (compare with a CIDR using `IpAddress`) |
| `aws:SecureTransport` | `true` over HTTPS |
| `aws:CurrentTime` | the current time (UTC) |
| `aws:UserAgent`, `aws:Referer` | request headers |
| `aws:username`, `aws:userid` | the user name (for a service account, the parent's) |
| `s3:prefix`, `s3:delimiter`, `s3:max-keys` | listing parameters |
| `s3:versionid` | the requested version ID |
| `s3:x-amz-server-side-encryption` and others | request headers: `x-amz-server-side-encryption`, `-aws-kms-key-id`, `-customer-algorithm`, `x-amz-copy-source`, `x-amz-metadata-directive`, `x-amz-acl`, `x-amz-storage-class`, `x-amz-object-lock-mode`, `-retain-until-date`, `-legal-hold`, `-remaining-retention-days` |
| `s3:RequestObjectTag/<key>`, `s3:RequestObjectTagKeys` | tags sent with a write (`x-amz-tagging`) |
| `s3:ExistingObjectTag/<key>` | tags of the existing object |

> [!NOTE]
> Behind a reverse proxy, `aws:SourceIp` is the proxy's address. Pinion does not read `X-Forwarded-For`.

### Policy variables

In `Resource`, `NotResource` and the values of string conditions (`StringEquals`, `StringLike` and the other `String...` operators), `${aws:username}` and `${aws:userid}` are replaced with the caller's user name: the parent user for a service account, and the session name for OpenID Connect credentials (see [Single sign-on with OpenID Connect](#single-sign-on-with-openid-connect)).

For example, this statement lets every user list only their own folder of the `home` bucket:

```json
{
  "Effect": "Allow",
  "Action": ["s3:ListBucket"],
  "Resource": ["arn:aws:s3:::home"],
  "Condition": {"StringLike": {"s3:prefix": ["${aws:username}/*"]}}
}
```

### Admin permissions

The admin API and the admin commands are authorized with `admin:` actions on the resource `arn:pinion:admin:::*`.

| Action | Used by |
|---|---|
| `admin:ServerInfo` | `pinion admin info`, `pinion doctor` |
| `admin:ListUsers`, `admin:CreateUser`, `admin:GetUser`, `admin:UpdateUser`, `admin:DeleteUser` | user management |
| `admin:ListGroups`, `admin:CreateGroup`, `admin:GetGroup`, `admin:UpdateGroup`, `admin:DeleteGroup` | group management |
| `admin:ListPolicies`, `admin:GetPolicy`, `admin:CreatePolicy`, `admin:DeletePolicy` | policy management |
| `admin:ListServiceAccounts`, `admin:CreateServiceAccount`, `admin:UpdateServiceAccount`, `admin:RemoveServiceAccount` | managing other people's service accounts |
| `admin:ConfigBackup`, `admin:ConfigRestore` | configuration backup and restore |
| `admin:Heal`, `admin:Chaos`, `admin:Cluster` | heal and verify, fault injection, cluster management |
| `admin:KMS`, `admin:Replication`, `admin:Lifecycle`, `admin:Notify`, `admin:Plugins` | keys, replication, lifecycle, notifications, plugins |
| `admin:Prometheus` | reading metrics with a signed request |
| `admin:Topology` | reading the topology: this server, the servers it replicates with and the checks of its protection |
| `admin:ApproveAgentAction` | approving writes of AI agents |

For example, this policy lets a monitoring account read server information and metrics only:

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {"Effect": "Allow", "Action": ["admin:ServerInfo", "admin:Prometheus"], "Resource": ["arn:pinion:admin:::*"]}
  ]
}
```

## Bucket policies

A bucket policy is attached to the bucket itself. Only a bucket policy can grant rights to unsigned (anonymous) requests.

- Every statement needs a `Principal`: `"*"` is everyone, including anonymous callers; `{"AWS": ["alice"]}` is a specific user (`arn:aws:iam::...:user/alice` also matches).
- `Resource` may only name the bucket itself and its objects; anything else is `MalformedPolicy`.
- Set it with the S3 `PutBucketPolicy` call (for example `aws s3api put-bucket-policy`), with `pinion apply`, or with the console's setup wizard ("static website").

### Anonymous public read

Let anyone download the objects of the `www` bucket. The simplest way is `pinion.yaml`.

1. Write `pinion.yaml`.

   ```yaml
   version: 1
   buckets:
     - name: www
       policy: public-read      # publish every object
       # publicRead: [assets/]  # or publish selected prefixes only
   ```

2. Apply it.

   ```sh
   pinion apply -f pinion.yaml local
   ```

3. Check that unsigned requests work.

   ```sh
   curl -I http://127.0.0.1:9000/www/index.html     # 200 OK
   curl http://127.0.0.1:9000/www/                  # listing: 403 AccessDenied
   ```

`public-read` allows `s3:GetObject` only; listing (`s3:ListBucket`) stays private. To set the same policy over the S3 API, send this JSON with `PutBucketPolicy`:

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {"Effect": "Allow", "Principal": "*", "Action": ["s3:GetObject"], "Resource": ["arn:aws:s3:::www/*"]}
  ]
}
```

`GetBucketPolicyStatus` returns `IsPublic: true` when an unconditional `Allow` for `Principal: "*"` exists.

### Explicit deny

A `Deny` wins over every `Allow`. For example, this bucket policy rejects all plain HTTP (unencrypted) access to the `secure` bucket:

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

Even a user with `readwrite` is refused over HTTP:

```text
pinion: AccessDenied: Access Denied.
  hint: alice is explicitly denied s3:ListBucket on arn:aws:s3:::secure by a policy.
```

> [!NOTE]
> A `Deny` in a bucket policy does not apply to the root key. Stop using root for applications before you rely on deny rules.

## Service accounts

A service account is an additional key owned by a user (or by root). Create one per application or CI job and delete it when it is no longer needed.

- It has the parent user's rights. With an inline policy, a request must be allowed by both the parent's policies and the inline policy.
- Disabling or deleting the parent user stops its service accounts.
- Users can create, list and delete their own service accounts without admin rights.

1. Write an inline policy that narrows the rights (here: read `home/bob/` only).

   ```json
   {"Version": "2012-10-17", "Statement": [{"Effect": "Allow", "Action": ["s3:GetObject"], "Resource": ["arn:aws:s3:::home/bob/*"]}]}
   ```

2. Create a key that expires in 24 hours.

   ```sh
   pinion admin svcacct add local --parent bob --name ci-reader --policy ./ro-home.json --expiry 24h
   ```

   ```text
   enabled   QyinWbLeccfBXze5xVUS   parent: bob  name: ci-reader  expires: 2026-12-01T04:54:33+09:00
   Access key: QyinWbLeccfBXze5xVUS
   Secret key: EbVEnTf95tOkWC7tRVG86khoHwP56k4ZrrAyV0mw   (shown once; store it now)
   ```

| Flag | Default | Meaning |
|---|---|---|
| `--parent USER` | the caller (root for root) | the owning user |
| `--name N` | none | a name to tell keys apart |
| `--description TEXT` | none | a description |
| `--policy FILE` | none | inline policy JSON file |
| `--expiry DURATION` | never | lifetime as a Go duration (`24h`, `168h`, `90m`); day units such as `7d` are not accepted |

The other commands are `pinion admin svcacct ls ALIAS [--parent USER]`, `info ALIAS AK`, `disable ALIAS AK`, `enable ALIAS AK` and `rm ALIAS AK`. An expired key stops working on its own.

## Temporary credentials (STS)

Pinion answers the STS calls `AssumeRole` and `AssumeRoleWithWebIdentity` on the S3 port (`POST /`, in the AWS format). The returned keys expire and are used together with `X-Amz-Security-Token` (the SDKs' `session_token`). AWS SDKs and minio-go work unchanged.

| Parameter | Default | Meaning |
|---|---|---|
| `DurationSeconds` | 3600 (1 hour) | 900 (15 minutes) to 43200 (12 hours) |
| `Policy` | none | a session policy (up to 16 KiB) that narrows the rights further |
| `RoleSessionName` | the user name | the session name |
| `RoleArn` | not needed | ignored by Pinion; pass any value when the SDK requires one |

Temporary credentials keep no state on the server: the token is sealed with a key derived from the root key, so every node of a cluster accepts it. Changing the root password revokes all of them.

### AssumeRole

Call it signed with the long-term key of an IAM user (or service account) to receive temporary credentials with that user's rights. Temporary credentials cannot call `AssumeRole` themselves. Disabling the user also stops the credentials it obtained.

```python
import boto3, json

sts = boto3.client("sts", endpoint_url="http://127.0.0.1:9000",
                   aws_access_key_id="alice", aws_secret_access_key="ALICE_SECRET",
                   region_name="us-east-1")
r = sts.assume_role(
    RoleArn="arn:aws:iam::000000000000:role/pinion",   # ignored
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

Temporary access keys start with `PTS`. With the aws CLI the same call is `aws sts assume-role --endpoint-url http://127.0.0.1:9000 --role-arn arn:aws:iam::000000000000:role/pinion --role-session-name nightly`.

### AssumeRoleWithWebIdentity

Pass an ID token issued by your OpenID provider to receive temporary credentials with the policies the token names. The call is not signed. Configure [OpenID Connect](#single-sign-on-with-openid-connect) first.

```sh
aws sts assume-role-with-web-identity --endpoint-url https://s3.example.com \
  --role-arn arn:aws:iam::000000000000:role/pinion \
  --role-session-name ci \
  --web-identity-token "$ID_TOKEN"
```

- Accepted signatures: RS256/384/512, PS256/384/512, ES256/384/512 and EdDSA. `none` and `HS*` are refused.
- `iss` must be the provider's issuer and `aud` (or `azp`) must contain `PINION_IDENTITY_OPENID_CLIENT_ID`; `exp` and `nbf` are checked.
- The granted policies are the names in the claim (default `policy`) that exist on Pinion. If none exists, the call fails with `AccessDenied`.
- The session name and `${aws:username}` come from `RoleSessionName`, else the claim named by `PINION_IDENTITY_OPENID_USERNAME_CLAIM`, else `preferred_username`, `email` and `sub`, in that order.

## Single sign-on with OpenID Connect

Connect an OpenID provider such as Keycloak, Entra ID, Google or Okta, and the console shows a "Sign in with single sign-on (OpenID)" button and `AssumeRoleWithWebIdentity` becomes available. Users do not need to exist on Pinion.

1. Register a client (application) at the provider with the redirect URI `https://<console host>:9001/api/oidc/callback`.
2. Add a claim to the ID token that carries Pinion policy names; its default name is `policy`. The value is an array of strings or a comma-separated string, and the claim must be at the top level of the token (nested claims are not read). To give everyone the same policies, skip this step and set `PINION_IDENTITY_OPENID_ROLE_POLICY` instead.
3. Set the environment and start the server.

   ```sh
   export PINION_IDENTITY_OPENID_CONFIG_URL=https://idp.example.com/realms/main/.well-known/openid-configuration
   export PINION_IDENTITY_OPENID_CLIENT_ID=pinion
   export PINION_IDENTITY_OPENID_CLIENT_SECRET='client-secret'
   pinion server /data --certs-dir /etc/pinion/certs
   ```

4. Open the console and click "Sign in with single sign-on (OpenID)". After signing in at the provider you return to the console.

| Environment variable | Default | Meaning |
|---|---|---|
| `PINION_IDENTITY_OPENID_CONFIG_URL` | none | the provider's discovery URL (`.../.well-known/openid-configuration`); setting it enables OpenID Connect |
| `PINION_IDENTITY_OPENID_CLIENT_ID` | none | the client ID; the token's `aud` or `azp` must contain it |
| `PINION_IDENTITY_OPENID_CLIENT_SECRET` | none | used by the console to exchange the authorization code; optional for public clients (PKCE is always used) |
| `PINION_IDENTITY_OPENID_CLAIM_NAME` | `policy` | the claim that holds policy names |
| `PINION_IDENTITY_OPENID_ROLE_POLICY` | none | policies (comma-separated) granted to every valid token instead of reading the claim |
| `PINION_IDENTITY_OPENID_SCOPES` | `openid,profile,email` | scopes the console requests |
| `PINION_IDENTITY_OPENID_REDIRECT_URI` | `<console URL>/api/oidc/callback`, built from the request | pins the callback URL registered at the provider |
| `PINION_IDENTITY_OPENID_USERNAME_CLAIM` | `preferred_username`, then `email`, then `sub` | claim used as the session name and `${aws:username}` |

Except for `PINION_IDENTITY_OPENID_USERNAME_CLAIM`, the `MINIO_IDENTITY_OPENID_*` names work as aliases.

- Console sign-in uses the authorization code flow with PKCE, state and nonce. Keys never reach the browser.
- Console sessions expire after 12 hours. People whose policies allow `admin:ListUsers` also see the user management pages.
- If the provider cannot be reached the error is `IDPCommunicationError`; an invalid token gives `InvalidIdentityToken`.

> [!TIP]
> When a reverse proxy terminates TLS, the redirect URI Pinion builds may start with `http://`. Set `PINION_IDENTITY_OPENID_REDIRECT_URI` to exactly the URL registered at the provider.

## Where IAM data is stored

- Users, groups, policies and service accounts are stored in `.pinion.sys/config/iam.json` in the data directory. With several drives, every drive holds a copy and the newest readable copy wins.
- The file is encrypted with AES-256-GCM under a key derived from the root password with HKDF-SHA256. It cannot be read without the root password.
- In a multi-node cluster the IAM state is replicated to every node through the cluster metadata (Raft). When two nodes change IAM at the same moment, one of the requests fails with `409`; retry it. See [Distributed deployments](/distributed/).

## Back up the configuration

`pinion admin backup-config` writes the IAM data (including secret keys) and the settings of every bucket (versioning, lifecycle, policy, CORS and so on) into one JSON file encrypted with a passphrase. Object data is not included.

```sh
export BACKUP_PASS='a passphrase of 12+ characters'
pinion admin backup-config local --out pinion-config.json --passphrase-env BACKUP_PASS
```

```text
Wrote an encrypted configuration backup (IAM and bucket settings) to pinion-config.json.
```

- The passphrase must be at least 12 characters and is read from an environment variable, never from the command line (`--passphrase-env` takes the variable's name).
- The key is derived with PBKDF2-SHA256 (600,000 iterations) and the file is encrypted with AES-256-GCM.
- Restore with `pinion admin restore-config local pinion-config.json --passphrase-env BACKUP_PASS`. It replaces the whole IAM state, creates missing buckets and overwrites their settings.

> [!WARNING]
> The backup contains every user's secret key. Keep the file and the passphrase in different places.

## Admin API

The CLI and the console use the admin API at `/pinion/admin/v1`. Your own tools can call it too.

- It is served on the S3 port and authenticated with AWS Signature Version 4 (service `s3`), like S3 requests.
- Requests are authorized with the `admin:*` actions listed in [Admin permissions](#admin-permissions).
- Bodies and errors are JSON; errors look like `{"error":{"code","message","hint"}}`.
- The OpenAPI 3.1 description is [docs/api/admin-v1.json](https://github.com/paps-jp/pinion/blob/main/docs/api/admin-v1.json); a running server also returns it at `GET /pinion/admin/v1/openapi.json`.

Examples with curl's `--aws-sigv4`:

```sh
# list users
curl --aws-sigv4 "aws:amz:us-east-1:s3" --user "admin:$ROOT_PASSWORD" \
  http://127.0.0.1:9000/pinion/admin/v1/users

# change a user's secret key
curl --aws-sigv4 "aws:amz:us-east-1:s3" --user "admin:$ROOT_PASSWORD" \
  -X PATCH -H "Content-Type: application/json" -d '{"secretKey":"new-secret-key"}' \
  http://127.0.0.1:9000/pinion/admin/v1/users/alice
```

| Path | Purpose |
|---|---|
| `GET /info` | server information (`pinion admin info`) |
| `/users`, `/users/{accessKey}` | list, create, get, change (status, secret, policies) and delete users |
| `/groups`, `/groups/{name}` | list, create, get, change and delete groups |
| `/policies`, `/policies/{name}` | list, get, create or replace (`PUT`) and delete policies |
| `/service-accounts`, `/service-accounts/{accessKey}` | list, create, get, enable or disable, and delete service accounts |
| `GET /config/backup`, `POST /config/restore` | configuration backup and restore (passphrase in the `X-Pinion-Passphrase` header) |
| `/heal`, `/verify`, `/chaos`, `/cluster` | heal and verify, fault injection, cluster ([Distributed deployments](/distributed/)) |
| `/kms`, `/replication`, `/notify`, `/lifecycle/run`, `/plugins`, `/approvals`, `/search` | keys, replication, notifications, lifecycle, plugins, approvals, search |

## Manage it as a file

Policies, users, groups and bucket settings can also be written in `pinion.yaml` and managed with `pinion diff` and `pinion apply`. Running it again changes nothing, and nothing the file does not mention is deleted. See "Declarative configuration" in [Running in production](/operations/).

## Troubleshooting

| Symptom | Cause and fix |
|---|---|
| `AccessDenied` with the hint "is not allowed to ..." | no policy allows the action; attach a policy that allows the action and resource named in the hint |
| `AccessDenied` with the hint "is explicitly denied ..." | a `Deny` matches; check the user's policies, its groups' policies and the bucket policy |
| anonymous requests get `AccessDenied` | no bucket policy allows `Principal: "*"`; listing (`s3:ListBucket`) is not allowed by `public-read` |
| `PolicyInUse` | the policy is attached to a user or group; detach it with `pinion admin policy detach` before deleting |
| `BuiltinPolicy` | built-in policies cannot be changed; create one under another name |
| `IAM data cannot be decrypted` at startup | the root password changed; start once with `PINION_ROOT_PASSWORD_OLD` |
| `--expiry` fails with `unknown unit "d"` | days are not accepted; use hours such as `168h` |
| STS returns `InvalidIdentityToken` | check `PINION_IDENTITY_OPENID_CONFIG_URL`, `PINION_IDENTITY_OPENID_CLIENT_ID` and the token's expiry |
| STS returns "The token grants no existing policy" | the claim holds no Pinion policy name; add it or set `PINION_IDENTITY_OPENID_ROLE_POLICY` |

## Related

- [Web Console](/console/): adding users and single sign-on
- [Running in production](/operations/): TLS, metrics, declarative configuration
- [Distributed deployments](/distributed/): IAM replication across nodes
- [AI agents](/ai-agents/): `agent-readonly`, `agent-sandbox` and write approvals
- [Replication](/replication/)
- [CLI reference](/reference/cli/), [Environment variables](/reference/environment/), [Error codes](/reference/errors/)
