# bucket-mcp

A read-only MCP server for Amazon S3 and Google Cloud Storage. It lets an
agent list and read objects while the agent's sandbox keeps the cloud
credential files closed: this server, running outside the sandbox, is the only
process that opens them.

**In development.** There is no release yet. The requirements and the design
are in [docs/en](docs/en/bucket-mcp-rfp.md).

[日本語版](README.ja.md)

## Tools

| Tool | What it does |
|---|---|
| `list_buckets` | Buckets of the configured AWS account or Google Cloud project |
| `list_objects` | Objects under a prefix, one level at a time or all |
| `list_object_versions` | Every version under a prefix, deleted ones included |
| `stat_object` | One object's metadata |
| `read_object` | An object's UTF-8 text, a page at a time |
| `download_object` | One object, as it is, into `<work_dir>/bucket-mcp/` |
| `get_usage` | The full reference and the error table |

`stat_object`, `read_object` and `download_object` take a `version`.
`read_object` refuses compressed and binary objects; download those. Anything
that would bill the reader (Requester Pays) is refused.

A download replaces a file only with `overwrite`, and a file appears under its
name only when it is complete and its size and checksum match. If the server is
killed in the middle, a `.bucket-mcp-*.part` file or an empty file can remain;
neither is removed later.

## Configuration

Copy [config.example.toml](config.example.toml) to
`~/.config/bucket-mcp/config.toml`. It names an AWS profile, a Google Cloud
project, or both; it holds no credentials. Sign in as usual with
`aws sso login` and `gcloud auth application-default login`. `AWS_*` variables
and `GOOGLE_APPLICATION_CREDENTIALS` are ignored.

`impersonate_service_account` makes the server act as that service account on
Google Cloud instead of as you. You need `roles/iam.serviceAccountTokenCreator`
on it. Service account key files are not accepted.

Register `bucket-mcp serve` as a stdio MCP server. Keep the binary where the
agent's sandbox cannot write: it runs outside the sandbox with your credentials. For another account,
register it again with `serve --config <file>`.

## Build

```bash
make build    # → dist/bucket-mcp
make check    # vet, test, build
```

## License

MIT
