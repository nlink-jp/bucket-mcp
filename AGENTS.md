# AGENTS.md — bucket-mcp

## Project summary

Read-only MCP server (stdio, Go, single binary) for Amazon S3 and Google Cloud
Storage. It exists so that an agent's sandbox can hide `~/.aws` and
`~/.config/gcloud`: this process runs outside the sandbox and is the only one
that reads them. One instance serves one S3 profile and one GCP principal.

Requirements `docs/ja/bucket-mcp-rfp.ja.md`, design `docs/ja/design.ja.md`,
plan `docs/ja/development-plan.ja.md` (Japanese is the source; `docs/en`
mirrors it). The current phase is in the plan.

## Build & test

```bash
make build           # → dist/bucket-mcp (signed on macOS); never `go build`
make test            # fake S3 and GCS over httptest; no credentials
make check           # vet + test + build
make vuln            # govulncheck per release platform
make live            # the built server against real buckets; skips a side that is not set up
```

`scripts/live/{s3,gcs}-setup.sh` make the real buckets and their read-only
principals, and `…-teardown.sh` remove them. They create cloud resources: run
them only when the operator says so. Names stay in `.live/`, which git ignores.

## Structure

```
main.go              cmd.Execute()
cmd/                 serve, doctor, --version; replaces os.Stdin and os.Stderr at start
internal/doctor/     what doctor checks and how it reports it
internal/config/     strict TOML, limits
internal/objuri/     s3:// and gs:// addresses, the key kept byte for byte
internal/toolerr/    error codes and their documented list
internal/textpage/   text or not, and cutting at character boundaries (pure)
internal/store/      what both providers share: types, continuation tokens, bounded lists, body reads
internal/gcsstore/   GCS over its JSON API; tokens from the user's ADC
internal/s3store/    S3 over the AWS SDK; one profile, region discovery
internal/save/       downloads into <work_dir>/bucket-mcp/, judged by pathguard; batch.go is download_objects' folder and index
internal/batch/      download_objects: the list, 16 fetches at a time, when to stop and where to go on
internal/tools/      the MCP tools and get_usage
internal/live/       the live test (build tag live)
internal/childtest/  runs a test in a child with a temporary HOME and no network
config.example.toml  template
```

## Gotchas

- `serve` and `doctor` make their providers with the same `openStores`. Keep it
  so: doctor is worth something only while it uses the principals serve uses.
- `os.Stdin` and `os.Stderr` are the null device in every command. Use the
  streams `cmd` keeps; `fmt.Fprintln(os.Stderr, …)` shows nothing.
- The AWS SDK fixes its default file paths when its package is initialised:
  `t.Setenv("HOME", …)` does not redirect them. Use `childtest.Home`.
- A profile's `endpoint_url` does not cover SSO and STS. A fake for them needs a
  `services` section, or the test reaches the real AWS (childtest blocks that).
- The SDK honours `aws.AnonymousCredentials` only when a client is made, not as
  an option of one call.
- The SDK reads any 200 as a list; what is not a list comes out empty. Both
  stores check that the answer names itself before believing it is empty.
- The SDK's reading of ListObjectVersions loses entries when versions and
  delete markers alternate, and ListObjectsV2's would too if S3 mixed keys and
  prefixes (service/s3 v1.119.0). `versions.go` parses the XML; `List` checks
  `KeyCount`. Pass `s.whole` to every list call: the SDK puts no limit on a
  body that stalls.
- S3's `Pin.Version` is set only when the caller named a version: sending the
  one Stat returned needs `s3:GetObjectVersion`.
- `batch` goes on by key, so everything it handles is one unbroken run from the
  start of the list, and what came of it is decided only after every fetch has
  ended (design §13.3, step 7). Its tests run on a fake clock (`testing/synctest`).
- `errors.Is` on two mcptool errors compares their codes. `store.IsOutOfOrder`
  is there because that refusal must be told from other `upstream_error`s.
- Errors from getting AWS credentials are marked and do not unwrap. Keep it so:
  the SDK would retry on what it finds inside, and their text can hold the
  output of `credential_process`.
