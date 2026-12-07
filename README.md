# pg-lifeboat

pg-lifeboat backs up and restores the databases of a PostgreSQL server. It runs
as one container per server, ships the PostgreSQL client tools for every
supported major version (14 to 19), and is configured entirely through `PGL_*`
environment variables.

> **Status: pre-release.** One-shot `backup`, `list` and `restore` work
> against Amazon S3 and S3-compatible storage. Scheduling, retention,
> heartbeat and encryption are not implemented yet; run `backup` from an
> external scheduler for now. See
> [`docs/exploratory-design.md`](docs/exploratory-design.md) for the design.

## Commands

| Command | What it does |
| --- | --- |
| `version` | Prints the version. Reads no configuration. |
| `check` | Validates configuration, connects to the server and reports the server version, the client tools selected for it, whether role passwords can be captured, the databases a backup would cover and, when a bucket is configured, the backup sets stored for the server. Makes no changes. |
| `backup` | Runs one backup: the roles file and each selected database, streamed through zstd into the bucket, then the set's manifest. Exits when done. |
| `list` | Lists the server's backup sets, newest first. `--set <set-id>` shows one set's databases. Connects to no database server. |
| `restore` | Restores databases from a backup set onto the configured server or another one. |

`restore` flags:

| Flag | Default | Meaning |
| --- | --- | --- |
| `--set <latest\|set-id>` | `latest` | The set to restore; `latest` is the newest `complete` set. A `partial` set is restored only when named. |
| `--databases <all\|a,b,c>` | `all` | The databases to restore |
| `--target-url <connection string>` | none | The server to restore onto; overrides `PGL_RESTORE_TARGET_URL` |
| `--rename <old:new>` | none | Restore `old` as `new`; repeatable |
| `--globals[=missing\|replace]` | off | Apply the set's roles file before the databases. `--globals` alone means `missing`: create the roles the target lacks and leave existing ones unchanged. `replace` also overwrites existing roles. See [Roles](#roles) |
| `--clean` | off | Drop and recreate existing target databases |
| `--no-owner` | off | Do not restore ownership; objects belong to the connecting role |
| `--no-acl` | off | Do not restore access privileges |

Every check (set, databases, renames, target version, target databases,
owner roles, the roles file) runs before anything on the target is changed; if any fails,
restore reports all of them and changes nothing. A target database that
exists and holds objects is never replaced without `--clean`.

Results go to standard output; logs and errors go to standard error.

Exit codes:

| Code | Meaning |
| --- | --- |
| `0` | Success |
| `1` | Runtime failure: server or storage unreachable, unsupported version, missing database, a refused restore, or a backup or restore in which nothing succeeded |
| `2` | Invalid invocation or configuration |
| `3` | A backup or restore ran to the end but only part of it succeeded (for example two of three databases stored) |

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
| `PGL_S3_BUCKET` | none | Bucket that holds the backup sets |
| `PGL_S3_PREFIX` | empty | Key prefix inside the bucket |
| `PGL_S3_ENDPOINT` | Amazon S3 | Endpoint URL of an S3-compatible service, e.g. `https://s3.example.com` |
| `PGL_S3_REGION` | `us-east-1` | Region used to sign requests |
| `PGL_S3_FORCE_PATH_STYLE` | `false` | Put the bucket name in the path instead of the host name (most S3-compatible services need `true`) |
| `PGL_COMPRESSION_LEVEL` | `3` | zstd compression level, 1 to 19 |
| `PGL_RESTORE_TARGET_URL` | none | Connection string of the server to restore onto |

Which settings a command needs:

| Command | Source connection | `PGL_S3_BUCKET` | Server identifier |
| --- | --- | --- | --- |
| `check` | required | optional | required |
| `backup` | required | required | required |
| `list` | not needed | required | required |
| `restore` with a target | not needed | required | required |
| `restore` without a target | required | required | required |

Without a source connection the server identifier cannot be derived, so set
`PGL_SERVER_NAME`.

- `PGL_DATABASE_URL_FILE` and `PGL_RESTORE_TARGET_URL_FILE` may name a file
  holding the connection string instead (one trailing newline is removed).
  Setting both forms of one variable is an error.
