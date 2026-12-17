# RFP: bucket-mcp

> Generated: 2026-12-15
> Status: Approved (2026-12-16; reflects the changes made in design: [architecture.md](architecture.md) §6). The addition of `doctor` (v0.2.0) was approved the same day. What is marked "v0.3.0" was approved on 2026-12-18

## 1. Problem Statement

When an agent's shell runs in a sandbox that cannot read `~/.aws` or `~/.config/gcloud`, the aws CLI and
gcloud storage running inside that sandbox cannot read their credentials either, and stop working. When the
sandbox can read them, the agent can read the access tokens and keys themselves and carry them away.
bucket-mcp makes an MCP server running outside the sandbox the only thing that reads the credentials, and
gives the agent only "list buckets and objects, read metadata, read contents" for Amazon S3 and Google
Cloud Storage (GCS). What the agent gains is the contents of the objects those credentials can read (exactly
the IAM scope), never the credentials themselves.

The user is the nlink-jp operator. Target runtimes are Claude Code and nagent.

## 2. Functional Specification

### Commands / API Surface

An MCP server (stdio). Command: `bucket-mcp serve [--config <path>]`.

The operator's command for checking the setup, run in a terminal, is `bucket-mcp doctor [--config <path>] [<URI> ...]`.
With the same config and principal as `serve`, it checks that credentials can be obtained and that the given URIs can be
read, and names the permission that is missing. It is not an MCP tool.

Objects are addressed by URI: `s3://<bucket>/<key>`, `gs://<bucket>/<key>`. Tools that take a prefix accept
`s3://<bucket>/<prefix>`.

| Tool | Purpose |
|---|---|
| `list_buckets` | Buckets of a configured provider (`provider`: `s3` / `gcs`), with an entry limit and a continuation token |
| `list_objects` | Prefix, delimiter (default `/`), continuation token. Returns common prefixes (directory-like) and objects (key, size, last modified, ETag/generation, storage class). v0.3.0: can also be narrowed by a key range (`key_after`, `key_before`) |
| `list_object_versions` | Versions (S3 versionId and delete markers, GCS generations and noncurrent versions) |
| `stat_object` | Metadata of one object (size, last modified, Content-Type, Content-Encoding, ETag/generation, storage class, encryption type, user metadata) |
| `read_object` | Returns text content in the response, ranged by `offset` and `max_bytes` |
| `download_object` | Saves an object to a file under work_dir; returns path, size and sha256 |
| `download_objects` (v0.3.0) | In one call, saves the objects under a prefix and within a key range into a new folder under work_dir; returns counts, total size, failures and the path of an index |
| `get_usage` | Tool reference, error code table, recovery steps |

`stat_object` / `read_object` / `download_object` take an optional `version` argument to address an older version.

### Input / Output

- **Response bounds** (all configurable; on hitting a bound the result carries `truncated: true` and where to continue — nothing is dropped silently)
  - `read_object`: default 64 KiB, maximum 1 MiB; continue with `offset`; the object's total size is always returned
  - `list_buckets` / `list_objects` / `list_object_versions`: default 1,000 entries, maximum 10,000; continue with `continuation_token`. A list can stop on response size or number of requests before the entry limit
- **What `read_object` refuses** (with a structured error pointing at `download_object`)
  - Compressed objects such as gzip (judged by `Content-Encoding` or leading bytes); no decompression
  - Binary content that does not read as UTF-8
- **`download_object`**
  - The destination follows the ADR-021 work_dir contract (`work_dir` required, no default, judged by pathguard). The place is fixed at `<work_dir>/bucket-mcp/`; only the file name (`filename`) can be chosen
  - Per-object limit defaults to 1 GiB (configurable); larger objects are refused before fetching
  - An existing file of the same name is refused; replaced only with `overwrite: true`
  - Written to a temporary file and renamed into place (a failure never leaves a partial file)
- **Key range** (v0.3.0, `list_objects` and `download_objects`): only keys that sort after `key_after` and before `key_before`. It narrows by period what has keys in time order, such as logs. Nothing is narrowed by last-modified time
- **`download_objects`** (v0.3.0)
  - The destination is a folder made anew for each call inside `<work_dir>/bucket-mcp/`. The server names the folder and the files; an index file maps them to the original keys
  - One call is bounded by 10,000 objects and 1 GiB (both configurable) and by 40 seconds. On hitting a bound it returns `truncated: true` and a `continuation_token`, and the next call takes the rest
  - One object's failure does not stop the others. The number of failures and the keys and codes of the first 20 are returned; the index has them all. A failure that is no object's fault (credentials, local writes) and reaching 100 failures do stop the call, and the rest can still be continued
  - Empty "folder" objects (a key ending in `/`, 0 bytes) are not saved, only counted
  - An object above 64 MiB is not fetched; it is listed as a failure that points at `download_object`
