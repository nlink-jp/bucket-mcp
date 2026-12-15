# Phase 1 measurements: upstream behaviour the design rests on

> Performed: 2026-12-15
> Scope: the three items RFP §4 Phase 1 says to decide or measure during design
> The Japanese version is the source.

Every measurement was read-only, and no header that accepts charges was sent. Our own project ID, bucket names and
principal are not recorded.

## The S3 dependency

Go 1.27.5, `config` v1.34.0, `service/s3` v1.119.0.

| Configuration | Modules linked | Binary (`-s -w`, darwin/arm64) |
|---|---|---|
| `config` + `service/s3` | 18 | 10.3 MB |
| `config` + signing only (`aws/signer/v4`) | 14 | 9.3 MB |

All are `github.com/aws/` modules; there is no third-party one. `govulncheck` found nothing (first configuration).

Confirmed in the SDK source:
- A profile given in code takes priority over the key environment variables. But if the profile defines no credentials,
  the SDK goes on to container credentials (`AWS_CONTAINER_CREDENTIALS_*`) and then to EC2 metadata
- `credential_process` is a child process that inherits the parent's environment. It is limited to one minute, but the SDK
  waits longer when a grandchild holds stdout (measured in the independent verification: 6 seconds to return with a limit
  of 1 second)
- Refreshing an SSO token rewrites the cache file

Checked with a dummy `credential_process` in a dummy config file (2026-12-16):

| Checked | As is | `os.Stdin` and `os.Stderr` replaced with the null device |
|---|---|---|
| Bytes left for the parent after the child reads all of stdin | 0 (the child takes the MCP requests) | All of them |
| The child's stderr | Appears on the parent's stderr | Does not appear |
| Fetching credentials | Succeeds | Succeeds |

`credential_process` also runs when written in `~/.aws/credentials` (measured in the independent verification).

## S3: the bucket's region (anonymous HEAD)

| Asked | Bucket | Answer | `x-amz-bucket-region` |
|---|---|---|---|
| us-east-1 | A public bucket in us-east-1 | 200 | us-east-1 |
| us-east-1 | A bucket in eu-central-1 | 301 | eu-central-1 |
| eu-west-1 | A bucket in eu-central-1 | 301 | eu-central-1 |
| us-east-1 | A Requester Pays bucket | 403 | us-east-1 |
| us-east-1 | A name that does not exist | 404 | none |

## Requester Pays without the charge header

| Request | Answer |
|---|---|
| S3, anonymous list | 403 `AccessDenied`; the message points out that the caller is anonymous |
| S3, authenticated list and metadata (2026-12-16) | 403 `AccessDenied`, message "Access Denied" only; it cannot be told from a missing permission |
| GCS, authenticated `objects.list` | 400, JSON, `reason: "required"`, message "Bucket is a requester pays bucket but no user project provided." |
| GCS, authenticated `alt=media` | 400, `text/html`, the same message only (no reason code) |

The GCS documentation names the reason `userProjectMissing`; the real one was `required`. Both are treated alike.

## GCS: the quota-project header

- Documentation: the project named in the header is charged for the request, even for buckets that are not Requester Pays
  (https://docs.cloud.google.com/storage/docs/requester-pays ,
  https://docs.cloud.google.com/storage/docs/json_api/v1/parameters )
- Measured: without the header, `buckets.list` and `objects.list` with the operator's ADC (`authorized_user`) return 200
- Measured: `generateAccessToken` for a service account that does not exist returns 404 with or without the header. It
  did not ask for a quota project

## GCS: errors and ranges of content requests

- A missing object: the metadata request returns 404 as JSON (`notFound`), `alt=media` returns 404 as `text/html`
- A range (`bytes=0-9`) returns 206 with `content-range`. A range past the end returns 416 as `text/html`

## What EDR can see around credentials

Summarised in the table in [architecture.md §5](../architecture.md).
