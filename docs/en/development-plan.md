# Development plan: bucket-mcp

> Date: 2026-12-15
> Status: Approved (2026-12-16). Phase 5 was approved the same day. Phase 6 was approved on 2026-12-18
> Parents: [bucket-mcp-rfp.md](bucket-mcp-rfp.md), [architecture.md](architecture.md), [design.md](design.md)
> The Japanese version is the source.

Each phase's completion criteria are met before the next begins. Tests go into the same commit as the code, and
`go test -race ./...` passes before each commit. A design change is made in the documents and approved first.

## Phase 0: Measure the premise (done)

[work/phase0-measurement.md](work/phase0-measurement.md).

## Phase 1: Design (done, 2026-12-16)

- Write the architecture, detailed design and development plan in Japanese and English
- Independent verification: one pass against the RFP and the organization's records, and one more over the fix diff. It
  stops there
- **Done when**: the design is approved, including the changes in architecture §6, and the approved changes are in the RFP

## Phase 2: Core (done, 2026-12-16)

1. Scaffold (CONVENTIONS Phase 2, Go). `_wip/bucket-mcp` becomes a git repository
2. `config`, `objuri`, `toolerr`, `textpage` (components that do not touch upstream)
3. `store` with continuation tokens, and the function that collects lists
4. `gcsstore`: ADC, `ListBuckets`, `List`, `Stat`, `Open`
5. `s3store`: credentials, region, the same four operations
6. Tools: `list_buckets`, `list_objects`, `stat_object`, `read_object`, `get_usage`

**Done when**:
- The rows of detailed design §11 are tests, except those for `save`, concurrent downloads, versions and impersonation
- `make build` and `make vuln` pass
- Registered in Claude Code and nagent, a session whose sandbox cannot read the credentials can list and read our own
  buckets

Steps 4 and 5 can be reviewed independently.

## Phase 3: Features (done, 2026-12-16)

1. `list_object_versions` and the `version` argument
2. `save` and `download_object`
3. Service-account impersonation
4. Create the test buckets and read-only principals (**the operator's work**: creation and IAM settings in AWS and GCP;
   we prepare the steps)
5. Live E2E

**Done when**:
- Every row of detailed design §11 is a test
- The live E2E passes on both providers and answers the unmeasured items of architecture §7. Where an answer differs
  from the design, the documents are corrected and approved

## Phase 4: Release (done, 2026-12-16, v0.1.0)

1. README and README.ja.md, including:
   - How to create a read-only principal (an AWS policy; a GCP service account and impersonation)
   - Registration examples for Claude Code and nagent. For Claude Code, next to them, the settings that hide the
     credentials (`sandbox.filesystem.denyRead` and `permissions.deny`). For nagent, that a one-shot run under read-only needs
     `--writable` and `--allow`, and that large downloads need a longer `call_timeout_sec` (60 seconds by default)
   - What the sandbox must not be able to write (the list in architecture §5)
   - What to weigh before allowing `download_object` without confirmation
   - The environment variables that are ignored, and the profiles that do not work (`credential_source`, and a
     `credential_process` that asks for terminal input)
   - The files that can remain after the process is killed (`.part` and 0-byte files)
   - The environments it was checked on. Windows is released but not checked on a real machine
2. CHANGELOG, AGENTS.md, CLAUDE.md
3. Independent verification: one pass against the detailed design, and one more over the fix diff (both done on
   2026-12-16: nothing high, and only low findings in the second; all are fixed)
