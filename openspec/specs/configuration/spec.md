# configuration Specification

## Purpose

Defines how pg-lifeboat obtains its settings from the environment, how invalid settings are reported, and how secrets are kept out of logs and command output.

## Requirements

### Requirement: Settings come from PGL-prefixed environment variables
The system SHALL read its settings from environment variables prefixed `PGL_`. In this capability's initial scope the recognised variables are:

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

#### Scenario: Defaults apply when optional variables are unset
- **WHEN** only `PGL_DATABASE_URL` is set
- **THEN** database selection is `all`, no databases are user-excluded, the connect timeout is 30 seconds, the log level is `info` and the log format is `text`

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
For `PGL_DATABASE_URL`, the system SHALL accept a `PGL_DATABASE_URL_FILE` variable naming a file whose contents are used as the value, with one trailing line ending removed. Setting both the variable and its `_FILE` variant SHALL be a configuration error.

#### Scenario: Value read from file
- **WHEN** `PGL_DATABASE_URL_FILE` names a readable file containing a connection string followed by a newline
- **THEN** the connection string without the newline is used

#### Scenario: Both forms set
- **WHEN** both `PGL_DATABASE_URL` and `PGL_DATABASE_URL_FILE` are set
- **THEN** configuration fails with an error stating that only one of the two may be set

#### Scenario: File cannot be read
- **WHEN** `PGL_DATABASE_URL_FILE` names a file that does not exist or is unreadable
- **THEN** configuration fails with an error naming the variable and the path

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
The system SHALL NOT write the database password, or a connection string containing it, to logs, standard output or error messages. Wherever a connection target is shown, it SHALL be shown with the password removed.

#### Scenario: Connection failure message
- **WHEN** the connection string contains the password `s3cr3t` and the connection attempt fails
- **THEN** no line of output contains `s3cr3t`

#### Scenario: Debug logging
- **WHEN** `PGL_LOG_LEVEL` is `debug` and any command runs
- **THEN** no line of output contains the database password