- When `PGL_DATABASE_URL` is unset, the standard `PGHOST`, `PGPORT`, `PGUSER`,
  `PGPASSWORD`, `PGDATABASE`, `PGSSLMODE` (and related) variables are used.
- The connection string is also handed to `pg_dump`, `pg_restore` and `psql`
  as libpq keywords, so it must be valid for libpq. The password reaches them
  only through the `PGPASSWORD` environment variable, never in their
  arguments.
- `PGL_SERVER_NAME` is required when the connection lists several hosts or
  uses a Unix socket.
- With `PGL_DATABASES=all`, templates, databases that refuse connections and
  the managed-service databases `rdsadmin`, `cloudsqladmin`,
  `azure_maintenance` and `azure_sys` are skipped.
- Passwords and storage credentials never appear in logs, reports, error
  messages or the manifest.
- `PGL_COMPRESSION_LEVEL` follows zstd's numbering, but the encoder has four
  speed tiers: 1 and 2 run the fastest tier, 3 to 5 the default tier, 6 to 9
  a better-compression tier and 10 to 19 the best-compression tier. Levels
  within a tier compress identically.

### Storage credentials

Credentials come from the standard AWS sources, in the SDK's usual order:
`AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` and `AWS_SESSION_TOKEN`; shared
configuration files (`AWS_PROFILE`, `AWS_CONFIG_FILE`,
`AWS_SHARED_CREDENTIALS_FILE`); web identity (`AWS_WEB_IDENTITY_TOKEN_FILE`
with `AWS_ROLE_ARN`); and container or instance roles. There are no
`PGL_`-prefixed credential variables. When no source yields credentials, any
command that uses storage fails saying so.

`backup` needs only permission to write objects (`s3:PutObject` and
`s3:AbortMultipartUpload`); it never lists, reads or deletes. `list`,
`restore` and the storage section of `check` need `s3:ListBucket` and
`s3:GetObject`.

### Storage layout and lifecycle

Each run writes one backup set under
`<prefix>/<server-id>/<set-id>/`, where the set identifier is the run's UTC
start time (`2026-12-07T020000Z`):

```
pg/prod-main/2026-12-07T020000Z/globals.sql.zst          roles and tablespaces
pg/prod-main/2026-12-07T020000Z/databases/app.dump.zst   pg_dump custom format, zstd-compressed
pg/prod-main/2026-12-07T020000Z/manifest.json            written last
```

A set is usable only once its manifest exists. A run that is interrupted or
crashes leaves objects without a manifest, which `list` shows as
`incomplete`, and may leave a multipart upload unfinished. Add a lifecycle
rule to the bucket that aborts incomplete multipart uploads after a day or
two, for example on Amazon S3:

```json
{
  "Rules": [{
    "ID": "abort-incomplete-uploads",
    "Status": "Enabled",
    "Filter": {},
    "AbortIncompleteMultipartUpload": { "DaysAfterInitiation": 2 }
  }]
}
```

Removing old and incomplete sets is left to the bucket's own lifecycle rules
until retention is implemented.

### Limits

- **Object size:** one dump can be up to about 2.9 TiB compressed. Upload
  parts start at 16 MiB and double every 1,000 parts up to 512 MiB, within
  S3's 10,000-part limit. A larger dump fails with a message naming the
  limit.
- **Memory:** upload buffers stay within about 80 MiB for any dump under
  16 GiB compressed. Past that, parts grow, and beyond about 500 GiB
  compressed a single part can reach 512 MiB, so the buffers can approach
  1 GiB.
- Nothing is written to local disk: the image runs with a read-only root
  filesystem and no volumes.

## Database privileges

For `backup`, the connecting role needs:

- `CONNECT` on every selected database and `SELECT` on every table and
  sequence in them. On PostgreSQL 14 and later, membership in
  `pg_read_all_data` covers this.
- To capture role passwords, read access to `pg_authid` (in practice, a
  superuser). Without it the roles file is written with
  `--no-role-passwords` and the manifest records that passwords are missing;
  `check` reports which case applies. Managed services generally do not allow
  it.

A database the role cannot read fails on its own, and the set is `partial`
(exit code 3).

