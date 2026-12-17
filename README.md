# bucket-mcp

A read-only MCP server for Amazon S3 and Google Cloud Storage. It lets an
agent list and read objects while the agent's sandbox keeps the cloud
credential files closed: this server, running outside the sandbox, is the only
process that opens them.

[日本語版](README.ja.md)

## Tools

| Tool | What it does |
|---|---|
| `list_buckets` | Buckets of the configured AWS account or Google Cloud project |
| `list_objects` | Objects under a prefix, one level at a time or all, or only those in a range of keys |
| `list_object_versions` | Every version under a prefix, deleted ones included |
| `stat_object` | One object's metadata |
| `read_object` | An object's UTF-8 text, a page at a time |
| `download_object` | One object, as it is, into `<work_dir>/bucket-mcp/` |
| `download_objects` | Many objects in one call, into a new folder there ([how](#many-objects-at-once)) |
| `get_usage` | The full reference and the error table |

Objects are named `s3://bucket/key` and `gs://bucket/key`; the key is taken
byte for byte, with no escaping. `stat_object`, `read_object` and
`download_object` take a `version`. `read_object` refuses compressed and binary
objects; download those. An S3 object in Glacier Flexible Retrieval or Deep
Archive must be restored first; this server does not restore it. Requester Pays
buckets are refused. Reading your own buckets costs what the provider charges for
requests, transfer and retrieval.

There is no tool that writes, deletes, or makes a signed URL, and no list of
allowed buckets: what can be read is decided by the permissions of the
principal you configure.

## Many objects at once

Every call costs an agent far more time than the download itself: on a local
model with automatic approval we measured about 30 seconds a call, of which 0.2
were S3. So a period of logs is one call, not one per file:

```json
{
  "uri": "s3://example-logs/E1ABC.",
  "key_after": "E1ABC.2026-12-16",
  "key_before": "E1ABC.2026-12-18",
  "work_dir": "/path/to/your/session"
}
```

takes two days of CloudFront logs. Both ends are keys, or beginnings of them;
neither is included. Only names are compared, so this works where the time is in
the key, from the year down.

- The files go into `bucket-mcp/batch-<time>-<random>/`, named
  `000001-<end of the key>` in the order of the keys. The server picks the names:
  a key can be chosen by whoever writes to the bucket, and a file called
  `CLAUDE.md` is read as instructions by some agents.
- `batch-….jsonl` beside the folder has a line per object: its file, key, size,
  time and SHA-256, or why it failed.
- A call takes at most 10,000 objects and 1 GiB (`batch_max_objects`,
  `batch_max_bytes`) and about 40 seconds, and says how to go on if more remains.
- One object's failure does not stop the others. Objects above 64 MiB are listed
  as failures: take those with `download_object`.

## Install

```bash
brew install nlink-jp/tap/bucket-mcp
```

Or unpack the archive for your platform from the releases page. Building from
source: `make build` (→ `dist/bucket-mcp`).

Keep the binary where the agent's sandbox cannot write; see
[What the sandbox must not write](#what-the-sandbox-must-not-write).

## Configuration

Copy [config.example.toml](config.example.toml) to
`~/.config/bucket-mcp/config.toml`. It names an AWS profile, a Google Cloud
project, or both; it holds no credentials.

```toml
[aws]
profile = "example-readonly"

[gcp]
project = "example-project"
```

The server runs neither `aws` nor `gcloud`; it reads the credential files itself. A CLI is needed only
to sign in.

- **AWS with SSO**: `aws sso login --profile <the profile you sign in to>`
- **AWS with an access key**: no `aws` needed. Write this in `~/.aws/credentials` (with `chmod 600`)

  ```ini
  [example-readonly]
  aws_access_key_id = <access key id>
  aws_secret_access_key = <secret access key>
  ```

- **Google Cloud**: `gcloud auth application-default login`. Making this file (ADC) takes `gcloud`

After signing in again there is no need to restart the server.

**Running unattended** (nagent's worker, for example): when an SSO session ends, nothing works until a
person signs in again. Name a profile in `profile` that needs no sign-in, such as the access key of an
IAM user with only the policy in the next section, or the `credential_process` of IAM Roles Anywhere.
Google Cloud keeps working on the one sign-in, unless your organisation makes sign-ins expire.

**Ignored**: `AWS_*` variables and `GOOGLE_APPLICATION_CREDENTIALS`. The account
is the one the config names, whatever environment the agent was started in.

**Not supported**: profiles that use `credential_source`; a
`credential_process` that asks something on the terminal; service account key
files, and any ADC other than your own user sign-in.

One instance serves one AWS profile and one Google Cloud principal. For another
account, register the server again under another name with
`serve --config <file>` ([how to write it](#register-another-account)).

## A principal that can only read

The server runs with everything the configured principal may do, and reads
whatever it may read. Give it one that can read only what the agent should see.

**AWS**: a role or user with this policy, and a profile for it.

```json
{
  "Version": "2012-10-17",
  "Statement": [
    { "Effect": "Allow", "Action": "s3:ListAllMyBuckets", "Resource": "*" },
    { "Effect": "Allow", "Action": ["s3:ListBucket", "s3:ListBucketVersions"],
      "Resource": "arn:aws:s3:::example-bucket" },
    { "Effect": "Allow", "Action": ["s3:GetObject", "s3:GetObjectVersion"],
      "Resource": "arn:aws:s3:::example-bucket/*" }
  ]
}
```

`s3:ListAllMyBuckets` is for `list_buckets`; `s3:ListBucketVersions` and
`s3:GetObjectVersion` are for versions. Leave out what you do not need.

Objects encrypted with your own KMS key also need `kms:Decrypt` on that key. This
statement, added to the policy above, allows it for this bucket's objects only,
even when the key encrypts other things too:

```json
{
  "Effect": "Allow",
  "Action": "kms:Decrypt",
  "Resource": "arn:aws:kms:ap-northeast-1:<account id>:key/<key id>",
  "Condition": {
    "StringEquals": { "kms:ViaService": "s3.ap-northeast-1.amazonaws.com" },
    "StringLike": { "kms:EncryptionContext:aws:s3:arn": [
      "arn:aws:s3:::example-bucket", "arn:aws:s3:::example-bucket/*"
    ] }
  }
}
```

The region is the bucket's, and the key is named by its id, not by an alias. Both
bucket ARNs are needed: S3 uses the first for objects stored with an S3 Bucket
Key, the second for the others. The key's own policy must also let IAM policies of
its account decide, as a key made in the console does; for a key of another
account, its policy must allow your account or your principal.

To reach the role from a profile you already sign in to:

```ini
[profile example-readonly]
role_arn = arn:aws:iam::<account id>:role/<role name>
source_profile = <the profile you sign in to>
region = ap-northeast-1
```

The role's trust policy must allow the principal you sign in as to call
`sts:AssumeRole`; from another account, that principal needs the permission too.

**Google Cloud**: a service account that can read the bucket, and which you may
act as. The console can make them too.

```bash
gcloud iam service-accounts create bucket-reader --project=example-project
```

```bash
gcloud storage buckets add-iam-policy-binding gs://example-bucket --member="serviceAccount:<its email address>" --role=roles/storage.objectViewer
```

```bash
gcloud iam service-accounts add-iam-policy-binding "<its email address>" --project=example-project --member="user:<your email address>" --role=roles/iam.serviceAccountTokenCreator
```

```bash
gcloud services enable iamcredentials.googleapis.com --project=example-project
```

Then set `impersonate_service_account` in the config. Without it the server
acts as you. `list_buckets` also needs `storage.buckets.list` on the project,
which `roles/storage.objectViewer` does not hold and `roles/storage.bucketViewer`
does.

## Check the setup

```bash
bucket-mcp doctor s3://example-bucket/path/to/object gs://example-bucket/path/to/object
```

`doctor` gets the credentials the config names and reads each address with them,
the way the server does, and names the permission that is missing. It only
reads: of an object, the first byte, which it does not show.

- Run it in your own terminal. In an agent's shell the sandbox hides the
  credentials, so it fails there although the server works.
- For a server registered with `--config`, pass the same `--config`.
- Give an object's address to check that content can be read. A bucket alone, or
  an address that ends in `/`, is only listed.
- `[FAIL]` is something to fix, and makes the exit code 1. `[NOTE]` costs only
  the tools or the argument it names, or tells of environment variables that are
  ignored. `[SKIP]` was not checked.

It does not look at how the server is registered. An agent may also start the
server with another `PATH` or proxy than your terminal has.

## Register it

Use the binary's absolute path (`which bucket-mcp`).

### Claude Code

```bash
claude mcp add -s user bucket-mcp -- /opt/homebrew/bin/bucket-mcp serve
```

Claude Code runs MCP servers outside its sandbox, so this works with the
credential files hidden. Hide them yourself: depending on how a session was
started, they may be readable by default. In `~/.claude/settings.json`:

```json
{
  "sandbox": {
    "enabled": true,
    "failIfUnavailable": true,
    "allowUnsandboxedCommands": false,
    "filesystem": {
      "denyRead": ["~/.aws", "~/.config/gcloud"],
      "denyWrite": ["~/.aws", "~/.config/gcloud", "~/.config/bucket-mcp"]
    }
  },
  "permissions": {
    "deny": [
      "Read(~/.aws/**)", "Read(~/.config/gcloud/**)",
      "Edit(~/.aws/**)", "Edit(~/.config/gcloud/**)", "Edit(~/.config/bucket-mcp/**)"
    ]
  }
}
```

`permissions.deny` covers the Read and Edit tools, which run outside the sandbox;
`sandbox.filesystem` covers shell commands. With `allowUnsandboxedCommands` left
at its default, a command the sandbox blocked may be run again outside it, where
the files are readable; with `failIfUnavailable` left at its default, commands
run without a sandbox when it cannot start. A project's own settings take
priority over these, so in a project that sets `sandbox.enabled` to `false`,
shell commands can read the files again.

Claude Code and nagent both put a long tool result in a file and show the model
only part of it. If that gets in the way, lower `read_default_bytes` and
`list_default` in the config.

### nagent

In `~/.config/nagent/mcp.json`:

```json
{
  "mcpServers": {
    "bucket-mcp": { "command": "/opt/homebrew/bin/bucket-mcp", "args": ["serve"] }
  }
}
```

nagent already asks before a command reads credential files. While it is
read-only it asks before every call of an MCP tool, reading ones included, even
one you have allowed. A one-shot run has nobody to ask and refuses instead: pass
`--allow 'mcp__bucket-mcp__*'`, and `--writable` as well if your config turns
read-only on. A tool call is cut off after 60 seconds: raise
`[mcp].call_timeout_sec` for large downloads with `download_object`. Do not set it
below 60: `download_objects` can take 50, and nagent stops a server that exceeds it.

### Register another account

Make another config, and add a registration under another name that points at it
with `--config`. In a JSON registration (here nagent's `mcp.json`):

```json
{
  "mcpServers": {
    "bucket-mcp": { "command": "/opt/homebrew/bin/bucket-mcp", "args": ["serve"] },
    "bucket-mcp-other": {
      "command": "/opt/homebrew/bin/bucket-mcp",
      "args": ["serve", "--config", "/Users/<user>/.config/bucket-mcp/other.toml"]
    }
  }
}
```

- `--config` and the file are separate elements of `args`. Written as one,
  `"--config <file>"`, the server fails to start with `unknown flag`: an MCP
  client does not pass `args` through a shell, so one element is one argument.
- Write the file's absolute path. The server expands a leading `~/`, but not
  environment variables such as `$HOME` (some clients expand those).
- For nagent's one-shot runs, pass `--allow 'mcp__bucket-mcp-other__*'` for this
  registration too.

In Claude Code, this command adds it:

```bash
claude mcp add -s user bucket-mcp-other -- /opt/homebrew/bin/bucket-mcp serve --config ~/.config/bucket-mcp/other.toml
```

### What the sandbox must not write

Whoever can change one of these can make the server act as someone else, or run
a command outside the sandbox with your credentials:

- the files that register MCP servers (`~/.claude.json`, a project's
  `.mcp.json`, `~/.config/nagent/mcp.json`)
- the `bucket-mcp` binary, and its config
- all of `~/.aws/`: a `credential_process` line works in `credentials` as well
  as in `config`
- `~/.config/gcloud/application_default_credentials.json`

## Letting the downloads run without asking

The other tools only read. `download_object` and `download_objects` write, within
these limits:

- only under `<work_dir>/bucket-mcp/` (`download_objects` in a folder it makes for
  the call), never through a link there, and never into this server's own config directory or a place that holds
  credentials or settings
- an existing file is replaced only by `download_object` with `overwrite`
- a file appears under its name only when it is complete and its size matches,
  and its checksum too where the provider gives one for the whole object (S3
  may give none for an object uploaded in parts)
- at most `download_max_bytes` (1 GiB unless you change it) per call of
  `download_object`, and `batch_max_bytes` (likewise) per call of `download_objects`.
  Nothing limits how many calls are made

They do not judge the content: an object written by someone else reaches your
disk as it is, and the agent may read it. Reading another party's bucket, by any
of the tools, also leaves your principal and address in its owner's logs.

If the server is killed in the middle of a download, a `.bucket-mcp-*.part`
file or an empty file can remain, and so can a `batch-…` folder without its
`.jsonl`. None is removed later.

## Checked on

macOS (arm64): every tool against real S3 and GCS buckets, and listing buckets
and reading an object from sandboxed Claude Code and nagent sessions. Linux: the
tests, with no real bucket. Windows: the build is published but has not been run.
The records are in docs/en/work: [the tools](docs/en/work/phase3-check.md),
[`doctor` and KMS](docs/en/work/phase5-measurement.md),
[many objects](docs/en/work/phase6-measurement.md).

## Documents

[Requirements](docs/en/bucket-mcp-rfp.md) ·
[Architecture](docs/en/architecture.md) · [Design](docs/en/design.md)

## License

MIT