4. Release (CONVENTIONS §Release Checklist), integration into util-series, org profile, mcp-tactics follow-up (including
   that reading someone else's bucket shows in their log), feeding knowledge back

**Done when**: it is published and `check-org.sh` passes.

## Phase 5: doctor (done, 2026-12-16, v0.2.0)

1. Design (architecture §3.5 and §4.7, detailed design §5.3 and §12). Independent verification: one pass, and one more over
   the fix diff. It stops there
2. Measure: in S3, what HeadObject and GetObject answer to a principal without `kms:Decrypt`; in GCS, what a principal
   without `storage.objects.list` is told about an object that does not exist (if it is a 403, the message also says, as S3's
   does, that the object may not exist). Two buckets, a role and a customer-managed KMS key in S3, and a bucket and a service
   account in GCS, are created (**after the operator's consent**; a key disappears no sooner than 7 days after its
   deletion is scheduled). The result goes to `docs/{ja,en}/work/`. If HeadObject is refused too, architecture §4.7 is
   corrected and approved
3. Recognizing KMS in `s3store` and `gcsstore`, and the text of the error table
4. `Credentials` in `s3store` and `gcsstore`, `internal/doctor`, `cmd/doctor`
5. Live E2E (detailed design §11). GCS uses the bucket made in step 2. CMEK is tested only with the fake server
6. README and README.ja.md: how to use `doctor` (in one's own terminal; an agent's shell does not give a true result; a server
   registered with `--config` needs the same `--config`), and an
   example policy that limits KMS to one bucket. CHANGELOG, AGENTS.md, CLAUDE.md ("stdout is the JSON-RPC channel" becomes a
   rule about `serve`)
7. Independent verification (of the implementation: one pass, and one over the fix diff), release, checking whether
   mcp-tactics has to follow, deleting the test resources

Steps 3 and 4 can be reviewed independently.

**Done when**: every v0.2.0 row of detailed design §11 is a test, the E2E passes, v0.2.0 is published and `check-org.sh`
passes.

## Phase 6: Storing many objects (v0.3.0)

1. Design (architecture §3.6 and §4.8–§4.11, detailed design §3, §4, §7, §9.3 and §13). Independent verification: one pass against the RFP and the
   organization's records, and one over the fix diff. Then it ends (both done on 2026-12-18)
2. Measure: what GCS's `startOffset` and `endOffset` do in practice (a key on the edge, part of a key, together with a continuation token), and a list's
   `crc32c` and `kmsKeyName`. Make test buckets and read-only principals on S3 and GCS (`scripts/live`; **get the operator's consent first**).
   The results are added to [work/phase6-measurement.md](work/phase6-measurement.md). If they differ from the design, correct the documents and get them approved
3. The key range: `objuri`, `store`, both providers' `List`, the arguments and description of `list_objects`
4. `save`'s folder and index (§9.3)
5. `internal/batch` and `download_objects`, the two limits in the config, `get_usage`
6. Live E2E: put 1,200 small objects on both providers (with the same name at different levels, keys with special characters, folder objects,
   0 bytes, one above 64 MiB and one in an S3 archive class), and compare the list of a range and the saved files with the aws CLI's and gcloud storage's
   lists, sizes and sha256. From Claude Code and nagent, fetch one day of CloudFront logs
7. README and README.ja.md (examples, the folder and the index, what can remain after a kill, what to weigh before allowing `download_objects` without
   a prompt, and not setting nagent's `call_timeout_sec` below 60 seconds). CHANGELOG, AGENTS.md, `config.example.toml`
8. Independent verification (of the implementation against the detailed design: one pass, and one over the fix diff), release, checking whether mcp-tactics has to
   follow, deleting the test resources

Steps 3 and 4 can be reviewed independently. Steps 3 to 5 were implemented before step 2, which needs the test resources (2026-12-18). If step 2 shows a difference from the design, the documents and the code are corrected before the release.

**Done when**:
- Every v0.3.0 row of detailed design §11 is a test, and the E2E passes on both providers
- 1,000 small objects are saved by one call within 10 seconds (S3 in the Tokyo region, from the operator's line)
- v0.3.0 is published and `check-org.sh` passes

## Where the operator's work is needed

| When | What |
|---|---|
| Approval of Phase 1 | Whether to accept the changes in architecture §6 |
| Before the end of Phase 2 | `aws sso login` (the session has expired) |
| Phase 3, step 4 | Creating the test buckets and principals |
| After Phase 4 | Reviewing the Claude Code settings against the README's example |
| Phase 5, step 1 | Approval of `doctor`'s design |
| Phase 5, step 2 | Consent to creating the test buckets, role, KMS key and service account; `aws sso login` |
| Phase 6, step 1 | Approval of the design of `download_objects` |
| Phase 6, step 2 | Consent to creating the test buckets and principals; `aws sso login`; ADC for GCP |
