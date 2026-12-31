# Changelog

## [Unreleased]

### Fixed

- Release archives no longer contain the absolute paths of the machine that built
  them (`go build -trimpath`), and `make verify-release` refuses an
  archive that does.
- Linux archives record `root:root` as the owner of every file. They named the
  account that built them.

## [0.3.0] - 2026-12-18

### Added

- `download_objects` stores the objects of a prefix, or of a range of keys, in one
  call: 16 at a time, into a new folder with an index. It stops at 10,000
  objects, 1 GiB (`batch_max_objects`, `batch_max_bytes`) or 40 seconds and says how
  to go on. A day of logs no longer takes a call per file.
- `list_objects` takes `key_after` and `key_before`, which narrow a list to a
  range of keys: a period, for logs whose names hold a time.

### Changed

- The description of `list_objects` says that a prefix may end inside a name.

### Fixed

- S3: getting credentials that hangs is cut off 90 seconds after it began, also
  when every call that waits for it gives up sooner.

## [0.2.1] - 2026-12-17

### Added

- README: how to register another account with `--config`.

### Changed

- A leading `~/` in `--config` is expanded to the home directory. An MCP client
  starts the server without a shell, so a path that worked in a terminal did
  not work in a registration.
- When a file named with `--config` is missing and its path is not absolute, the
  error asks for an absolute path.
- When a flag and its value arrive as one argument (`"--config <file>"` in an
  MCP registration), the error says to separate them.

## [0.2.0] - 2026-12-16

### Added

- `bucket-mcp doctor [URI ...]` checks a setup in the operator's own terminal:
  the config, the credentials, and whether each address can be listed and read.
  It names the permission that is missing.
- README: a policy that allows `kms:Decrypt` for the objects of one bucket only.

### Changed

- S3: when the content of an object encrypted with a KMS key is refused although
  its metadata was given, the error names `kms:Decrypt` instead of
  `s3:GetObject`.
- Google Cloud: when the content of an object encrypted with a customer-managed
  key is refused although its metadata was given, the error points at the key
  instead of `storage.objects.get`.

### Fixed

- The name of an unknown config key is quoted when it holds characters that
  would act on the terminal.

## [0.1.0] - 2026-12-16

First release.

- `list_buckets`, `list_objects`, `list_object_versions`, `stat_object`,
  `read_object`, `download_object` and `get_usage` for Amazon S3 and Google
  Cloud Storage. Nothing writes, deletes or signs a URL.
- The server runs outside the agent's sandbox and is the only process that
  opens the credential files, so the sandbox can hide them.
- AWS: one named profile — SSO, `aws login`, an assumed role, an access key or
  a `credential_process`. `AWS_*` variables and instance metadata are ignored.
- Google Cloud: the user's Application Default Credentials, or a service
  account acted as with them (`impersonate_service_account`).
- `read_object` gives UTF-8 text a page at a time and stays on one version;
  compressed and binary objects are refused and left to `download_object`.
- `download_object` writes only directly under `<work_dir>/bucket-mcp/`,
  checks the size and the checksum, and replaces a file only when told to.
- Requests never accept Requester Pays charges.
- Structured errors whose messages are the server's own; text from the
  providers and from credential helpers is never passed on.