For `restore`, the connecting role needs `CREATEDB` to create databases and
must own, or be a superuser over, any database it drops with `--clean`.
Restoring ownership (the default) and `--globals` generally need a superuser;
on managed services use `--no-owner` and `--no-acl`, and create the roles
yourself.

## Roles

Each backup set stores the server's roles (and tablespaces) in a roles file
written by `pg_dumpall --globals-only`. Restore applies it, before any
database, only when `--globals` is given, in one of two modes:

- **`--globals` (or `--globals=missing`)** creates the roles the target
  lacks, with the attributes, passwords and per-role settings recorded at
  backup time. Roles that already exist on the target are left exactly as
  they are: their attributes, passwords and settings do not change, even
  when they differ from the source's.
- **`--globals=replace`** applies the roles file as written: existing roles
  also get the source's attributes, passwords and settings.

In both modes the role the target connection logs in as (its
`session_user`, usually `postgres`) is never changed, because giving it the
source's password would break the rest of the restore and could lock you
out. In replace mode a warning says it was left unchanged. Write the mode
with an equals sign: `--globals replace` is read as `--globals` followed by
a stray argument, and is refused.

Role memberships (`GRANT role TO role`) and tablespaces in the roles file
are applied in both modes, including memberships of roles that already
exist on the target, so an existing role can gain the memberships it had on
the source.

The roles file is downloaded, checked against the manifest and read before
anything on the target changes. A roles file that does not match the
manifest, cannot be read, or holds a role statement pg-lifeboat cannot
attribute to a role (or a `DROP ROLE`) makes restore refuse with exit code
1 and nothing changed. The summary lists the roles created and the existing
roles left unchanged.

Unless `--no-owner` is given, the owner of every database being restored
must already exist on the target or, with `--globals`, be created by the
roles file.

## Restore walkthrough

This walkthrough runs entirely on a local Docker network: a SeaweedFS server
for S3, a `source` server with an `app` database owned by `app_owner`, and an
empty `target` server.

```sh
docker build -t pg-lifeboat:dev .
docker network create pgl-demo
docker run -d --name pgl-demo-s3 --network pgl-demo chrislusf/seaweedfs:4.56 server -dir=/data -s3 -s3.port=8333
docker run -d --name pgl-demo-source --network pgl-demo -e POSTGRES_PASSWORD=source-pw postgres:17
docker run -d --name pgl-demo-target --network pgl-demo -e POSTGRES_PASSWORD=target-pw postgres:17
# give the servers a few seconds to start, then:
echo "s3.bucket.create -name backups" | docker exec -i pgl-demo-s3 weed shell
docker exec pgl-demo-source psql -U postgres -c "CREATE ROLE app_owner" -c "CREATE DATABASE app OWNER app_owner"
docker exec pgl-demo-source psql -U postgres -d app -c "CREATE TABLE items (id int PRIMARY KEY, label text)" -c "INSERT INTO items SELECT g, 'item ' || g FROM generate_series(1, 100) g"
```

Put the settings in an environment file, `pg-lifeboat.env` (the SeaweedFS
server here accepts any key):

```
PGL_DATABASE_URL=postgres://postgres:source-pw@pgl-demo-source:5432/postgres?sslmode=disable
PGL_SERVER_NAME=demo
PGL_S3_BUCKET=backups
PGL_S3_PREFIX=pg
PGL_S3_ENDPOINT=http://pgl-demo-s3:8333
PGL_S3_FORCE_PATH_STYLE=true
AWS_ACCESS_KEY_ID=demo
AWS_SECRET_ACCESS_KEY=demo
```

Check, back up and list:

```sh
docker run --rm --read-only --network pgl-demo --env-file pg-lifeboat.env pg-lifeboat:dev check
docker run --rm --read-only --network pgl-demo --env-file pg-lifeboat.env pg-lifeboat:dev backup
docker run --rm --read-only --network pgl-demo --env-file pg-lifeboat.env pg-lifeboat:dev list
docker run --rm --read-only --network pgl-demo --env-file pg-lifeboat.env pg-lifeboat:dev list --set <set-id>
```

**Restore onto a different server.** Name the target with
`PGL_RESTORE_TARGET_URL` (or `--target-url`). The target has no `app_owner`
role, so a plain restore is refused before anything is changed:

