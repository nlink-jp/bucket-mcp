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
| `stat_object` | One object's metadata |
| `read_object` | An object's UTF-8 text, a page at a time |
| `get_usage` | The full reference and the error table |

Compressed and binary objects are refused, and so is anything that would bill
the reader (Requester Pays).

## Configuration

Copy [config.example.toml](config.example.toml) to
`~/.config/bucket-mcp/config.toml`. It names an AWS profile, a Google Cloud
project, or both; it holds no credentials. Sign in as usual with
`aws sso login` and `gcloud auth application-default login`. `AWS_*` variables
and `GOOGLE_APPLICATION_CREDENTIALS` are ignored.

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
