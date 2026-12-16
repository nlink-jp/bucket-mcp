# bucket-mcp — CLAUDE.md

Project-specific instructions for Claude Code.
Org conventions: https://github.com/nlink-jp/.github/blob/main/CONVENTIONS.md
Project summary, structure and gotchas: see `AGENTS.md`.

## Non-negotiable rules

- **Tests are mandatory** — a feature is not complete without tests.
- **Never `go build` directly** — always `make build` (outputs to `dist/`).
- **Docs in sync** — README.md and README.ja.md change in the same commit as
  the behaviour; docs/en and docs/ja stay mirrors (Japanese is the source).
- **Small, typed commits** — `feat:`, `fix:`, `test:`, `chore:`, `docs:`.
- **No bucket names, account or project ids, principals or tokens in the
  repo** — live tests read them from the environment.

## Project-specific rules

- **The design comes first.** Behaviour is decided in `docs/ja/design.ja.md`;
  correct the document and get it approved before code that differs from it.
- **Under `serve`, stdout is the JSON-RPC channel.** Nothing else may write to it.
- **Never pass on upstream, SDK or authentication-server text** — not in a
  result, not in a log. Codes and status only; messages are our own.
- **Never open real credentials in a test.** Tests that resolve credentials
  run in a child process whose HOME is a temporary directory.
- **Never accept charges**: no `RequestPayer`, `X-Goog-User-Project` or
  `userProject`, on any request.
- **No control that belongs elsewhere**: no bucket allowlist. IAM decides what
  can be read, the runtime decides what may be called.
