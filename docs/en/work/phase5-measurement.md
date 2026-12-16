# Phase 5 measurements

> Date: 2026-12-16
> Subject: step 2 of the development plan's Phase 5. `scripts/live` made the buckets and principals

## GCS: a principal without the list permission, and an object that does not exist

The principal is a service account with `storage.objects.get` and without `storage.objects.list`
(`roles/storage.legacyObjectReader` on the bucket). The requests went to the JSON API with `curl`.

| Request | Answer |
|---|---|
| Metadata of an object that exists | 200 |
| Metadata of an object that does not exist | 404, reason `notFound` |
| Content of an object that does not exist (`alt=media`) | 404, with a body that is not JSON |
| List of objects | 403 |

A principal with the list permission (`roles/storage.objectViewer`) got the same 404 for the metadata of
an object that does not exist. S3 answers a principal without the list permission with a 403, which hides
whether the object exists. GCS does not hide it, so the message of a 403 does not say that the object may
not exist (detailed design §10.2).

## S3: a principal without `kms:Decrypt`

One customer-managed KMS key encrypts objects of two buckets, with an S3 Bucket Key and without. The principals are two
roles, both with `s3:GetObject` on both buckets. One has no KMS permission. The other has the README's policy:
`kms:Decrypt` limited to the first bucket with `kms:ViaService` and `kms:EncryptionContext:aws:s3:arn`. Measured with the aws
CLI. The two kinds of object gave the same results.

| Principal | Bucket | HeadObject | GetObject |
|---|---|---|---|
| No KMS permission | both | 200, `aws:kms` | 403 `AccessDenied` |
| The README's policy | first | 200, `aws:kms` | 200 |
| The README's policy | second | 200, `aws:kms` | 403 `AccessDenied` |

- As architecture §4.7 assumes, metadata does not need `kms:Decrypt`
- The README's policy does not open the content of another bucket that uses the same key
- HeadObject with `x-amz-checksum-mode: ENABLED` also answered 200 to the principal without `kms:Decrypt`. The answer has no
  checksum and does not say what is missing; the answer to the principal with the permission has it
- An object encrypted with the AWS managed key (`aws/s3`) could be read without `kms:Decrypt` by a principal of the same
  account

## The live test

`make live`. The server and `doctor`, as the same two roles, agreed with what the aws CLI could and could not read. For
refused content, `read_object`, `download_object` and `doctor` all named `kms:Decrypt`. On GCS, `doctor` as a principal without
the list permission could read content and gave only the list a NOTE. CMEK was not tried on the real service.
