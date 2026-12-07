# Proposal

## Why

pg-lifeboat has an agreed design (`docs/exploratory-design.md`) but no code, no repository and no build. Every later milestone (backup, restore, scheduling) needs the same foundation: a Go project that loads configuration, connects to a PostgreSQL server, works out which databases to act on, and picks the right bundled client tools. Building that foundation first, with a container image and CI around it, means the backup path can be developed against something that already runs end to end.

This is milestone 1 ("Skeleton") from section 9 of the design.

## What Changes

- Add the Go module `github.com/tosinshada/pg-lifeboat` with the project layout, MIT licence, README stub and lint configuration.
- Add a `pg-lifeboat` binary with two commands:
  - `version` prints the tool version.
  - `check` is a preflight: it validates configuration, connects to the server, and reports the server version, the client tools selected for it, and the databases that a backup would cover. It is the observable deliverable of this milestone and stays useful afterwards as a "is my setup right" command.
- Load configuration from `PGL_*` environment variables, with `*_FILE` variants for secrets, validation that reports every problem at once, and redaction of secrets in all output.
- Connect to the server, read its version, list its databases with the metadata later needed to recreate them (owner, encoding, collation), and apply the include/exclude selection rules.
- Select the bundled PostgreSQL client tools matching the server's major version (14 through 19) and fail clearly for unsupported versions.
- Add a multi-arch container image (amd64, arm64) carrying the binary and client tools for PostgreSQL 14–19, running as a non-root user.
- Add CI: lint, unit tests, integration tests against each supported PostgreSQL major, image build and an image smoke test.

Not in this change: any backup, restore, listing, S3 access, compression, encryption, scheduling, retention or heartbeat behaviour. Configuration variables belonging to those features are added by the changes that implement them.

Assumptions recorded here because the design document does not state them:

- The `check` command is new; the design lists only `backup`, `restore` and `list`.
- `PGL_LOG_LEVEL`, `PGL_LOG_FORMAT`, `PGL_CONNECT_TIMEOUT` and `PGL_PG_CLIENT_ROOT` are new variables.
- Running the binary with no command prints usage and exits with a usage error in this milestone. The design's eventual default (run a backup, or the scheduler when `PGL_SCHEDULE` is set) arrives with the backup and scheduling changes.

## Capabilities

### New Capabilities

- `configuration`: loading, validating and redacting settings from environment variables and secret files.
- `server-discovery`: connecting to a PostgreSQL server, reading its version, listing databases, applying database selection rules, and selecting matching client tools.
- `cli`: the command-line surface: commands, output streams, logging and exit codes.
- `container-image`: what the published container image contains and how it runs.

### Modified Capabilities

None. The project has no existing specs.

## Impact

- **Code:** new repository contents only; nothing existing is modified apart from adding to `docs/` and `openspec/`.
- **Dependencies:** Go 1.27; `pgx` (PostgreSQL driver), `cobra` (CLI); `testcontainers-go` for integration tests. Image base: Debian slim with client packages from the PostgreSQL apt repository.
- **Systems:** a GitHub repository with Actions enabled is needed for CI. No registry publishing yet.
- **Users:** none yet; this is the first runnable artefact.
