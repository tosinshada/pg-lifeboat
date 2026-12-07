# container-image Specification

## Purpose

Defines the contents and runtime behaviour of the pg-lifeboat container image, so that pointing the container at any supported PostgreSQL server works without installing anything else.

## Requirements

### Requirement: Image runs the pg-lifeboat binary
The image's entrypoint SHALL be the `pg-lifeboat` binary, so that arguments given to `docker run <image>` are passed to it as its command and flags.

#### Scenario: Command passed through
- **WHEN** the container is run with the argument `version`
- **THEN** the tool's version is printed and the container exits with code 0

### Requirement: Image bundles client tools for every supported major version
The image SHALL contain `pg_dump`, `pg_dumpall`, `pg_restore` and `psql` for each PostgreSQL major version from 14 through 19, each set in its own per-major directory under the default client root, and each reporting its own major version.

#### Scenario: All majors present
- **WHEN** `pg_dump --version` is run from each per-major directory in the image
- **THEN** each of the versions 14, 15, 16, 17, 18 and 19 is reported exactly once

#### Scenario: psql present for every major
- **WHEN** `psql --version` is run from each per-major directory in the image
- **THEN** each reports the major version of its directory

#### Scenario: Check works out of the box
- **WHEN** the container runs `check` against a reachable server of any major version from 14 through 19 with only connection settings provided
- **THEN** the report shows client tools of the same major version as the server and the container exits with code 0

### Requirement: Image runs as a non-root user
The image SHALL run as a non-root user by default and SHALL NOT require a writable root filesystem or any writable volume for the `check`, `backup`, `list` and `restore` commands.

#### Scenario: Default user is unprivileged
- **WHEN** the container runs with default settings
- **THEN** the process's user ID is not 0

#### Scenario: Read-only root filesystem
- **WHEN** the container runs `check` with a read-only root filesystem
- **THEN** the command behaves the same as with a writable one

#### Scenario: Backup and restore on a read-only root filesystem
- **WHEN** the container runs `backup` and then `restore` with a read-only root filesystem and no volumes
- **THEN** both commands succeed

### Requirement: Image supports amd64 and arm64
The image SHALL be buildable for the `linux/amd64` and `linux/arm64` platforms with identical contents and behaviour.

#### Scenario: Both platforms build
- **WHEN** the image is built for `linux/amd64` and for `linux/arm64`
- **THEN** both builds succeed and each contains the binary and all six client tool sets

### Requirement: Image trusts public certificate authorities
The image SHALL include a current public CA certificate bundle so that TLS connections to servers with publicly trusted certificates verify without extra configuration.

#### Scenario: Verified TLS connection
- **WHEN** the connection string requests full certificate verification against a server presenting a publicly trusted certificate
- **THEN** the connection succeeds without mounting any certificate into the container
