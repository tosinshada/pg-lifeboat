# cli Specification

## Purpose

Defines the command-line surface of the `pg-lifeboat` binary: which commands exist, what they print and where, how logging behaves, and what exit codes mean.

## Requirements

### Requirement: Version command
The system SHALL provide a `version` command that prints the tool's version, and build commit when known, to standard output and exits successfully without reading configuration or connecting to anything.

#### Scenario: Version printed without configuration
- **WHEN** `pg-lifeboat version` runs with no `PGL_*` variables set
- **THEN** a version string is written to standard output and the exit code is 0

### Requirement: Check command reports what a backup would act on
The system SHALL provide a `check` command that loads configuration, connects to the server, and writes a report to standard output containing: the server identifier, the connection target with the password removed, the server version, the client tools selected, whether role passwords can be captured, each selected database with its owner, encoding and collation, and a storage section. When `PGL_S3_BUCKET` is set, `check` SHALL verify that the bucket can be reached and listed with the configured credentials, and the storage section SHALL show the bucket, endpoint, the path used for this server and the number of backup sets found; a storage failure SHALL fail the command. When `PGL_S3_BUCKET` is not set, the storage section SHALL state that storage is not configured and the command SHALL still succeed. `check` SHALL make no changes to the server or the bucket.

#### Scenario: Successful check
- **WHEN** `pg-lifeboat check` runs against a reachable PostgreSQL 17 server with databases `app` and `postgres`
- **THEN** the report names server version 17, the version 17 client tools, and the databases `app` and `postgres`, and the exit code is 0

#### Scenario: Check against an unsupported server
- **WHEN** `pg-lifeboat check` runs against a PostgreSQL 13 server
- **THEN** an error explaining that the version is unsupported is written to standard error and the exit code is 1

#### Scenario: Storage reachable
- **WHEN** `pg-lifeboat check` runs with `PGL_S3_BUCKET` set to a reachable bucket
- **THEN** the report shows the bucket and the path for this server, and the exit code is 0

#### Scenario: Storage unreachable
- **WHEN** `pg-lifeboat check` runs with `PGL_S3_BUCKET` set to a bucket that does not exist
- **THEN** an error naming the bucket is written to standard error and the exit code is 1

#### Scenario: Storage not configured
- **WHEN** `pg-lifeboat check` runs without `PGL_S3_BUCKET`
- **THEN** the report states that storage is not configured and the exit code is 0

### Requirement: Exit codes distinguish configuration errors from runtime failures
The system SHALL exit with code 0 on success, code 1 when a command fails at run time (for example the server is unreachable, the version is unsupported, a named database is missing, storage cannot be reached, or a restore is refused), code 2 when the invocation or configuration is invalid (unknown command, unknown flag, failed configuration validation), and code 3 when a backup or restore ran to the end with some, but not all, of its work failed.

#### Scenario: Invalid configuration
- **WHEN** `pg-lifeboat check` runs with no connection settings
- **THEN** the exit code is 2

#### Scenario: Runtime failure
- **WHEN** `pg-lifeboat check` runs with valid configuration but the server is unreachable
- **THEN** the exit code is 1

#### Scenario: Unknown command
- **WHEN** `pg-lifeboat frobnicate` runs
- **THEN** usage help is written to standard error and the exit code is 2

#### Scenario: Partial backup
- **WHEN** `pg-lifeboat backup` stores two of three selected databases
- **THEN** the exit code is 3

### Requirement: Running without a command shows usage
When invoked with no command, the system SHALL print usage help listing the available commands and exit with code 2.

#### Scenario: No arguments
- **WHEN** `pg-lifeboat` runs with no arguments
- **THEN** usage help listing `backup`, `check`, `list`, `restore` and `version` is printed and the exit code is 2

### Requirement: Results and logs use separate streams
The system SHALL write command results to standard output and all log lines and error messages to standard error.

#### Scenario: Report can be captured cleanly
- **WHEN** `pg-lifeboat check` succeeds with standard error discarded
- **THEN** standard output contains only the report

### Requirement: Logging is configurable
The system SHALL emit log lines at or above the configured level, in a human-readable key/value format by default and as one JSON object per line when the log format is `json`. Every log line SHALL carry a timestamp, a level and a message.

#### Scenario: JSON logs
- **WHEN** `PGL_LOG_FORMAT` is `json` and a command logs a message
- **THEN** each line written to standard error is a valid JSON object with time, level and message fields

