# Phase 2 check against the real services

> Performed: 2026-12-16
> Scope: the built `bucket-mcp serve`, driven over stdio, reading the real S3 and GCS
> The Japanese version is the source.

Read-only, and nothing that accepts charges was sent. For our own buckets only counts were looked at.

| Checked | S3 | GCS |
|---|---|---|
| sha256 of a public bucket's text, read in several pages and joined | Same as anonymous `curl` (29,587 bytes, 6 pages) | Same as anonymous `curl` (117,255 bytes, 6 pages) |
| A public bucket's list, joined through continuation tokens | Same as the aws CLI (265 entries, 4 calls) | Same as anonymous `curl` (14 entries) |
| A compressed object | `compressed` | `compressed` |
| A binary object | Not done | `not_text` |
| An object that does not exist | `not_found`, `what: object` | `not_found`, `what: unknown` |
| A bucket that does not exist | `not_found`, `what: bucket` | Not done |
| A Requester Pays bucket | `access_denied` | Measured in Phase 1 |
| Listing our own buckets | Same as the aws CLI; every bucket could be listed inside | Succeeded |
| An expired sign-in | `auth_error`, `reason: expired` (refreshing SSO gave `InvalidGrantException`) | Not done |

## From a session inside a sandbox

bucket-mcp, registered in the operator's settings, was used from one-shot runs (`-p`). The settings that hide the
credentials were given to those runs only.

| Checked | Claude Code 2.1.345 (`sandbox.enabled`, `denyRead` on `~/.aws` and `~/.config/gcloud`) | nagent v0.16.0 (`--writable --allow 'mcp__bucket-mcp__*'`) |
|---|---|---|
| Opening the credentials from the shell | `Operation not permitted` for both files; the control, `~/.zshrc`, opened | Measured in Phase 0 (the rule layer refuses) |
| `list_buckets` (S3 and GCS) | Both succeeded | Both succeeded |
| `read_object` (a public S3 bucket) | Succeeded | Succeeded |

**Where the registered binary lives**: not where an agent's sandbox can write, such as the `dist/` of a repository being
worked on. A replaced binary would run outside the sandbox, with the credentials.

## Reading a bucket with versioning enabled

The first 200 bytes of an object in each of four public buckets were read without naming a version. "Before" sent the
versionId that `Stat` returned with `Open`; "after" does not (design §5.3).

| Bucket | Anonymous GET naming the version | Before | After |
|---|---|---|---|
| `openneuro.org`, `1000genomes` | Not measured | Read | Read |
| `fcp-indi`, `covid19-lake` | 403 | `access_denied` (`s3:GetObjectVersion`) | Read |

After the change, the content of all four is the same as anonymous `curl`.
