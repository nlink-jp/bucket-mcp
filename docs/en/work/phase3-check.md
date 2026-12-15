# Phase 3 check: the live test against test buckets

> Date: 2026-12-16
> What ran: `make live` (`internal/live`). `scripts/live` made the bucket and the principal

The server was the built binary, over stdio. What is right was taken from the aws CLI, gcloud storage
and the JSON API (`curl`), acting as the same principal.

## S3

The principal is a role that may only list and read the test bucket and list bucket names. It was assumed through a
profile's `role_arn` and `source_profile`.

| Checked | Result |
|---|---|
| The list of the 11 current objects, 1, 2, 3, 7 and 1,000 at a time, joined | Each equals the keys that were made, in order. They include keys with `?`, `#`, `%25`, `+`, spaces, Japanese and `//`, and one that ends in `/` |
| The list of the 16 versions (2 of them delete markers), 1, 2, 3, 5 and 1,000 at a time | The same set as the aws CLI, and the same order at every size |
| The order for an object with a delete marker in the middle | S3 answers version, delete marker, version, version: an order in which the SDK's reading loses one (design §5.3) |
| Downloading every version (except the archived one) | SHA-256 and size equal what the aws CLI fetched. Includes 9 MiB sent in parts, 0 bytes, gzip and SSE-KMS |
| `read_object` | Read Japanese text over several pages, 0 bytes, and the special keys. gzip is `compressed`, binary is `not_text` |
| The archive class (GLACIER) | `stat_object` works and says `storage_class: GLACIER`. `read_object` and `download_object` are `archived` |
| A deleted object, and a delete marker's version | `not_found`, with `details.delete_marker: true` |
| A version of the wrong form | `invalid_arguments` |
| The kind of encryption | `sse-s3`, `sse-kms` |
| Writing as the same principal | S3 refused with `AccessDenied` |

## GCS

The principal is a service account with only `roles/storage.objectViewer` on the test bucket. The server acted as it
from the user's ADC, through `impersonate_service_account`.

| Checked | Result |
|---|---|
| The list of the 10 current objects, 1, 2, 3, 7 and 1,000 at a time, joined | Each equals the keys that were made, in order. The special keys are those of S3 |
| The list of the 13 versions (3 of them not current), 1, 2, 3, 5 and 1,000 at a time | The same set as gcloud storage, and the same order at every size |
| Downloading every version | SHA-256 and size equal what the JSON API returned. Includes 9 MiB, 0 bytes, gzip (not decompressed) and the archive class |
| `read_object` | Read Japanese text over several pages, 0 bytes, and the special keys. gzip is `compressed`, binary is `not_text` |
| The archive class (ARCHIVE) | Reads as any other class |
| A deleted object | `not_found` |
| Listing buckets | `access_denied` with `required_permission: storage.buckets.list`, which the account does not have |
| Writing as the same principal | GCS refused it for want of `storage.objects.create` |

## Linux

The tests of `make test` all pass in a Linux container without a network (golang:1.26, as an ordinary user). No real
bucket was read there.

## Not checked

- Running on Windows
- Reading real buckets on Linux
- Versions, downloads and impersonation from an agent's session. The test program checked these over stdio
- GCS when the sign-in has expired (checked against a mock token service only)
