# Architecture: bucket-mcp

> Date: 2026-12-15
> Status: Approved (2026-12-16)
> Parent: [bucket-mcp-rfp.md](bucket-mcp-rfp.md)
> Children: [design.md](design.md), [development-plan.md](development-plan.md)
> Measurements: [work/phase0-measurement.md](work/phase0-measurement.md), [work/phase1-measurement.md](work/phase1-measurement.md)
> The Japanese version is the source.

## 1. Overall flow

```
Agent (inside the sandbox; cannot read the credential files)
   │  MCP (stdio)
   ▼
bucket-mcp serve (one process outside the sandbox)
   cmd ── reads the config, assembles the server
   tools ── checks arguments, builds responses, bounds and accounting
     ├─ objuri    reads s3:// and gs://
     ├─ store     types and contract shared by the providers, continuation tokens
     │    ├─ s3store   aws-sdk-go-v2 ── ~/.aws ──▶ Amazon S3
     │    └─ gcsstore  REST ── ADC (+ service-account impersonation) ──▶ GCS
     ├─ textpage  decides what is text, cuts at character boundaries
     └─ save      writes into work_dir
```

## 2. Components and the RFP items they carry

| Component | RFP item | Content |
|---|---|---|
| `cmd` | §2 command | `serve [--config]`, `--version` |
| `internal/config` | §2 Configuration | Reads and checks the TOML |
| `internal/objuri` | §2 addressing by URI | Reads and checks `s3://` and `gs://` |
| `internal/store` | §2 list, versions, stat, read, download; continuation tokens | Shared types, the `Store` contract, token sealing |
| `internal/s3store` | S3 operations, AWS credentials, region resolution, archive classes, Requester Pays | SDK calls and error mapping |
| `internal/gcsstore` | GCS operations, ADC, impersonation, Requester Pays | REST calls, retries, error mapping |
| `internal/textpage` | What `read_object` refuses; continuing with `offset` | Detects compressed and binary data; UTF-8 boundaries |
| `internal/save` | `download_object` | work_dir contract, temporary file, overwrite rule, sha256 |
| `internal/toolerr` | §2 errors | Code constants and their list |
| `internal/tools` | §2 the seven tools, bounds, annotations, `get_usage` | Handlers |

Every RFP item has a component, and no component lacks an RFP item.

## 3. Component contracts

### 3.1 `store.Store` (implemented by s3store and gcsstore)

Facts it returns:
- For lists, one upstream page and the next token. `tools` applies the count bound and the accounting
- `Stat` returns one object's metadata and a `Pin` that fixes later reads to the same content
- `Open` returns the requested range of the pinned content, **as stored**. It never decompresses

What it does not do:
- Hide anything the credentials can read. There is no bucket allowlist
- Turn an upstream error into an empty list. Empty is returned only when upstream answered empty

### 3.2 `textpage`

Takes bytes and answers "text", "compressed" or "not text". Text is never cut inside a character.
It is a pure function with no I/O.

### 3.3 `save`

Writes only under `bucket-mcp/` in an already judged work_dir, and judges that `bucket-mcp/` itself too. A file with
partial content never remains under the target name. By default an existing file is never replaced.

### 3.4 `tools`

A response that omitted anything always carries `truncated: true` and where to continue. Gaps that reading further cannot
recover (GCS buckets that could not be reached) are named in `unreachable`. Upstream text is never put into a response,
only codes and status (detailed design §10).

## 4. Main decisions and the alternatives not taken

### 4.1 S3 uses `service/s3` from aws-sdk-go-v2

| Option | Security | UX |
|---|---|---|
| **SDK including `service/s3`** (chosen) | Signing, credentials and endpoint resolution stay in the first-party implementation. S3 response checksum validation comes with it (not for multipart uploads and some others) | SSO, AssumeRole, `credential_process` and `aws login` work as the profile defines them |
| SDK for credentials and signing only, S3 over REST | The SDK's documentation says signing outside the SDK needs care with path escaping. A mistake makes only certain keys unreadable | Same |
| In-house SigV4 and credentials | SSO token refresh and AssumeRole would be written here: the most in-house code handling credentials | Profiles we failed to cover do not work |

There are 18 dependency modules, all first-party AWS (`aws-sdk-go-v2` and `smithy-go`). `govulncheck` found nothing.
Credentials and signing alone would still need 14, and the four saved are first-party too.

### 4.2 No quota-project header is sent to GCS (a change from the RFP)

The RFP said the config's `project` is also used as the quota project. The documentation and the measurements say not to.

- With `X-Goog-User-Project`, GCS charges that project, even for buckets that are not Requester Pays (GCS
  documentation). Sending it always would bill us for reading other people's Requester Pays buckets. That conflicts with
  the RFP's "never incurs an unintended charge"
- Without the header, the operator's ADC could list its own buckets and objects (measured). The impersonation API also
  answered the same with and without it (measured)
- The 404s caused by a stale `quota_project_id` in ADC do not occur, because the header is not sent

`project` is used only by `list_buckets`. `serviceusage.services.use` is no longer needed.

### 4.3 The launching environment cannot change the principal

This extends the RFP's "key environment variables are not read" to every input that can change the principal.

- **AWS**: at startup, every variable starting with `AWS_` is removed from the process's own environment. Not only the
  keys: `AWS_CONFIG_FILE` and `AWS_ENDPOINT_URL` also change the principal or the destination. EC2 metadata lookups are
  disabled as well. As a result, an AssumeRole profile that takes its source credentials from `credential_source`
  (`Environment`, `EcsContainer`, `Ec2InstanceMetadata`) does not work. AssumeRole with `source_profile`, SSO and
  `credential_process` do
