# Phase 6 measurements: storing many objects

> Date: 2026-12-18
> Parent: [../development-plan.md](../development-plan.md)
> The Japanese version is the source.

The premises of the design of `download_objects` and the key range (v0.3.0). Measured against our own buckets (Tokyo region), reads
only. The subject is CloudFront standard logs: about 144 objects a day, about 1.8 KB each, 8,995 objects and 15.9 MB over 62 days.

## Where the time goes when objects are fetched one at a time

bucket-mcp's calls in the audit log of nagent, running on a local model.

| Stage | Time |
|---|---|
| The model writes the call | About 9 seconds (read from the records around it) |
| Automatic approval (two model calls) | Median 27 seconds (20 calls that the model alone decided); about 22 seconds at its fastest |
| From approval to result (the work on S3) | Median 0.19 seconds |

One object takes over 30 seconds, so a day's objects one at a time take over an hour. A faster server does not shorten that; only fewer calls
do. Lists had the same problem: in two sessions the model paged through the bucket from its beginning, 1,000 entries at a time,
instead of narrowing by date.

## How fast the server side is

| Measured | Result |
|---|---|
| `download_object`, 60 objects in turn | 4.6 seconds (median 71 ms) |
| `download_object`, 60 objects, 4 at a time | 0.87 seconds |
| HeadObject | About 20 ms. Connections are reused |
| GetObject alone, 150 objects, 1 at a time | 6.9 seconds (22 per second) |
| GetObject alone, 1,000 objects, 4 at a time | 11.0 seconds (91 per second) |
| GetObject alone, 1,000 objects, 16 at a time | 2.3 seconds (427 per second) |
| GetObject alone, 1,000 objects, 32 at a time | 1.0 second (1,005 per second) |
| Listing 8,995 objects | 1.5 seconds (including getting credentials) |

The GetObject rows send the list's ETag, with its quotes put back, in `If-Match`, and write nothing to disk. All 1,000 succeeded,
with the sizes the list gave.

## The start key of an S3 list

| Checked | Result |
|---|---|
| `StartAfter` with part of a key (`<ID>.2026-12-10`) | Starts at that day's first object |
| `StartAfter` with a key that exists | That key is not included (as documented) |
| A continuation token together with a different `StartAfter` | The token wins (not documented) |
| Order | Ascending by bytes over all 8,996 objects |
| Walking to the end 700 at a time, with the last key as `StartAfter` | The same 8,996 objects as with tokens (one was added meanwhile) |

## Characters a file name cannot hold (macOS 27.3, APFS)

Of 203,878 code points tried in a file name, control and format characters left out, 50,026 (U+0378 and U+FFFF among them) were refused
with "illegal byte sequence". `download_object`'s name check (detailed design §9.1) lets them through.

## Checked in documentation

- An S3 list is ordered by the keys' UTF-8 bytes (the page on object keys)
- GCS's `startOffset` includes the name and `endOffset` does not. The order is lexicographic by name (objects.list)
- nagent's limit on a call is 60 seconds by default, and a server that exceeds it is stopped (nagent's manual). Claude Code's default is
  about 28 hours (Claude Code's documentation)
- Claude Code loads a `CLAUDE.md` in a lower directory as instructions once it reads a file in that directory (Claude Code's documentation)

## `download_objects` as implemented (S3)

From the same bucket (8,998 objects by then), with the built server. Every time the count and the keys matched the aws CLI's list, every
file's MD5 matched the list's ETag, and its sha256 the index. No failures. The logs were deleted afterwards.

| Range | Objects | Calls | Time |
|---|---|---|---|
| One day | 134 | 1 | 0.36 seconds (the first call after starting: 1.2, with getting credentials) |
| One week | 984 | 1 | 3.1 seconds |
| Everything | 8,998 | 1 | 27 seconds |
| Everything, 2,500 at a time | 8,998 | 4 | 22 seconds in all |

## Not measured

- The transfer speed of large objects. The largest in the buckets at hand was 0.6 MB
- What GCS's `startOffset` and `endOffset` do in practice. To be measured with test buckets (development plan, Phase 6)