- **Errors**: mcptool structured errors `{code, message, details}`; transient `retryable` failures are retried a bounded number of times inside the server
- **Object contents are third-party data**, stated as such in the instructions and get_usage
- Tool annotations: list, stat and read are `readOnlyHint: true`; `download_object` (and, in v0.3.0, `download_objects`) writes local files, so `readOnlyHint: false`, `destructiveHint: false` (no overwrite by default)

### Configuration

`~/.config/bucket-mcp/config.toml` (nlink-jp/toml; unknown keys rejected). `--config` selects another file, so
each account is registered as a separate instance (one instance = one S3 principal + one GCP principal).

- `[aws]`: `profile` (a profile name in `~/.aws/config`). SSO, AssumeRole and `credential_process` resolve as that profile defines them. `AWS_*` environment variables and EC2 metadata are not used. AssumeRole that takes its source credentials from `credential_source` does not work. `region` optional
- `[gcp]`: uses ADC. Only `authorized_user` is accepted; `GOOGLE_APPLICATION_CREDENTIALS` and GCE metadata are not used. Optional `impersonate_service_account` makes the server obtain that service account's short-lived token (scope `devstorage.read_only`) from the ADC principal. `project` is used only for `list_buckets`. No quota project is sent (sending one charges that project), so nothing depends on a `quota_project_id` left in ADC either
- Either `[aws]` or `[gcp]` alone is fine; a URI for an unconfigured provider is refused with a structured error
- Bounds (`read_max_bytes` default and maximum, list count default and maximum, `download_max_bytes`; v0.3.0: `batch_max_objects`, `batch_max_bytes`)

The config holds environment-specific values such as project IDs and profile names, so the repository carries only an example.

### External Dependencies

- Amazon S3 REST API (ListBuckets, ListObjectsV2, ListObjectVersions, HeadObject, GetObject)
- Google Cloud Storage JSON API v1 (buckets.list, objects.list, objects.get); IAM Credentials API (for impersonation)
- Credentials: `~/.aws/config` and `~/.aws/credentials` (and the SSO cache); GCP ADC
- Go libraries: standard library; nlink-jp mcptool / mcp / pathguard / toml; `golang.org/x/oauth2/google` (GCS); for S3, aws-sdk-go-v2 (config, credentials, service/s3)

## 3. Design Decisions

- **Go**, on mcptool (ADR-031) and nlink-jp/mcp (ADR-030) like the organization's other MCP servers; work_dir judged by pathguard (ADR-021/022)
- **Where control lives** (organization knowledge: "put control in the layer that owns it")
  - Credentials: what can be read is decided by IAM. The README gives the steps to create a read-only principal (an S3 profile with a read-only policy; for GCS, impersonation of a read-only service account)
  - Runtime: whether the agent may call a tool is the runtime's setting. The README also gives the steps to deny the sandbox writes to the MCP registration files, bucket-mcp's executable and config, `~/.aws/` and the ADC file (if writable, the principal or the binary can be swapped, and the separation is gone)
  - Tool: reads correctly within the granted permissions, bounds the volume and accounts for what it omits. No mechanism that hides what the credentials permit (such as a bucket allowlist)
