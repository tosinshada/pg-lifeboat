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
The system SHALL provide a `check` command that loads configuration, connects to the server, and writes a report to standard output containing: the server identifier, the connection target with the password removed, the server version, the client tools selected, and each selected database with its owner, encoding and collation. It SHALL make no changes to the server.

#### Scenario: Successful check
- **WHEN** `pg-lifeboat check` runs against a reachable PostgreSQL 17 server with databases `app` and `postgres`
- **THEN** the report names server version 17, the version 17 client tools, and the databases `app` and `postgres`, and the exit code is 0

#### Scenario: Check against an unsupported server
- **WHEN** `pg-lifeboat check` runs against a PostgreSQL 13 server
- **THEN** an error explaining that the version is unsupported is written to standard error and the exit code is 1

### Requirement: Exit codes distinguish configuration errors from runtime failures
The system SHALL exit with code 0 on success, code 1 when a command fails at run time (for example the server is unreachable, the version is unsupported, or a named database is missing), and code 2 when the invocation or configuration is invalid (unknown command, unknown flag, failed configuration validation).

#### Scenario: Invalid configuration
- **WHEN** `pg-lifeboat check` runs with no connection settings
- **THEN** the exit code is 2

#### Scenario: Runtime failure
- **WHEN** `pg-lifeboat check` runs with valid configuration but the server is unreachable
- **THEN** the exit code is 1

#### Scenario: Unknown command
- **WHEN** `pg-lifeboat frobnicate` runs
- **THEN** usage help is written to standard error and the exit code is 2

### Requirement: Running without a command shows usage
When invoked with no command, the system SHALL print usage help listing the available commands and exit with code 2.

#### Scenario: No arguments
- **WHEN** `pg-lifeboat` runs with no arguments
- **THEN** usage help listing `check` and `version` is printed and the exit code is 2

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
On receiving an interrupt or termination signal, the system SHALL stop the running command, release its server connection, and exit with a non-zero code.

#### Scenario: Terminated while connecting
- **WHEN** the process receives a termination signal while waiting for a connection
- **THEN** it exits with a non-zero code without waiting for the connect timeout to elapse
