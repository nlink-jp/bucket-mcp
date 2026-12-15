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

**Not checked yet**: reading from a session inside a sandbox (needs registration in Claude Code and nagent), and reading a bucket with versioning enabled.
