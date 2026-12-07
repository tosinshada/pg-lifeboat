# Spec Delta

## MODIFIED Requirements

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
| `PGL_SCHEDULE` | none | Cron expression for the `schedule` command |
| `PGL_RETENTION_COUNT` | none | Keep the N newest complete sets |
| `PGL_RETENTION_DAYS` | none | Keep every set newer than N days |
| `PGL_RETENTION_DAILY` | none | Keep the newest complete set of each of the N most recent days that have one |
| `PGL_RETENTION_WEEKLY` | none | Keep the newest complete set of each of the N most recent ISO weeks that have one |
| `PGL_RETENTION_MONTHLY` | none | Keep the newest complete set of each of the N most recent months that have one |
| `PGL_HEARTBEAT_URL` | none | URL pinged after each backup run |
| `PGL_ENCRYPTION_RECIPIENTS` | none | Comma-separated age recipients; when set, backups are encrypted |
| `PGL_ENCRYPTION_IDENTITY` | none | age identities that `restore` decrypts with |

The standard `TZ` variable SHALL set the time zone in which `PGL_SCHEDULE` is evaluated.

#### Scenario: Defaults apply when optional variables are unset
- **WHEN** only `PGL_DATABASE_URL` is set
- **THEN** database selection is `all`, no databases are user-excluded, the connect timeout is 30 seconds, the log level is `info`, the log format is `text`, the storage region is `us-east-1`, path-style addressing is off, the compression level is 3, and no schedule, retention rule, heartbeat or encryption is configured

#### Scenario: List values tolerate whitespace and duplicates
- **WHEN** `PGL_DATABASES` is ` app , analytics,,app `
- **THEN** the selection is the two names `app` and `analytics`

### Requirement: Secrets can be supplied through files
For `PGL_DATABASE_URL`, `PGL_RESTORE_TARGET_URL`, `PGL_HEARTBEAT_URL` and `PGL_ENCRYPTION_IDENTITY`, the system SHALL accept a variable of the same name with the suffix `_FILE` naming a file whose contents are used as the value, with one trailing line ending removed. Setting both a variable and its `_FILE` variant SHALL be a configuration error.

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

#### Scenario: Identity file as written by age-keygen
- **WHEN** `PGL_ENCRYPTION_IDENTITY_FILE` names a file written by `age-keygen`, with its comment lines and one identity
- **THEN** that identity is used to decrypt on restore

### Requirement: Secrets never appear in output
The system SHALL NOT write the source or restore-target database password, a connection string containing one, any storage credential, any encryption identity, or the path, query or user information of the heartbeat URL to logs, standard output, error messages or the manifest. Wherever a connection target is shown, it SHALL be shown with the password removed. Wherever the heartbeat URL is shown, only its scheme and host SHALL be shown.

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

#### Scenario: Malformed identity
- **WHEN** `PGL_ENCRYPTION_IDENTITY` holds a malformed identity and `restore` runs with `PGL_LOG_LEVEL` set to `debug`
- **THEN** configuration fails naming `PGL_ENCRYPTION_IDENTITY`, and no line of output contains any part of the value

### Requirement: Required settings depend on the command
The system SHALL require only the settings the running command uses:

| Command | Source connection | Storage (`PGL_S3_BUCKET`) | Server identifier | Other |
| --- | --- | --- | --- | --- |
| `version` | not read | not read | not read | |
| `check` | required | optional | required | |
| `backup` | required | required | required | |
| `schedule` | required | required | required | `PGL_SCHEDULE` required |
| `list` | not required | required | required | |
| `prune` | not required | required | required | at least one `PGL_RETENTION_*` rule required |
| `restore` with a target | not required | required | required | |
| `restore` without a target | required | required | required | |

When a command does not require the source connection and none is configured, the server identifier cannot be derived, so `PGL_SERVER_NAME` SHALL be required. When the source connection is configured, it SHALL be validated even if the command does not use it. Settings that a command does not use but that are set SHALL still be validated.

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

#### Scenario: Schedule without an expression
- **WHEN** `schedule` runs with connection and storage settings and no `PGL_SCHEDULE`
- **THEN** configuration fails with an error naming `PGL_SCHEDULE` as required and suggesting the `backup` command for a single run, and the exit code is 2

#### Scenario: Prune without a database server
- **WHEN** `prune` runs with `PGL_S3_BUCKET`, `PGL_SERVER_NAME` and `PGL_RETENTION_COUNT` set and no connection settings
- **THEN** configuration loads successfully

## ADDED Requirements

### Requirement: Schedule, retention, heartbeat and encryption settings are validated
The system SHALL validate these settings before contacting anything, and report every problem together with the other configuration errors:
- `PGL_SCHEDULE` MUST be a valid cron expression that matches at least one time;
- when `PGL_SCHEDULE` is set, `TZ`, if set and not empty, MUST name a known time zone;
- each `PGL_RETENTION_*` value MUST be an integer from 1 to 100000;
- `PGL_HEARTBEAT_URL` MUST be an `http` or `https` URL with a host;
- every entry of `PGL_ENCRYPTION_RECIPIENTS` MUST be a valid age post-quantum hybrid recipient (`age1pq1…`), and duplicates SHALL be removed; a classic X25519 recipient SHALL be rejected with an error saying that only post-quantum recipients are accepted;
- `PGL_ENCRYPTION_IDENTITY` MUST contain at least one identity, and every line that is not blank or a comment MUST be a valid age post-quantum hybrid identity (`AGE-SECRET-KEY-PQ-1…`); a classic X25519 identity SHALL be rejected the same way, without repeating any part of the value.

#### Scenario: Retention value not a number
- **WHEN** `PGL_RETENTION_DAILY` is `seven`
- **THEN** configuration fails with an error naming `PGL_RETENTION_DAILY` and the allowed range

#### Scenario: Zero retention
- **WHEN** `PGL_RETENTION_COUNT` is `0`
- **THEN** configuration fails with an error naming `PGL_RETENTION_COUNT` and the allowed range

#### Scenario: Unknown time zone
- **WHEN** `TZ` is `Mars/Olympus`, `PGL_SCHEDULE` is set and `schedule` runs
- **THEN** configuration fails with an error naming `TZ`

#### Scenario: Invalid recipient
- **WHEN** `PGL_ENCRYPTION_RECIPIENTS` is `age1pq1valid…,ssh-ed25519 AAAA…`
- **THEN** configuration fails with an error naming `PGL_ENCRYPTION_RECIPIENTS` and the second entry as not an age post-quantum recipient

#### Scenario: Heartbeat URL without a scheme
- **WHEN** `PGL_HEARTBEAT_URL` is `hc-ping.com/abc`
- **THEN** configuration fails with an error naming `PGL_HEARTBEAT_URL` and the expected form, without repeating the value
