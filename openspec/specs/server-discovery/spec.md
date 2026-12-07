# server-discovery Specification

## Purpose

Defines how pg-lifeboat learns about the PostgreSQL server it is pointed at: its version, its databases, which of those databases are in scope, and which bundled client tools are used against it.

## Requirements

### Requirement: Connect within a bounded time
The system SHALL connect to the configured server using only a normal SQL connection and SHALL give up after the configured connect timeout. A failed connection SHALL produce an error that names the host and port and the underlying cause.

#### Scenario: Server reachable
- **WHEN** the server accepts the connection with the configured credentials
- **THEN** discovery proceeds

#### Scenario: Server unreachable
- **WHEN** nothing answers at the configured host and port
- **THEN** the system fails within the connect timeout with an error naming the host and port, and exits with the runtime-failure exit code

#### Scenario: Authentication rejected
- **WHEN** the server rejects the credentials
- **THEN** the system fails with an error stating that authentication failed for the configured user

### Requirement: Server version is detected
The system SHALL determine the server's full version and its major version from the server itself.

#### Scenario: Version reported
- **WHEN** connected to a PostgreSQL 17.12 server
- **THEN** the detected version is 17.12 and the detected major version is 17

### Requirement: Databases are listed with their creation metadata
The system SHALL list the server's databases and, for each, record its name, owner, encoding, collation, character type, locale provider, the provider's locale and ICU rules where the server has them, and whether it is a template and whether it allows connections. On server versions that have no locale provider setting, the provider SHALL be recorded as libc. The list SHALL be ordered by name so that results are deterministic.

#### Scenario: Metadata recorded
- **WHEN** the server has a database `app` owned by `app_owner` with encoding `UTF8` and collation `en_US.UTF-8`
- **THEN** the discovered entry for `app` carries that owner, encoding and collation

#### Scenario: ICU database
- **WHEN** a PostgreSQL 16 server has a database created with the ICU locale provider and locale `en-US`
- **THEN** the discovered entry records the provider as ICU and the locale `en-US`

#### Scenario: Server without locale providers
- **WHEN** the server is PostgreSQL 14
- **THEN** every discovered entry records the provider as libc and no provider locale

### Requirement: Selecting all databases
When database selection is `all`, the system SHALL select every database that allows connections and is not a template, minus user-excluded names, minus the managed-service system databases `rdsadmin`, `cloudsqladmin`, `azure_maintenance` and `azure_sys`.

#### Scenario: Templates and non-connectable databases skipped
- **WHEN** the server has `postgres`, `app`, `template0` and `template1`, and selection is `all`
- **THEN** the selected databases are `app` and `postgres`

#### Scenario: Managed-service database skipped
- **WHEN** the server has `app` and `rdsadmin`, and selection is `all`
- **THEN** the selected databases are `app` only

#### Scenario: User exclusion
- **WHEN** the server has `app`, `scratch` and `postgres`, selection is `all`, and `scratch` is excluded
- **THEN** the selected databases are `app` and `postgres`

### Requirement: Selecting named databases
When database selection is a list of names, the system SHALL select exactly those databases, minus user-excluded names. Names SHALL be matched case-sensitively. A named database that does not exist, is a template, or does not allow connections SHALL be an error that names every such database. Explicitly naming a managed-service system database SHALL select it.

#### Scenario: Named databases exist
- **WHEN** the server has `app`, `analytics` and `postgres`, and selection is `app,analytics`
- **THEN** the selected databases are `analytics` and `app`

#### Scenario: Named database missing
- **WHEN** selection is `app,ghost` and the server has no database `ghost`
- **THEN** discovery fails with an error naming `ghost`

#### Scenario: Case matters
- **WHEN** the server has `App` and selection is `app`
- **THEN** discovery fails with an error naming `app`

### Requirement: An empty selection is an error
The system SHALL fail when the selection rules leave no databases.

#### Scenario: Everything excluded
- **WHEN** selection is `all` and every connectable non-template database is excluded
- **THEN** discovery fails with an error stating that no databases are selected

### Requirement: Client tools match the server's major version
The system SHALL use the PostgreSQL client tools (`pg_dump`, `pg_dumpall`, `pg_restore`, `psql`) whose major version equals the server's major version, located under the configured client root in a directory per major version. Supported major versions are 14 through 19. All four tools MUST be present and executable for the selection to succeed.

#### Scenario: Matching tools selected
- **WHEN** the server is PostgreSQL 16 and tools for 16 are present under the client root
- **THEN** the selected tools are the version 16 tools

#### Scenario: Server older than supported
- **WHEN** the server is PostgreSQL 13
- **THEN** the system fails with an error stating that version 13 is not supported and naming the supported range

#### Scenario: Server newer than supported
- **WHEN** the server is PostgreSQL 20
- **THEN** the system fails with an error stating that version 20 is newer than the newest bundled client tools

#### Scenario: Tools missing for a supported version
- **WHEN** the server is PostgreSQL 15 and no version 15 tools exist under the client root
- **THEN** the system fails with an error naming the directory it looked in

#### Scenario: One tool missing
- **WHEN** the server is PostgreSQL 15 and the version 15 directory holds every tool except `psql`
- **THEN** the system fails with an error naming `psql`

### Requirement: Role password visibility is detected
The system SHALL determine from the server whether the connecting role is allowed to read role password hashes, without attempting to read them.

#### Scenario: Superuser
- **WHEN** the connecting role is a superuser
- **THEN** role passwords are reported as readable

#### Scenario: Unprivileged role
- **WHEN** the connecting role is an ordinary role, or the administrative role of a managed service
- **THEN** role passwords are reported as not readable
