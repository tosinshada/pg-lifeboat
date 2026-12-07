# Design

## Context

See `proposal.md` for motivation and `docs/exploratory-design.md` for the product design this implements (milestone 1 of section 9).

Observed state of the working directory on 2026-12-07:

- It contains only `docs/`, `openspec/`, `.claude/` and `.agents/`. There is no Go code, no `go.mod`, no Dockerfile.
- It is a git repository on `main` with one commit, tracking `https://github.com/tosinshada/pg-lifeboat`. A Go-oriented `.gitignore` is already committed.
- Local toolchain: Go 1.27.4 `windows/amd64`, GCC 16.2.0 (MinGW-w64, WinLibs) with cgo enabled, Docker 29.7.2. `go test -race` was confirmed working locally on 2026-12-07.

Constraints carried from the product design: Go; one container per server; client tools for PostgreSQL 14–19 bundled in one Debian-based image; configuration by `PGL_*` environment variables; MIT licence.

## Goals / Non-Goals

**Goals:**

- A package layout that the backup-and-restore and scheduling milestones can add to without moving code.
- Database selection and client-tool selection as pure, unit-testable logic separated from I/O.
- Integration tests that run against real PostgreSQL servers of every supported major, locally and in CI.
- An image build that fails loudly if any bundled client version is missing.

**Non-Goals:**

- Any S3 client code or S3 configuration. `check` does not verify bucket access yet; that is added with the backup path.
- Publishing images to a registry, release tagging, changelog automation (milestone 3).
- Machine-readable (`--json`) output for `check`.
- Warning on unrecognised `PGL_*` variables. Later milestones add many variables; a typo check is only meaningful once the full set exists.

## Decisions

### D1. Package layout

```
cmd/pg-lifeboat/main.go      wiring only: build root command, run, map error to exit code
internal/cli/                cobra commands (root, version, check), logging setup, exit-code mapping
internal/config/             env loading, *_FILE handling, validation, redaction
internal/pgserver/           connect, version query, database listing (pgx)
internal/selection/          pure include/exclude rules over a database list
internal/pgclient/           locate per-major client tools under the client root
internal/buildinfo/          version and commit, set by -ldflags
```

Everything lives under `internal/` because the project is a tool, not a library; nothing is promised as an importable API. `selection` and `pgclient` take plain values (a list of database records, a major version and a root path) so their tests need no database.

*Alternative considered:* a single `internal/app` package. Rejected because the backup-and-restore milestone adds pipeline, storage and manifest code, and separating later means moving files under active development.

### D2. CLI library: cobra

Cobra gives subcommands, generated help, and flag parsing that `restore` will need (`--set`, `--databases`, `--rename`, `--clean`). Usage errors are detected by wrapping cobra's flag and argument errors in a typed usage error (see D4).

*Alternatives considered:* the standard `flag` package with manual dispatch (fewer dependencies, but help text and unknown-command handling are hand-written); `kong` (pleasant, but less familiar to likely contributors).

### D3. Configuration: a small hand-written loader

A table of variable definitions (name, default, parser, whether a `_FILE` variant exists) drives loading. The loader collects every error instead of stopping at the first, which the `configuration` spec requires, then returns a typed `Config`.

- The environment is injected as a lookup function, not read through `os.Getenv` directly, so tests need no process-level environment changes and can run in parallel.
- The connection string is parsed with `pgx`'s `ParseConfig`, which applies libpq semantics including the `PG*` fallbacks and `sslmode`. Parse errors from pgx can include the input, so the loader replaces them with its own message rather than passing them through.
- `Config` holds the parsed connection settings and exposes a redacted display form (user, host, port, database, sslmode; never the password). The raw string is not stored on any type that implements `String()` or is passed to the logger.

*Alternatives considered:* `caarlos0/env` or `envconfig` (struct tags are concise, but neither aggregates errors the way required nor handles the "both variable and `_FILE` set" rule without custom code, so the saving is small); `viper` (far more than needed, and its precedence rules across sources are a known source of surprises).

### D4. Errors and exit codes

Two sentinel-wrapped error kinds: a configuration/usage error (exit 2) and everything else (exit 1). `main` is the only place that calls `os.Exit`; commands return errors. Later milestones can add further codes (for example a partial backup) in the same mapping function.

### D5. Logging: `log/slog`

Standard library `slog` with the text handler by default and the JSON handler when `PGL_LOG_FORMAT=json`, both writing to stderr. No third-party logging dependency. The `check` report is written to stdout with plain `fmt` so it is never mixed with log lines.

### D6. Discovery queries

One short-lived `pgx` connection (not a pool) to the database named in the connection settings:

- Version: `SHOW server_version_num` (integer; major is the value divided by 10000 for all versions 10 and later) and `SHOW server_version` for display.
- Databases: one query over `pg_database` joined to `pg_roles` for the owner name, returning `datname`, owner, `pg_encoding_to_char(encoding)`, `datcollate`, `datctype`, `datistemplate`, `datallowconn`, ordered by `datname`.

`pg_database` is readable by any role, so no extra privilege is needed. Owner, encoding and collation are collected now because the manifest and database recreation (both in the backup-and-restore milestone) need them, and reading them here keeps discovery a single query.