- **GCP**: ADC is read only from its well-known file. `GOOGLE_APPLICATION_CREDENTIALS` is not read and the GCE metadata
  server is not asked. Only the type `authorized_user` is accepted. Service-account key files are refused, as in the RFP

The alternative not taken is using `google.DefaultTokenSource` as it is. It gives the environment variable the highest
priority, so a service-account key file could be used.

### 4.4 Downloads always go to `<work_dir>/bucket-mcp/`; the caller chooses only the name

bucket-mcp runs outside the sandbox. If it could write to any relative path, it could create files the sandbox protects,
such as `.mcp.json`, `.claude/settings.json` or `.git/hooks`, with the content of an object a third party placed.

- Who: an agent steered by third-party content. What it holds: the right to call `download_object`. What it would gain:
  registering a program that runs outside the sandbox
- A fixed directory named after the server keeps the fixed names directly under a project or directly under `.claude/`
  out of reach. It also meets ADR-021 §5's purpose, that the writing server is identifiable

**Remaining risk**: given a `work_dir` such as `<project>/.claude/skills`, `bucket-mcp/SKILL.md` can be created. The
work_dir judgement (pathguard) does not refuse a project's `.claude`. Every server that writes into work_dir shares this,
so no rule is added for this server alone. Whether `download_object` may be called without confirmation is decided in
the runtime's settings (the README will say so).

### 4.5 `read_object` calls `Stat` before reading a range

A single GET would also work, but is not used. For content requests (`alt=media`), GCS returns errors as HTML rather than
JSON, with no reason code (measured). Calling `Stat` first gives errors with reasons and lets the read be pinned to the
same content. The cost is one more request.

### 4.6 Continuation tokens are bound to their query

Passing upstream tokens through as they are could silently return a different list when a token is used with another
prefix. A fingerprint of the tool name, URI and delimiter is sealed in with the token, and a mismatch is refused before
anything is sent.

## 5. Externally visible behaviour (what EDR can see)

| Kind | Content |
|---|---|
| Files read | The config, `~/.aws/config`, `~/.aws/credentials`, `~/.aws/sso/cache/`, `~/.aws/login/cache/`, `~/.config/gcloud/application_default_credentials.json` (`%APPDATA%\gcloud\` on Windows) |
| Files written | `<work_dir>/bucket-mcp/`. When an SSO or `aws login` token is refreshed, the SDK rewrites its cache, as the aws CLI does |
| Child processes | Only the profile's `credential_process` command, when it has one (started by the SDK) |
| Destinations (HTTPS) | `*.amazonaws.com` (S3, STS, SSO, OIDC, sign-in), `storage.googleapis.com`, `oauth2.googleapis.com`, `iamcredentials.googleapis.com` (only when impersonating). Through a proxy when `HTTPS_PROXY` is set. If the profile has `endpoint_url`, requests go there, unencrypted if it says `http://`. Where a `credential_process` command connects is up to that command |
| Never | Listening, telemetry, metadata-server lookups, writing credentials to disk (except the SDK's cache refresh) |

Whoever can rewrite one of these can swap the principal or start a command outside the sandbox. The README will say to
deny the sandbox writes to them.

- The MCP registration files
- bucket-mcp's executable and config
- The whole `~/.aws/` directory. `credential_process` works in `credentials` as well as in `config` (measured)
- The ADC file

## 6. Changes from the RFP (approved and reflected in it)

| # | Change | Reason |
|---|---|---|
| 1 | No quota-project header to GCS; `project` is used only by `list_buckets` | §4.2 |
| 2 | All `AWS_*` variables and `GOOGLE_APPLICATION_CREDENTIALS` are ignored; ADC must be `authorized_user`. EC2 and GCE metadata are not used either. AssumeRole profiles using `credential_source` do not work | §4.3 |
| 3 | `list_buckets` also takes `max_entries` and `continuation_token` | Same bounds and accounting as the other lists |
| 4 | `download_object` always saves to `<work_dir>/bucket-mcp/<filename>` | §4.4 |
| 5 | S3 Requester Pays is reported as `access_denied`, named as one possible cause, not with its own code | S3 documents a 403 AccessDenied, indistinguishable from other missing permissions. The authenticated answer is the same (§7) |
| 6 | The token obtained by impersonation has the scope `devstorage.read_only`. The RFP's "never narrow the scopes" is about ADC, and that does not change | This API requires a scope, and this one is enough for reading |
| 7 | A list can stop on size (4 MiB) or the number of requests before `max_entries` | Keeps the response within one MCP line |
| 8 | More items are out of scope (§8) | As listed there |

## 7. Measured after the design

These could not be measured when this was designed. Neither answer changes the design.

- **The body S3 returns for an authenticated request to a Requester Pays bucket without the charge header**: 403
  `AccessDenied` with only the message "Access Denied". It cannot be told from other missing permissions, so it gets no
  code of its own ([measurement](work/phase1-measurement.md))
- **Real responses for versions, gzip, archive classes and KMS**: checked on the test buckets
  ([record](work/phase3-check.md))

## 8. Out of scope

Besides RFP §3's list: resuming an interrupted download, a `doctor` command, S3 directory buckets (`--x-s3`), names
ending in `--xa-s3` or `--op-s3`, access point ARNs, GCS soft-deleted objects, and caching results.
