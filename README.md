# pg-lifeboat

pg-lifeboat backs up and restores the databases of a PostgreSQL server. It runs
as one container per server, ships the PostgreSQL client tools for every
supported major version (14 to 19), and is configured entirely through `PGL_*`
environment variables.

> **Status: pre-release.** Only the foundation exists so far: configuration,
> server discovery and the `check` preflight command. Backup, restore, storage
> and scheduling are not implemented yet. See
> [`docs/exploratory-design.md`](docs/exploratory-design.md) for the design.

## Commands

| Command   | What it does |
| --------- | ------------ |
| `version` | Prints the version. Reads no configuration. |
| `check`   | Validates configuration, connects to the server and reports the server version, the client tools selected for it and the databases a backup would cover. Makes no changes. |

Results go to standard output; logs and errors go to standard error.

Exit codes: `0` success, `1` runtime failure (server unreachable, unsupported
version, missing database, ...), `2` invalid invocation or configuration.

## Configuration

| Variable | Default | Meaning |
| --- | --- | --- |
| `PGL_DATABASE_URL` | none | PostgreSQL connection string (URL or keyword/value form) |
| `PGL_DATABASES` | `all` | `all`, or a comma-separated list of database names |
| `PGL_EXCLUDE_DATABASES` | empty | Comma-separated list of database names to exclude |
| `PGL_SERVER_NAME` | derived from host | Identifier for the server: letters, digits, `.`, `_`, `-`; 1 to 63 characters |
| `PGL_CONNECT_TIMEOUT` | `30s` | Maximum time to establish a connection (Go duration, e.g. `10s`, `1m`) |
| `PGL_PG_CLIENT_ROOT` | `/usr/lib/postgresql` | Directory holding per-major client tool directories (`<root>/<major>/bin`) |
| `PGL_LOG_LEVEL` | `info` | `debug`, `info`, `warn` or `error` |
| `PGL_LOG_FORMAT` | `text` | `text` or `json` |

- `PGL_DATABASE_URL_FILE` may name a file holding the connection string instead
  (one trailing newline is removed). Setting both forms is an error.
- When `PGL_DATABASE_URL` is unset, the standard `PGHOST`, `PGPORT`, `PGUSER`,
  `PGPASSWORD`, `PGDATABASE`, `PGSSLMODE` (and related) variables are used.
- `PGL_SERVER_NAME` is required when the connection lists several hosts or
  uses a Unix socket.
- With `PGL_DATABASES=all`, templates, databases that refuse connections and
  the managed-service databases `rdsadmin`, `cloudsqladmin`,
  `azure_maintenance` and `azure_sys` are skipped.
- The password never appears in logs, reports or error messages.

## Development

Prerequisites:

- Go 1.27
- Docker (for integration tests and the image)
- On Windows, the race detector (`go test -race`) needs cgo and a 64-bit
  MinGW-w64 GCC on `PATH` (for example WinLibs). Plain `go test ./...` works
  without it.
- [golangci-lint](https://golangci-lint.run/) v2 for linting (optional locally;
  CI runs it).

Build and run:

```sh
go build ./cmd/pg-lifeboat
go run ./cmd/pg-lifeboat version
```

Run the unit tests (no Docker needed):

```sh
go test -race ./...
```

Run the integration tests, which start `postgres:<major>` containers with
testcontainers-go. `PGL_TEST_PG_MAJOR` picks the server version (default: 19):

```sh
go test -tags integration ./...
PGL_TEST_PG_MAJOR=14 go test -tags integration ./...
```

Lint:

```sh
golangci-lint run
```

## Container image

Build the image and run its smoke test (the smoke test starts a `postgres`
container; `SMOKE_PG_MAJORS` picks which server versions to check against):

```sh
docker build -t pg-lifeboat:dev .
bash scripts/smoke.sh pg-lifeboat:dev
SMOKE_PG_MAJORS="14 15 16 17 18 19" bash scripts/smoke.sh pg-lifeboat:dev
```

Build for both supported platforms:

```sh
docker buildx build --platform linux/amd64,linux/arm64 .
```

Run `check` against a server:

```sh
docker run --rm \
  -e PGL_DATABASE_URL='postgres://backup:secret@db.example.com:5432/postgres?sslmode=verify-full' \
  pg-lifeboat:dev check
```

The image is based on `debian:trixie-slim`, runs as UID 10001, needs no
writable root filesystem, and contains `pg_dump`, `pg_dumpall` and
`pg_restore` for PostgreSQL 14 through 19 under `/usr/lib/postgresql/<major>/bin`.

Measured size of the `linux/amd64` image on 2026-12-07: **268 MB** unpacked
(64.5 MB compressed content), as reported by `docker image ls`.

## Licence

MIT. See [LICENSE](LICENSE).
