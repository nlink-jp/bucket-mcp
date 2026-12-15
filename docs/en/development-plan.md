# Development plan: bucket-mcp

> Date: 2026-12-15
> Status: Approved (2026-12-16)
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

## Phase 4: Release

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

## Where the operator's work is needed

| When | What |
|---|---|
| Approval of Phase 1 | Whether to accept the changes in architecture §6 |
| Before the end of Phase 2 | `aws sso login` (the session has expired) |
| Phase 3, step 4 | Creating the test buckets and principals |
| After Phase 4 | Reviewing the Claude Code settings against the README's example |
