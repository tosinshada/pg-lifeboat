# Spec Delta

## ADDED Requirements

### Requirement: Role password visibility is detected
The system SHALL determine from the server whether the connecting role is allowed to read role password hashes, without attempting to read them.

#### Scenario: Superuser
- **WHEN** the connecting role is a superuser
- **THEN** role passwords are reported as readable

#### Scenario: Unprivileged role
- **WHEN** the connecting role is an ordinary role, or the administrative role of a managed service
- **THEN** role passwords are reported as not readable

## MODIFIED Requirements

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
