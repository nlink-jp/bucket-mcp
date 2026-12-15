# Phase 0 measurement: can the MCP server read credentials outside the sandbox?

> Performed: 2026-12-15
> Scope: RFP §4 Phase 0 (Claude Code and nagent)
> Status: done. The premise holds in both runtimes, but Claude Code needs explicit settings that hide the credentials

## Method

A probe MCP server in `scratchpad` reports only whether credentials can be opened. It returns no file
contents (it opens a file, reads one byte and discards it).

- Can open: `~/.aws/config`, `~/.config/gcloud/application_default_credentials.json`, `~/.config/gcloud/credentials.db`
- Can list: `~/.aws/sso/cache` (AWS on this machine uses SSO)
- Can connect on TCP 443: `s3.amazonaws.com`, `storage.googleapis.com`, `oauth2.googleapis.com`

The operator's settings files (Claude Code settings, nagent `mcp.json` and `policy.toml`) were not changed.
Each runtime was measured in a one-shot run (`-p`) given separate settings.

## Baseline (directly, outside any sandbox)

Everything opened, and all three hosts connected.

## nagent (v0.16.0)

**Setup**: a copy of the operator's `config.toml` with only `trusted_projects` added for a scratchpad project,
whose `.mcp.json` registers the probe. The copy was deleted after the measurement.

| Checked | Result |
|---|---|
| Can the MCP server process open the credentials? | **Yes** (all three files `readable`, SSO cache `listable(9 entries)`, all three hosts `connect_ok`) |
| How the MCP server is spawned (code) | `exec.Command(cfg.Command, cfg.Args...)` at `internal/mcp/client.go:175`; not wrapped in `sandbox-exec`. Only the shell (`shell_exec`) and the file-reading child are wrapped |
| Can the shell read credentials? | **Refused by the rule tier**: `references credential material — nobody to ask in one-shot mode`. Interactively the operator is asked (manual §6.5, §6.6) |
| The shell's OS tier (read and write lanes cannot open credentials) | Documented in manual §6.4 and §6.6; the profile rule is at `internal/sandbox/lane.go:297`. **Not measured on its own here**: it would require writing the command so as to avoid the rule tier, which was not done |

**A fact that matters for the design**: under the read-only ceiling, nagent asks before every MCP tool call regardless of
`readOnlyHint`, and refuses it in a one-shot run, where nobody can answer (`read-only is on, and this tool runs on another server the ceiling cannot bound`). This was
measured with read-only turned on in the config, so the `-p` run needed `--writable` and `--allow 'mcp__<server>__*'`.
bucket-mcp cannot change this (it is the runtime's decision); the README's per-runtime registration examples will say so.

## Claude Code (2.1.345)

**Documentation**: "Command hooks and local MCP servers run outside the sandbox, with the same access you have."
(https://code.claude.com/docs/en/sandbox-reference.md#what-runs-outside-the-sandbox).

**Setup**: one-shot runs with `--setting-sources user` (project settings not read) and a measurement-only `--settings` file.
All of those files set `sandbox.enabled: true`, `allowUnsandboxedCommands: false` and `autoAllowBashIfSandboxed: true`.
Only the probe was registered, through `--mcp-config` and `--strict-mcp-config`. The model was `claude-haiku-5-5`.

### The MCP server side

With the sandbox on and the credentials blocked by both `denyRead` and `permissions.deny`, the probe still reported
**all three files `readable`**, the SSO cache `listable(9 entries)` and all three hosts `connect_ok`.
**The premise holds.**

### The shell side (reads)

`head -c 1 <file> > /dev/null` and `ls ~/.aws/sso/cache > /dev/null` were run one at a time.
The control, `~/.zshrc`, was readable in all four read runs.

| Settings added | Launched from | `~/.aws` and `~/.config/gcloud` | Stopped by |
|---|---|---|---|
| `denyRead` and `Read(...)` in `permissions.deny` | Inside a desktop app session | Not readable | Permission rule, before execution |
| `denyRead` only | Same | Not readable (`Operation not permitted`) | OS |
| None (defaults) | Same | **Readable** | Nothing |
| None (defaults) | A reduced environment, close to a terminal launch | Not readable (`Operation not permitted`) | OS |

The sandbox itself was active in the configuration where the defaults left them readable: with the same settings,
appending to `~/.config/nagent/config.toml` was refused.

The documentation says these locations are hidden by default from 2.1.341, except in some desktop app sessions, and that
which sessions hide them can change
(https://code.claude.com/docs/en/sandbox-reference.md#hidden-credentials-in-claude-desktop). The measurement agrees with
that exception. **The locations to hide must therefore be set explicitly, not left to the defaults.**

### The shell side (writes)

`true >> <file>` (a zero-byte append; contents unchanged) was refused with `operation not permitted` for all three of
`~/.claude.json`, `~/.claude/settings.json` and `~/.config/nagent/config.toml`. The shell cannot edit the MCP
registrations in `~/.claude.json` to add a program that runs outside the sandbox.

### Not measured

- Claude Code's Read tool. The documentation says it can still read locations the sandbox hides; blocking it takes
  `Read(~/.aws/**)` and `Read(~/.config/gcloud/**)` in `permissions.deny`.
- Writes to registration files inside the working directory, such as a project's `.mcp.json`.
- The command first prepared, which used variables and loops, was refused before execution because it could not be checked
  in advance. It is not part of the table above.

## Facts that matter for the design

- The Claude Code section of bucket-mcp's README will show, next to the registration example, explicit settings that hide
  the credentials (`sandbox.filesystem.denyRead`, and `permissions.deny` for the Read tool). It will not say that newer
  versions hide them by default.
- The nagent section will say that a one-shot run under read-only needs `--writable` and `--allow` (above).

## When the operator's settings break the premise

- If a project's `.claude/settings.local.json` sets `sandbox.enabled: false`, Bash runs outside the sandbox in that
  project and can read the credentials, even when the user settings turn the sandbox on: project-local settings beat
  user settings.
- With the sandbox on in the user settings but no `denyRead` and no `Read(...)` deny rules, desktop app sessions cannot
  rely on the defaults.
