# Architecture: bucket-mcp

> Date: 2026-12-15
> Status: Approved (2026-12-16). `doctor` (§3.5, §4.7, rows 9 and 10 of §6) was approved the same day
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

```
Operator (in their own terminal)
   │  arguments and stdout
   ▼
bucket-mcp doctor
   cmd ── reads the config and makes s3store and gcsstore with the functions serve uses
   doctor ── checks in order, one line per check ── store ──▶ Amazon S3, GCS
```

## 2. Components and the RFP items they carry

| Component | RFP item | Content |
|---|---|---|
| `cmd` | §2 command | `serve [--config]`, `doctor [--config] [URI ...]`, `--version` |
| `internal/config` | §2 Configuration | Reads and checks the TOML |
| `internal/objuri` | §2 addressing by URI | Reads and checks `s3://` and `gs://` |
| `internal/store` | §2 list, versions, stat, read, download; continuation tokens | Shared types, the `Store` contract, token sealing |
| `internal/s3store` | S3 operations, AWS credentials, region resolution, archive classes, Requester Pays | SDK calls and error mapping |
| `internal/gcsstore` | GCS operations, ADC, impersonation, Requester Pays | REST calls, retries, error mapping |
| `internal/textpage` | What `read_object` refuses; continuing with `offset` | Detects compressed and binary data; UTF-8 boundaries |
| `internal/save` | `download_object` | work_dir contract, temporary file, overwrite rule, sha256 |
| `internal/toolerr` | §2 errors | Code constants and their list |
| `internal/tools` | §2 the seven tools, bounds, annotations, `get_usage` | Handlers |
| `internal/doctor` | §2 `doctor` | The order of the checks, classifying results, output |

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

### 3.5 `doctor`

What it does:
- Checks with the config, principal and requests of `serve`. It has no permission of its own and no other way to read
- Shows everything it can find out in one run. A failure of one provider or one URI does not stop the other checks
- Separates a failure (what was named cannot be read) from a note (only some tool cannot be used)

What it does not do:
- Show that permissions are not too wide. It only knows whether something could be read
- Promise the same result when an agent starts the server. It does not look at the MCP registration, the sandbox or the
  launching environment (`PATH`, proxy). It runs from a terminal, so a `credential_process` that opens `/dev/tty` to ask for
  input can succeed under `doctor` only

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

### 4.7 Checking the setup is an operator's command that sends real requests

| Option | Why it is not taken |
|---|---|
| Check when `serve` starts | Every session would fetch credentials and run `credential_process`. An expired sign-in alone would make the whole server unusable |
| Make it an MCP tool | The operator can fix the setup, the agent cannot. Each tool's error already tells the agent which permission is missing |
| Ask IAM's simulator | The principal would need permissions that reading does not, such as `iam:SimulatePrincipalPolicy` |
| Stop at the first failure (bigquery-mcp's `doctor`) | There are two principals, and results differ by URI. Stopping would mean fixing and rerunning over and over |

**Recognizing a missing KMS permission belongs to `s3store` and `gcsstore`.** S3's HeadObject needs the same `s3:GetObject` as GetObject, and
`kms:Decrypt` only when a checksum is asked for (S3 API documentation). This server's HeadObject does not ask for one. So when
`Stat` succeeds, the encryption is KMS and only `Open` gets `AccessDenied`, almost certainly `kms:Decrypt` is not allowed for that
request. `read_object` and
`download_object` also call `Open` after `Stat`, so this is not a judgement of `doctor` alone: the error names the same
permission on every path. The documentation does not say outright that HEAD succeeds without the KMS permission, so it is
measured on the real service before the implementation (§7).

With GCS customer-managed keys (CMEK), the Cloud Storage service agent decrypts, not the reader, and most metadata stays
readable when the key cannot be used (both from the GCS documentation). `Stat` and `Open` need the same permission of the
principal, `storage.objects.get`, so when only the CMEK content after `Stat` gets a 403, calling it a missing permission of the
principal is wrong. The error points at the service agent's use of the key instead. The real answer when the key cannot be used
has not been measured (a Google Cloud key ring cannot be deleted and would remain). If it is not a 403, it stays
`upstream_error`. CRC32C is encrypted with the CMEK too (GCS documentation), and `Stat` asks for it, so without the key `Stat`
itself may be refused. The error would then still name a missing `storage.objects.get`.

## 5. Externally visible behaviour (what EDR can see)

`doctor` reads the same files, starts the same child processes and connects to the same destinations as `serve`, and does not
write to a work_dir.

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
| 9 | There is a `doctor` command (v0.2.0) | §4.7 |
| 10 | For an S3 object encrypted with a KMS key, when only the content after `Stat` gets `AccessDenied`, `required_permission` is `kms:Decrypt`. For GCS CMEK, the error points at the service agent's permission on the key (v0.2.0) | §4.7 |

## 7. Measured after the design

These could not be measured when this was designed. Neither answer changes the design.

- **The body S3 returns for an authenticated request to a Requester Pays bucket without the charge header**: 403
  `AccessDenied` with only the message "Access Denied". It cannot be told from other missing permissions, so it gets no
  code of its own ([measurement](work/phase1-measurement.md))
- **Real responses for versions, gzip, archive classes and KMS**: checked on the test buckets
  ([record](work/phase3-check.md))

**Not measured yet**: what HeadObject and GetObject answer to a principal that has `s3:GetObject` but not `kms:Decrypt`. §4.7's
recognition rests on HeadObject answering 200 and GetObject 403 `AccessDenied`. Also, what GCS answers to a principal without
`storage.objects.list` for an object that does not exist (if it is a 403, the message needs the same caution as S3's). Both are
measured before the implementation; if the first is otherwise, the design is corrected and approved. What the
message says after the second is decided in detailed design §10.2 (development plan, Phase 5).

## 8. Out of scope

Besides RFP §3's list: resuming an interrupted download, S3 directory buckets (`--x-s3`), names
ending in `--xa-s3` or `--op-s3`, access point ARNs, GCS soft-deleted objects, and caching results.

`doctor` does not: correct settings, check that writing is refused, show the principal's name, or inspect the MCP
registration and the sandbox settings.