### D7. Client tool location

Tools are looked up at `<PGL_PG_CLIENT_ROOT>/<major>/bin/`, which is where the PostgreSQL apt packages install them. The supported range (14–19) is a single constant pair in `pgclient`. The override variable exists so the binary can be run outside the image, for example against a local PostgreSQL install during development.

The check for "present and executable" is a `stat` of the three files. The selected tool's own `--version` is not executed at run time; the image smoke test (D9) guarantees the directories hold the right versions.

### D8. Container image

Multi-stage build:

1. **Build stage** on the official `golang:1.27` image, running on the build platform and cross-compiling with `GOOS=linux GOARCH=$TARGETARCH CGO_ENABLED=0`. Cross-compiling avoids emulating the Go compiler for arm64.
2. **Runtime stage** on `debian:trixie-slim`. It adds the PostgreSQL apt repository with its signing key, then installs `postgresql-client-14` through `postgresql-client-19` and `ca-certificates`, and removes apt lists. It creates a fixed non-root user (UID 10001) and sets `ENTRYPOINT ["pg-lifeboat"]` with no default `CMD`.

No init process such as `tini` is added: the binary handles signals itself and, in this milestone, spawns no children. This is revisited when `pg_dump` child processes are introduced.

*Alternatives considered:* Alpine (smaller, but its repositories carry only a few PostgreSQL majors at a time, so six side-by-side client versions would mean building from source); distroless or scratch (the client tools need libpq, OpenSSL, zlib and friends, so a distribution base is required anyway); copying client binaries out of the six official `postgres` images (works, but shared-library versions differ between those images' base releases, which is fragile).

### D9. Testing

- **Unit tests** (`go test -race ./...`, locally and in CI): config loading and validation tables, redaction, selection rules, client-tool lookup against a temporary directory tree, exit-code mapping.
- **Integration tests** behind the `integration` build tag, using `testcontainers-go` to start `postgres:<major>`. The major comes from `PGL_TEST_PG_MAJOR` (default: newest supported) so CI can run a matrix of 14–19 while a local run starts one container. They cover connect, version detection, listing with metadata, selection against real databases, and connection failure paths.
- **Image smoke test** (a shell script run in CI after the image build): runs `version`, runs `pg_dump --version` from each per-major directory and asserts majors 14–19 each appear, asserts the default user is not root, and runs `check` from the image against a PostgreSQL service container with a read-only root filesystem.

### D10. CI (GitHub Actions)

One workflow on pushes and pull requests with four jobs: `lint` (`go vet`, `golangci-lint`, `gofmt` check), `unit` (`go test -race ./...`), `integration` (matrix over majors 14–19), and `image` (buildx build for `linux/amd64` and `linux/arm64` without pushing, then the smoke test on the amd64 image). Action versions are pinned.

### D11. Repository bootstrap

The repository and `.gitignore` already exist. This change adds the Go module `github.com/tosinshada/pg-lifeboat`, `.dockerignore`, `LICENSE` (MIT, "Copyright (c) 2026 Tosin Shada"), and a README stub covering what the tool is, its pre-release status, and how to build, test and run `check`. A `.gitattributes` forces LF line endings for shell scripts and the Dockerfile, since development is on Windows and the files execute on Linux.

## Risks / Trade-offs

- **The race detector on Windows needs cgo and a 64-bit C compiler.** This machine has one, but other contributors on Windows may not. → Unit tests are run with `-race` locally and in CI; the README names MinGW-w64 as the Windows prerequisite and says plain `go test ./...` works without it. The release binary is unaffected because the image builds with `CGO_ENABLED=0`.
- **Go version drift between local, CI and the image build.** → `go.mod` declares `go 1.27` and is the single source: CI reads the version from `go.mod`, and the Dockerfile build stage uses the matching `golang:1.27` image.
- **Client packages for an end-of-life major may leave the main PostgreSQL apt repository.** PostgreSQL 14 reached end of life on 2026-11-12. → The image smoke test fails the build if any major is missing. If 14 is moved to the archive repository, the Dockerfile adds that source for the affected version.
- **Six client versions make the image large.** → Accepted in the product design in exchange for one image that works with any supported server. The image size is recorded in the README once measured.
- **`postgresql-client-<N>` packages pull in shared dependencies and recommend extra packages.** → Install with `--no-install-recommends` and verify no server packages are present.
- **Selecting client tools by server major assumes a standard version number.** Forks and managed variants (Aurora, AlloyDB, Neon) report a PostgreSQL-compatible `server_version_num`, but compatibility with stock `pg_dump` is theirs to maintain. → Out of scope here; managed-service testing is milestone 3.
- **Behaviour of "no command" will change** when the default becomes "run a backup or the scheduler". → Recorded as an assumption in the proposal; the later change modifies that one `cli` requirement.
- **Integration tests need Docker.** → They are behind a build tag so `go test ./...` works without it.

## Migration Plan

Not applicable: there is nothing deployed. Rollback is deleting the branch.

## Open Questions

None. Resolved on 2026-12-07: the module path is `github.com/tosinshada/pg-lifeboat`, and the licence line is "Copyright (c) 2026 Tosin Shada".
