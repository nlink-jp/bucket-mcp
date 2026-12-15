# bucket-mcp

A read-only MCP server for Amazon S3 and Google Cloud Storage. It lets an
agent list and read objects while the agent's sandbox keeps the cloud
credential files closed: this server, running outside the sandbox, is the only
process that opens them.

**In development.** There is no release yet. The requirements and the design
are in [docs/en](docs/en/bucket-mcp-rfp.md).

[日本語版](README.ja.md)

## Build

```bash
make build    # → dist/bucket-mcp
make check    # vet, test, build
```

## License

MIT
