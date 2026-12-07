# configuration Specification

## Purpose

Defines how pg-lifeboat obtains its settings from the environment, how invalid settings are reported, and how secrets are kept out of logs and command output.

## Requirements

### Requirement: Settings come from PGL-prefixed environment variables
The system SHALL read its settings from environment variables prefixed `PGL_`. The recognised variables are:

| Variable | Default | Meaning |
| --- | --- | --- |
| `PGL_DATABASE_URL` | none | PostgreSQL connection string (URL or keyword/value form) |
| `PGL_DATABASES` | `all` | `all`, or a comma-separated list of database names |
| `PGL_EXCLUDE_DATABASES` | empty | Comma-separated list of database names to exclude |
| `PGL_SERVER_NAME` | derived from host | Identifier for the server |
| `PGL_CONNECT_TIMEOUT` | `30s` | Maximum time to establish a connection |
| `PGL_PG_CLIENT_ROOT` | `/usr/lib/postgresql` | Directory holding per-major client tool directories |
| `PGL_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |
| `PGL_LOG_FORMAT` | `text` | `text` or `json` |
| `PGL_S3_BUCKET` | none | Bucket that holds the backup sets |
| `PGL_S3_PREFIX` | empty | Key prefix inside the bucket |
| `PGL_S3_ENDPOINT` | Amazon S3 | Endpoint URL of an S3-compatible service |
| `PGL_S3_REGION` | `us-east-1` | Region used to sign requests |
| `PGL_S3_FORCE_PATH_STYLE` | `false` | Put the bucket name in the path instead of the host name |
| `PGL_COMPRESSION_LEVEL` | `3` | zstd compression level, 1 to 19 |
| `PGL_RESTORE_TARGET_URL` | none | Connection string of the server to restore onto |

#### Scenario: Defaults apply when optional variables are unset
- **WHEN** only `PGL_DATABASE_URL` is set
- **THEN** database selection is `all`, no databases are user-excluded, the connect timeout is 30 seconds, the log level is `info`, the log format is `text`, the storage region is `us-east-1`, path-style addressing is off and the compression level is 3

#### Scenario: List values tolerate whitespace and duplicates
- **WHEN** `PGL_DATABASES` is ` app , analytics,,app `
- **THEN** the selection is the two names `app` and `analytics`

### Requirement: Standard PostgreSQL environment variables are a fallback
When `PGL_DATABASE_URL` is not set, the system SHALL build the connection settings from the standard PostgreSQL environment variables (`PGHOST`, `PGPORT`, `PGUSER`, `PGPASSWORD`, `PGDATABASE`, `PGSSLMODE` and related). When `PGL_DATABASE_URL` is set, it SHALL take precedence for every parameter it specifies.

#### Scenario: Connection from PG variables
- **WHEN** `PGL_DATABASE_URL` is unset and `PGHOST`, `PGUSER` and `PGPASSWORD` are set
- **THEN** configuration loads successfully and targets that host with those credentials

#### Scenario: No connection settings at all
- **WHEN** neither `PGL_DATABASE_URL` nor `PGHOST` is set
- **THEN** configuration fails with an error naming `PGL_DATABASE_URL` as required

### Requirement: Secrets can be supplied through files
For `PGL_DATABASE_URL` and `PGL_RESTORE_TARGET_URL`, the system SHALL accept a variable of the same name with the suffix `_FILE` naming a file whose contents are used as the value, with one trailing line ending removed. Setting both a variable and its `_FILE` variant SHALL be a configuration error.

#### Scenario: Value read from file
- **WHEN** `PGL_DATABASE_URL_FILE` names a readable file containing a connection string followed by a newline
- **THEN** the connection string without the newline is used

#### Scenario: Both forms set
- **WHEN** both `PGL_DATABASE_URL` and `PGL_DATABASE_URL_FILE` are set
- **THEN** configuration fails with an error stating that only one of the two may be set

#### Scenario: File cannot be read
- **WHEN** `PGL_DATABASE_URL_FILE` names a file that does not exist or is unreadable
- **THEN** configuration fails with an error naming the variable and the path

#### Scenario: Restore target read from file
- **WHEN** `PGL_RESTORE_TARGET_URL_FILE` names a readable file containing a connection string
- **THEN** that connection string is the restore target

### Requirement: Invalid configuration is reported completely and before any connection
The system SHALL validate all settings before connecting to anything. When validation fails it SHALL report every problem found in a single run, each naming the offending variable, and SHALL exit with the configuration-error exit code.

#### Scenario: Several problems reported together
- **WHEN** `PGL_LOG_LEVEL` is `loud` and `PGL_CONNECT_TIMEOUT` is `soon`
- **THEN** the error output names both `PGL_LOG_LEVEL` and `PGL_CONNECT_TIMEOUT`, and no connection to the server is attempted

#### Scenario: Unparseable connection string
- **WHEN** `PGL_DATABASE_URL` cannot be parsed as a PostgreSQL connection string
- **THEN** configuration fails with an error naming `PGL_DATABASE_URL` that does not echo the value

### Requirement: Server name identifies the server safely
The system SHALL use `PGL_SERVER_NAME` as the server's identifier when set. It MUST consist only of letters, digits, `.`, `_` and `-`, be 1 to 63 characters long, and not be `.` or `..`; otherwise configuration fails. When unset, the identifier SHALL be derived from the connection's host name, with any character outside the allowed set replaced by `-`. When the connection specifies several hosts or a Unix socket path, an explicit `PGL_SERVER_NAME` SHALL be required.

#### Scenario: Explicit name
- **WHEN** `PGL_SERVER_NAME` is `prod-main`
- **THEN** the server identifier is `prod-main`

#### Scenario: Derived name
- **WHEN** `PGL_SERVER_NAME` is unset and the connection host is `db.internal.example.com`
- **THEN** the server identifier is `db.internal.example.com`

#### Scenario: Invalid explicit name
- **WHEN** `PGL_SERVER_NAME` is `prod/main`
- **THEN** configuration fails with an error naming `PGL_SERVER_NAME` and the allowed characters

#### Scenario: Multiple hosts without a name
- **WHEN** the connection string lists two hosts and `PGL_SERVER_NAME` is unset
- **THEN** configuration fails with an error asking for `PGL_SERVER_NAME`

### Requirement: Secrets never appear in output
The system SHALL NOT write the source or restore-target database password, a connection string containing one, or any storage credential to logs, standard output, error messages or the manifest. Wherever a connection target is shown, it SHALL be shown with the password removed.

#### Scenario: Connection failure message
- **WHEN** the connection string contains the password `s3cr3t` and the connection attempt fails
- **THEN** no line of output contains `s3cr3t`

#### Scenario: Debug logging
- **WHEN** `PGL_LOG_LEVEL` is `debug` and any command runs
- **THEN** no line of output contains the database password

#### Scenario: Restore target password
- **WHEN** `restore` runs with a target connection string containing the password `t4rget` and the target cannot be reached
- **THEN** no line of output contains `t4rget`

#### Scenario: Storage credentials
- **WHEN** `PGL_LOG_LEVEL` is `debug` and a command that uses storage runs
- **THEN** no line of output contains the secret access key

### Requirement: Required settings depend on the command
The system SHALL require only the settings the running command uses:

| Command | Source connection | Storage (`PGL_S3_BUCKET`) | Server identifier |
| --- | --- | --- | --- |
| `version` | not read | not read | not read |
| `check` | required | optional | required |
| `backup` | required | required | required |
| `list` | not required | required | required |
| `restore` with a target | not required | required | required |
| `restore` without a target | required | required | required |

When a command does not require the source connection and none is configured, the server identifier cannot be derived, so `PGL_SERVER_NAME` SHALL be required. When the source connection is configured, it SHALL be validated even if the command does not use it.

#### Scenario: List without connection settings
- **WHEN** `list` runs with `PGL_S3_BUCKET` and `PGL_SERVER_NAME` set and no connection settings
- **THEN** configuration loads successfully

#### Scenario: List without a server identifier
- **WHEN** `list` runs with `PGL_S3_BUCKET` set and neither connection settings nor `PGL_SERVER_NAME`
- **THEN** configuration fails with an error naming `PGL_SERVER_NAME`

#### Scenario: Backup without a bucket
- **WHEN** `backup` runs with connection settings and no `PGL_S3_BUCKET`
- **THEN** configuration fails with an error naming `PGL_S3_BUCKET` as required

#### Scenario: Restore to a target without the source
- **WHEN** `restore` runs with a restore target, `PGL_S3_BUCKET` and `PGL_SERVER_NAME` set, and no source connection settings
- **THEN** configuration loads successfully

### Requirement: Storage settings are validated
The system SHALL validate storage settings before contacting anything: `PGL_S3_ENDPOINT`, when set, MUST be an `http` or `https` URL with a host and no credentials, query or fragment; `PGL_S3_FORCE_PATH_STYLE` MUST be `true` or `false`; `PGL_COMPRESSION_LEVEL` MUST be an integer from 1 to 19. Leading and trailing `/` characters in `PGL_S3_PREFIX` SHALL be ignored.

#### Scenario: Invalid endpoint
- **WHEN** `PGL_S3_ENDPOINT` is `minio:9000`
- **THEN** configuration fails with an error naming `PGL_S3_ENDPOINT` and the expected form

#### Scenario: Compression level out of range
- **WHEN** `PGL_COMPRESSION_LEVEL` is `40`
- **THEN** configuration fails with an error naming `PGL_COMPRESSION_LEVEL` and the allowed range

#### Scenario: Prefix normalised
- **WHEN** `PGL_S3_PREFIX` is `/backups/pg/`
- **THEN** the prefix used is `backups/pg`

### Requirement: Storage credentials come from the standard AWS sources
The system SHALL obtain storage credentials through the standard AWS credential sources: the `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` and `AWS_SESSION_TOKEN` variables, shared configuration files, web identity, and container or instance roles. It SHALL NOT define `PGL_`-prefixed variables for credentials. When no credentials can be found, commands that use storage SHALL fail with an error that says so.

#### Scenario: Static keys
- **WHEN** `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY` are set
- **THEN** storage requests are signed with those keys

#### Scenario: No credentials
- **WHEN** no credential source is available and `backup` runs
- **THEN** the command fails with an error stating that no storage credentials were found, and the exit code is 1