#### Scenario: Level filtering
- **WHEN** `PGL_LOG_LEVEL` is `error` and a command succeeds
- **THEN** no informational log lines are written

### Requirement: Interruption stops the command promptly
On receiving an interrupt or termination signal, the system SHALL stop the running command, end any client tool process it started, release its server connections, and exit with a non-zero code.

#### Scenario: Terminated while connecting
- **WHEN** the process receives a termination signal while waiting for a connection
- **THEN** it exits with a non-zero code without waiting for the connect timeout to elapse

#### Scenario: Terminated while a client tool runs
- **WHEN** the process receives a termination signal while a client tool it started is running
- **THEN** the client tool process has ended by the time pg-lifeboat exits

### Requirement: Backup command
The system SHALL provide a `backup` command that takes no arguments, runs one backup of the configured server to the configured bucket, writes the backup summary to standard output and exits.

#### Scenario: One-shot backup
- **WHEN** `pg-lifeboat backup` runs with valid connection and storage settings
- **THEN** one backup set is written, its identifier and status are printed to standard output, and the process exits

#### Scenario: Storage not configured
- **WHEN** `pg-lifeboat backup` runs without `PGL_S3_BUCKET`
- **THEN** an error naming `PGL_S3_BUCKET` is written to standard error and the exit code is 2

### Requirement: List command
The system SHALL provide a `list` command that writes to standard output one line per backup set stored for the server identifier, newest first, showing the set identifier, status, the number of databases stored out of those selected, the total stored size and the source server version. With `--set <set-id>` it SHALL instead show that set's details: one line per database with its status, stored size and duration, plus the state of the roles file. `list` SHALL NOT connect to any PostgreSQL server and SHALL make no changes to the bucket.

#### Scenario: Sets listed
- **WHEN** `pg-lifeboat list` runs and the server has one `complete` and one `partial` set
- **THEN** both are shown, newest first, with their statuses, and the exit code is 0

#### Scenario: Nothing stored
- **WHEN** `pg-lifeboat list` runs and nothing is stored for the server identifier
- **THEN** a message saying no backup sets were found is written and the exit code is 0

#### Scenario: Set details
- **WHEN** `pg-lifeboat list --set 2026-12-07T020000Z` runs
- **THEN** each database of that set is shown with its status and stored size

#### Scenario: Without a database server
- **WHEN** `pg-lifeboat list` runs with storage settings and `PGL_SERVER_NAME` but no connection settings
- **THEN** the sets are listed and the exit code is 0

### Requirement: Restore command
The system SHALL provide a `restore` command with these flags:

| Flag | Default | Meaning |
| --- | --- | --- |
| `--set <latest\|set-id>` | `latest` | The set to restore; `latest` is the latest complete set |
| `--databases <all\|a,b,c>` | `all` | The databases to restore |
| `--target-url <connection string>` | none | The server to restore onto; overrides `PGL_RESTORE_TARGET_URL` |
| `--rename <old:new>` | none | Restore `old` as `new`; repeatable |
| `--globals[=missing\|replace]` | off | Apply the roles file first. `--globals` alone means `missing`: create missing roles and leave existing ones unchanged. `replace` also overwrites existing roles |
| `--clean` | off | Drop and recreate existing target databases |
| `--no-owner` | off | Do not restore ownership |
| `--no-acl` | off | Do not restore access privileges |

It SHALL write the restore summary to standard output. An invalid flag value SHALL be a usage error.

#### Scenario: Default restore
- **WHEN** `pg-lifeboat restore` runs with no flags
- **THEN** every database of the latest complete set is restored onto the configured server

#### Scenario: Malformed rename
- **WHEN** `pg-lifeboat restore --rename app` runs
- **THEN** an error explaining the `old:new` form is written to standard error and the exit code is 2

#### Scenario: Target from flag
- **WHEN** both `--target-url` and `PGL_RESTORE_TARGET_URL` are given
- **THEN** the server named by `--target-url` is the target

#### Scenario: Globals mode
- **WHEN** `pg-lifeboat restore --globals=replace` runs
- **THEN** the roles file is applied in replace mode

#### Scenario: Invalid globals mode
- **WHEN** `pg-lifeboat restore --globals=all` runs
- **THEN** an error naming the accepted values `missing` and `replace` is written to standard error and the exit code is 2
