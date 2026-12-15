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
```

## Structure

```
main.go              cmd.Execute()
cmd/                 serve, --version; replaces os.Stdin and os.Stderr at start
internal/config/     strict TOML, limits
internal/objuri/     s3:// and gs:// addresses, the key kept byte for byte
internal/toolerr/    error codes and their documented list
internal/textpage/   text or not, and cutting at character boundaries (pure)
config.example.toml  template
```

## Gotchas

- `os.Stdin` and `os.Stderr` are the null device while serving. Use the
  streams `cmd` keeps; `fmt.Fprintln(os.Stderr, …)` shows nothing.
- The AWS SDK fixes its default file paths when its package is initialised:
  `t.Setenv("HOME", …)` does not redirect them.
