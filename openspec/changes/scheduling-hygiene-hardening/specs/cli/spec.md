# Spec Delta

## MODIFIED Requirements

### Requirement: Check command reports what a backup would act on
The system SHALL provide a `check` command that loads configuration, connects to the server, and writes a report to standard output containing: the server identifier, the connection target with the password removed, the server version, the client tools selected, whether role passwords can be captured, each selected database with its owner, encoding and collation, a storage section, and a backup settings section. When `PGL_S3_BUCKET` is set, `check` SHALL verify that the bucket can be reached and listed with the configured credentials, and the storage section SHALL show the bucket, endpoint, the path used for this server and the number of backup sets found; a storage failure SHALL fail the command. When `PGL_S3_BUCKET` is not set, the storage section SHALL state that storage is not configured and the command SHALL still succeed. The backup settings section SHALL show the schedule with its time zone and next run time, or that no schedule is set; the retention rules, or that retention is off; the heartbeat's scheme and host, or that no heartbeat is set; and the number of encryption recipients, or that backups are not encrypted. `check` SHALL make no changes to the server or the bucket, and SHALL NOT send a heartbeat.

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

#### Scenario: Backup settings shown
- **WHEN** `pg-lifeboat check` runs with `PGL_SCHEDULE` of `0 2 * * *`, `PGL_RETENTION_DAILY` of 7, a heartbeat URL on `hc-ping.com` and two encryption recipients
- **THEN** the report shows the schedule with its next run time, `daily 7`, `https://hc-ping.com`, and that backups are encrypted to 2 recipients

### Requirement: Running without a command shows usage
When invoked with no command, the system SHALL print usage help listing the available commands and exit with code 2.

#### Scenario: No arguments
- **WHEN** `pg-lifeboat` runs with no arguments
- **THEN** usage help listing `backup`, `check`, `list`, `prune`, `restore`, `schedule` and `version` is printed and the exit code is 2

### Requirement: List command
The system SHALL provide a `list` command that writes to standard output one line per backup set stored for the server identifier, newest first, showing the set identifier, status, the number of databases stored out of those selected, the total stored size, the source server version, and whether the set is encrypted. With `--set <set-id>` it SHALL instead show that set's details: one line per database with its status, stored size and duration, the state of the roles file, and for an encrypted set the recipients it was encrypted to. `list` SHALL NOT connect to any PostgreSQL server, SHALL NOT need an encryption identity and SHALL make no changes to the bucket.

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

#### Scenario: Encrypted set details
- **WHEN** `pg-lifeboat list --set <set-id>` runs for a set encrypted to one recipient
- **THEN** the details show that the set is encrypted and name the recipient

## ADDED Requirements

### Requirement: Schedule command
The system SHALL provide a `schedule` command that takes no arguments and runs backups on the schedule in `PGL_SCHEDULE` until it is stopped, as the `scheduling` capability describes.

#### Scenario: Scheduler starts
- **WHEN** `pg-lifeboat schedule` runs with valid connection and storage settings and `PGL_SCHEDULE` of `0 2 * * *`
- **THEN** the process keeps running, logs the next run time and writes nothing to standard output

#### Scenario: Positional argument
- **WHEN** `pg-lifeboat schedule now` runs
- **THEN** a usage error is written to standard error and the exit code is 2

### Requirement: Prune command
The system SHALL provide a `prune` command that takes no arguments, accepts a `--dry-run` flag, and applies the configured retention rules to the stored sets without taking a backup, as the `retention` capability describes.

#### Scenario: Dry run flag
- **WHEN** `pg-lifeboat prune --dry-run` runs with a retention rule configured
- **THEN** the report of kept and deleted sets is written to standard output and no object is deleted