```sh
docker run --rm --read-only --network pgl-demo --env-file pg-lifeboat.env \
  -e PGL_RESTORE_TARGET_URL='postgres://postgres:target-pw@pgl-demo-target:5432/postgres?sslmode=disable' \
  pg-lifeboat:dev restore --databases app
# restore refused: owner roles missing on the target: app_owner; restore them with --globals or restore without ownership with --no-owner
```

With `--no-owner`, `app` and everything in it belong to the connecting role:

```sh
docker run --rm --read-only --network pgl-demo --env-file pg-lifeboat.env \
  -e PGL_RESTORE_TARGET_URL='postgres://postgres:target-pw@pgl-demo-target:5432/postgres?sslmode=disable' \
  pg-lifeboat:dev restore --databases app --no-owner
```

Alternatively `--globals` creates the missing roles first, with the
source's passwords, and leaves the roles the target already has, including
its `postgres`, unchanged:

```sh
docker run --rm --read-only --network pgl-demo --env-file pg-lifeboat.env \
  -e PGL_RESTORE_TARGET_URL='postgres://postgres:target-pw@pgl-demo-target:5432/postgres?sslmode=disable' \
  pg-lifeboat:dev restore --databases app --rename app:app_owned --globals
# Roles file:  applied (missing only): 1 created, 1 unchanged
#   Created:         app_owner
#   Left unchanged:  postgres
```

The target's `postgres` still logs in with `target-pw`.

**Restore beside the original.** Without a target, restore goes to the
source server. `app` exists there and holds data, so restoring it under its
own name is refused unless `--clean` is given; restore it under another name
instead:

```sh
docker run --rm --read-only --network pgl-demo --env-file pg-lifeboat.env pg-lifeboat:dev restore --databases app --rename app:app_yesterday
```

A renamed database is created by pg-lifeboat with the owner, encoding,
collation and locale provider recorded at backup time; a warning says that
settings attached to the database itself (`ALTER DATABASE ... SET`, its
comment, `GRANT ... ON DATABASE`) are not carried over. Under its own name a
database is recreated from the dump with all of these.

Clean up:

```sh
docker rm -f pgl-demo-s3 pgl-demo-source pgl-demo-target
docker network rm pgl-demo
```

### Known limitations

- **Extensions** must be installable on the target server. A dump that
  creates an extension whose package the target lacks fails for that
  database.
- **Tablespaces:** a database or table in a non-default tablespace fails to
  restore on a server without that tablespace.
- **`--clean` cannot replace the database the target connection uses**
  (usually `postgres`, which an `all` backup includes). Restore refuses
  before changing anything; connect the target through another database, or
  leave that database out with `--databases`.
- **Role memberships in the roles file always apply**, in both `--globals`
  modes, so a role that already exists on the target can gain the
  memberships it had on the source (see [Roles](#roles)).
- **Roles restored without passwords** (when the backup role could not read
  them) cannot log in with a password until one is set; restore warns about
  this.
- **`pg_restore` reports some harmless errors as failures**, for example a
  `GRANT` to a role the target lacks. The database is then reported as
  failed with the tool's error count and last lines; `--no-owner` and
  `--no-acl` avoid the common causes.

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

Run the end-to-end tests, which run the image (`PGL_TEST_IMAGE`, default
`pg-lifeboat:dev`) against `postgres:<major>` and SeaweedFS containers on a
Docker network. `PGL_TEST_PG_TARGET_MAJOR` adds a restore onto a newer
major:

```sh
docker build -t pg-lifeboat:dev .
go test -tags e2e ./internal/e2e/
PGL_TEST_PG_MAJOR=14 PGL_TEST_PG_TARGET_MAJOR=19 go test -tags e2e -run TestCrossVersion ./internal/e2e/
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
writable root filesystem, and contains `pg_dump`, `pg_dumpall`, `pg_restore`
and `psql` for PostgreSQL 14 through 19 under `/usr/lib/postgresql/<major>/bin`.

Measured size of the `linux/amd64` image on 2026-12-07: **268 MB** unpacked
(64.5 MB compressed content), as reported by `docker image ls`.

## Licence

MIT. See [LICENSE](LICENSE).