- **GCS is built in-house too.** Google's official remote MCP (`storage.googleapis.com/storage/mcp`) exists, but it also carries write and delete tools and its error handling cannot be owned here. Matching the S3 contract is worth it (the user's decision)
- **GCS auth is REST + `x/oauth2/google`** (as in bigquery-mcp). ADC is shared by the whole machine, so its scopes are never narrowed; read-only is achieved by service-account impersonation and IAM
- **S3 auth prioritises handling SSO, AssumeRole and `credential_process` correctly**, so it uses the first-party SDK (organization policy: stdlib → first-party SDK → direct REST; no community code)
- **nlink-jp tools it complements**: bigquery-mcp (precedent for auth and the error contract), data-toolbox-mcp (where downloaded files are analysed with DuckDB/Python), mcp-tactics (to be extended with guidance on when to use it)
- **Out of scope**
  - Write, delete, copy, bucket creation
  - Issuing presigned URLs (they would hand the agent a bearer credential usable outside the sandbox, defeating the separation)
  - S3-compatible storage (Cloudflare R2, MinIO, etc.)
  - Decompression such as gzip (the agent downloads and decompresses locally)
  - Reading Requester Pays buckets (refused with a structured error, so an agent call never incurs an unintended charge; for S3 it is named as one possible cause of `access_denied`)
  - Restoring archived objects
  - A server-side bucket allowlist
  - Narrowing ADC scopes
  - Server-side spill (writing results to files); handled by response bounds and accounting
  - Resuming an interrupted download, S3 directory buckets and access point ARNs, GCS soft-deleted objects, and caching results
  - v0.3.0: narrowing by last-modified time or content, saving many old versions, saving a given list of keys, joining or decompressing what was saved, and downloads that go on in the background (asking for the result later)

## 4. Development Plan

### Phase 0: Measure the premise (before design)

In each of Claude Code and nagent, with the sandbox denied read access to `~/.aws` and `~/.config/gcloud`,
confirm that (a) `aws s3 ls` / `gcloud storage ls` from the shell fail and (b) the registered MCP server process
can read the credentials. If any runtime fails this, return to this RFP's premise. Also confirm that the sandbox
can deny writes to the MCP registration files and the config.

### Phase 1: Design

