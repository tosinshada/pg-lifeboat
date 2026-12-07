# backup Specification

## Purpose

Defines what a backup run does: what it captures from the server, how each database is dumped and stored, how failures of individual databases are handled, and how the result is reported.

## Requirements

### Requirement: A backup run captures the selected databases and the server's roles
A backup run SHALL discover the server's version and databases at the start of the run, apply the database selection rules, and store one dump per selected database plus one file holding the server's roles, role memberships and tablespace definitions. Databases created since the previous run SHALL be included without any configuration change when selection is `all`.

#### Scenario: All databases
- **WHEN** selection is `all` and the server has user databases `app` and `analytics` plus `postgres`
- **THEN** the set contains dumps of `analytics`, `app` and `postgres` and a roles file

#### Scenario: New database picked up
- **WHEN** a database `reports` is created between two runs and selection is `all`
- **THEN** the second run's set contains a dump of `reports`

### Requirement: Dumps are selectively restorable archives
Each database dump SHALL be a PostgreSQL custom-format archive produced by the client tools matching the server's major version, compressed with zstd at the configured level. After decompression it SHALL be restorable by `pg_restore` of the same or a newer major version, including restoring a single table from it.

#### Scenario: Archive accepted by pg_restore
- **WHEN** a stored dump is downloaded and decompressed
- **THEN** `pg_restore --list` of the matching major version lists its contents

#### Scenario: Matching client tools
- **WHEN** the server is PostgreSQL 15
- **THEN** the manifest records a client tool version whose major is 15

### Requirement: Dumps are streamed, not staged
A backup run SHALL pass each dump from the client tool to storage as a stream. It SHALL NOT write dump data to local disk, and its memory use SHALL NOT grow with the size of the database.

#### Scenario: Large database on a read-only filesystem
- **WHEN** a database larger than the container's memory limit is backed up in a container with a read-only root filesystem
- **THEN** the dump is stored successfully

### Requirement: One failed database does not stop the run
When the dump or upload of a database fails, the system SHALL abort that database's upload, record the database as failed with the cause, and continue with the remaining databases. Databases SHALL be processed one at a time in name order.

#### Scenario: Middle database fails
- **WHEN** databases `a`, `b` and `c` are selected and the dump of `b` fails
- **THEN** `a` and `c` are stored, `b` is recorded as failed with the client tool's error text, and the set status is `partial`

#### Scenario: Dump tool exits non-zero after sending data
- **WHEN** the client tool sends some data and then exits with an error
- **THEN** no object for that database exists in the set

### Requirement: Role passwords are captured when the backup role may read them
The roles file SHALL include role password hashes when the connecting role is allowed to read them. Otherwise the roles file SHALL be produced without passwords, the manifest SHALL record that passwords are not included, and a warning SHALL be logged. A failure to produce the roles file SHALL be recorded in the manifest and SHALL NOT stop the databases from being backed up.

#### Scenario: Privileged role
- **WHEN** the connecting role is a superuser
- **THEN** the roles file contains password hashes and the manifest records that passwords are included

#### Scenario: Managed-service role
- **WHEN** the connecting role cannot read role password hashes
- **THEN** the roles file is stored without passwords, the manifest records that passwords are not included, and the run can still end `complete`

### Requirement: Secrets are not exposed to or through client tools
The system SHALL NOT place the database password in the command-line arguments of any process it starts. Processes it starts SHALL NOT receive storage credentials or `PGL_*` settings in their environment. Error text taken from a client tool SHALL have the database password removed before it is logged or stored in the manifest.

#### Scenario: Process list
- **WHEN** a dump is running and the process list of the container is inspected
- **THEN** no process's arguments contain the database password

#### Scenario: Client tool environment
- **WHEN** a client tool is started while `AWS_SECRET_ACCESS_KEY` is set for pg-lifeboat
- **THEN** that variable is not present in the client tool's environment

### Requirement: A run that cannot start writes nothing
When configuration is invalid, the server cannot be reached, its version is unsupported, the client tools are missing, or the selection is empty or names unavailable databases, the backup SHALL fail before creating any object in the bucket.

#### Scenario: Server unreachable
- **WHEN** a backup runs and the server does not answer
- **THEN** the exit code is 1 and no object has been created under the server's path

#### Scenario: Named database missing
- **WHEN** selection names a database that does not exist
- **THEN** the exit code is 1 and no object has been created under the server's path

### Requirement: The outcome is reported and reflected in the exit code
A backup run SHALL write a summary to standard output naming the set identifier, the set status, and for each database its status, stored size and duration. It SHALL log the start and end of each database. The exit code SHALL be 0 when the set is `complete`, 3 when it is `partial`, and 1 when it is `failed` or when the manifest could not be written.

#### Scenario: Complete run
- **WHEN** every database and the roles file are stored
- **THEN** the summary shows status `complete` and the exit code is 0

#### Scenario: Partial run
- **WHEN** one of several databases fails
- **THEN** the summary names the failed database and the exit code is 3

#### Scenario: Manifest cannot be written
- **WHEN** all dumps are stored but writing the manifest fails
- **THEN** an error naming the manifest key is written to standard error and the exit code is 1

### Requirement: An interrupted run stops cleanly
On an interrupt or termination signal, a backup run SHALL stop the client tool it started, abort the upload in progress, write no manifest, and exit with a non-zero code.

#### Scenario: Terminated during a dump
- **WHEN** the process receives a termination signal while a database is being dumped
- **THEN** the client tool process ends, the upload in progress is aborted, no manifest exists for the set, and the exit code is not 0
