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

Not measured yet.