Write the architecture (components, which carries each RFP item, each one's contract, out of scope), the detailed
design (inputs, outputs, procedure, bounds, error and hostile-input handling, test design) and the development
plan in `docs/{ja,en}/`. Decide or measure during design:

- The S3 dependency (inventory of the aws-sdk-go-v2 dependency graph and comparison with a self-written SigV4; compare security and UX first)
- What S3 and GCS return for a Requester Pays bucket when no payer header is sent, and whether GCS's quota-project header is treated as Requester Pays billing
- An inventory of what EDR sees around credentials (files opened, child processes started, endpoints contacted)

An independent pass checks the design against this RFP; scaffolding starts only after approval.

### Phase 2: Core

Build the server on mcptool and implement `list_buckets`, `list_objects`, `stat_object`, `read_object` and `get_usage`
for both providers. Tests run against fake servers (httptest): paging, bounds and accounting, compressed/binary
detection, error mapping, retries, URI parsing.

### Phase 3: Features

`list_object_versions`, the `version` argument, `download_object` (work_dir, overwrite handling, temporary file,
sha256, size limit), GCP service-account impersonation. Create new test-only buckets and read-only principals in
AWS and GCP and run live E2E (with test objects covering versioning, gzip, binary, archive classes, empty prefixes
and so on). Bucket names, account IDs and project IDs are passed in environment variables and never written to the
repository.

### Phase 4: Release

README / README.ja.md (how to create a read-only principal, which files the sandbox must protect, registration
examples per runtime), CHANGELOG, AGENTS.md. Release steps per CONVENTIONS.md §Release Checklist. Integration into
util-series, org profile, mcp-tactics update, knowledge feedback.

### Phase 5: doctor (v0.2.0)

The `doctor` command, which checks the settings and permissions, and an error that recognizes a missing KMS permission.
The design is [detailed design §12](design.md); the steps are in the [development plan](development-plan.md).

### Phase 6: Storing many objects (v0.3.0)

`download_objects` and the key range. The design is [detailed design §13](design.md); the steps are in the
[development plan](development-plan.md).

### Independently reviewable units

Phase 0 measurements, Phase 1 design documents, Phase 2 (per provider), Phase 3 download and impersonation.

## 5. Required API Scopes / Permissions

**AWS (the minimal set for the read-only policy example)**

- `s3:ListAllMyBuckets` (`list_buckets`)
- `s3:ListBucket`, `s3:GetObject`
- `s3:ListBucketVersions`, `s3:GetObjectVersion` (only to list versions and to read a named one)
- `kms:Decrypt` on the key, to read SSE-KMS encrypted objects

**GCP**

- OAuth scope: the ADC default (`cloud-platform`); not narrowed. The token obtained by impersonation has `devstorage.read_only`
- Principal used for reading: `roles/storage.objectViewer` (list and read objects); a role including `storage.buckets.list` for `list_buckets`
- When impersonating: `roles/iam.serviceAccountTokenCreator` on that service account for the ADC principal

## 6. Series Placement

Series: util-series
Reason: home of the organization's MCP servers (bigquery-mcp, data-toolbox-mcp, splunk-mcp, etc.). It is neither an
interactive CLI client for one service (cli-series) nor a security-investigation lookup (cybersecurity-series).

## 7. External Platform Constraints

- S3 ListObjectsV2 / ListObjectVersions return at most 1,000 entries per page; GCS objects.list also caps page size. Both are walked with continuation tokens
- S3 objects in Glacier Flexible Retrieval / Deep Archive cannot be fetched with GetObject until restored; returned as a structured error (GCS Archive class is readable immediately but retrieval is charged)
- Requester Pays buckets are out of scope; the response when no payer header is sent is in the [Phase 1 measurements](work/phase1-measurement.md)
- GCS can return 404 for every call when ADC holds a stale `quota_project_id` (Vertex AI is unaffected); bucket-mcp sends no quota project, so it is unaffected
- S3 buckets belong to a region; a request to the wrong region is redirected or fails, so the bucket's region must be resolved
- Request charges on both clouds (list and get are billed per request) and egress; the default bounds also cap the cost of mistaken agent calls
- ADC is one file shared by every tool on the machine; narrowing its scopes breaks gem-agent and others

---

## Discussion Log

- **Motivation** (2026-12-15, user): for an agent to operate cloud storage through a CLI, the sandbox has to be able to read the credential files. Protecting them stops the CLI. Resolve the dilemma by splitting the access off into an MCP server
- **Risk summary**: who = the agent inside the sandbox; what it holds = only the right to call tools (no credential files, no tokens); what it newly gains = the contents of objects those credentials can read (the IAM scope)
- **Where control lives**: following the lesson of cloudflare-one-mcp (abandoned 2026-10-25), no tool-side gating such as a bucket allowlist; control by IAM and the runtime. Writable MCP registration files or config break the separation, so the README lists them as files the sandbox must protect
- **No presigned URLs**: they are bearer credentials usable outside the sandbox
- **Survey of official offerings**: GCS has Google's official remote MCP (which also writes and deletes). For S3, no AWS-official MCP that lists/gets general buckets was found (the awslabs one is for S3 Tables). Community servers are not compared, per organization policy
- **GCS built in-house too** (user's decision): same contract as S3, error handling owned here
- **Name**: bucket-mcp (alternatives were object-store-mcp and cloud-storage-mcp; the latter is easily confused with Google's product name)
- **Target runtimes**: Claude Code and nagent (gem-agent / lagent dropped)
- **No gzip decompression** (user's decision): the recommendation was to decompress; instead the agent downloads and decompresses locally
- **S3-compatible storage out of scope**: no counterpart to verify each product's differences against
- **Version listing included** (user's decision): `list_object_versions` is in v1
- **download does not overwrite by default**; allowed with `overwrite`. Default limit 1 GiB
- **GCP credentials: ADC + service-account impersonation**: an agent-only read principal without a key file on disk; service-account key files are not accepted
- **Service-account key files, reconsidered** (2026-12-16, the user's decision): accepting them was considered for machines without `gcloud` and for unattended use, and they stay out. Google Cloud needs a sign-in with `gcloud`
- **AWS credentials: a profile name in config**: key environment variables are not read (so the launching environment cannot change the principal)
- **Default bounds** as recommended (read 64 KiB / 1 MiB; lists 1,000 / 10,000 entries)
- **Test buckets** newly created in both AWS and GCP
- **Requester Pays out of scope**, refused with a structured error
- **The `doctor` command** (2026-12-16, proposed by the user): the design had left it out. Right after the release, the question came up of how to write a policy that limits a KMS permission to one bucket. Startup succeeds without credentials and S3's 403 does not tell its causes apart, so a mistake in the settings stays unknown until the first read. The decision was changed, so that it can be checked on the spot
- **`download_objects`, which saves many objects** (2026-12-18, raised by the user; v0.3.0): getting a period of something with many files, such as CloudFront logs, took very long. Measured, the work on S3 was 0.2 seconds per object, and the remaining 30 seconds or so were the model's generation and the approval review that every call needs ([measurements](work/phase6-measurement.md)). Nothing but fewer calls shortens that, so the server fetches them together
