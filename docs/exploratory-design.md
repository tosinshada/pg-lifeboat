# pg-lifeboat: exploratory design

Status: draft for discussion · 2026-12-07

## 1. Summary

pg-lifeboat is a single Docker container that backs up a PostgreSQL server to S3-compatible storage on a schedule, and restores from it with one command. You point it at a server with a connection string, and it backs up either every database on that server or a selected list.

What this document proposes:

| Topic | Proposal |
| --- | --- |
| Backup method | Logical: one `pg_dump` custom-format archive per database, plus one `pg_dumpall --globals-only` file for roles and tablespaces. No physical backups or point-in-time recovery in v1. |
| Pipeline | `pg_dump` stdout → zstd → optional encryption → S3 multipart upload. Nothing touches local disk during backup. |
| Shape | One binary, three modes: long-running scheduler (default), one-shot `backup`, and `restore`. |
| Configuration | Environment variables first; optional YAML file for multi-server setups later. |
| Language | Go (decided). The comparison with Rust and .NET is kept in section 7. |
| Licence | MIT, public open-source project. |

The decisions made are recorded in [section 8](#8-decisions-and-open-questions).

## 2. Goals and non-goals

**Goals for v1**

- `docker run` with a handful of env vars is a complete, working backup setup.
- Works against any reachable Postgres: self-hosted, containerised, or managed (RDS, Cloud SQL, Azure, Supabase, Neon), using only a normal SQL connection.
- Back up all databases or a named subset; restore all, a subset, or a single database, to the original server or a different one.
- Works with any S3-compatible store: AWS S3, Cloudflare R2, Backblaze B2, MinIO, Wasabi.
- A failed backup is loud (non-zero exit, log line, notification) and never looks like a successful one in the bucket.
- Constant memory and no local disk requirement regardless of database size.

**Non-goals for v1**

- Point-in-time recovery, WAL archiving, incremental or differential backups.
- A web UI.
- Non-S3 storage backends (GCS native API, Azure Blob, SFTP).
- Cross-database consistency. Each database is dumped in its own snapshot, at slightly different times.
- Being the right tool for multi-terabyte databases. Logical dump and restore time grows with data size; those users need physical backups.

## 3. Prior art

| Tool | Method | Shape | Notes |
| --- | --- | --- | --- |
| pgBackRest | Physical + WAL, PITR | Agent on the DB host | The reference tool for large production clusters. Was archived by its maintainer in April 2026, then revived in May 2026 with coalition funding (AWS, Percona and others). Needs filesystem access to the data directory. |
| WAL-G | Physical + WAL, PITR | Go binary on the DB host | Native S3/GCS/Azure. Also needs data-directory access. |
| Barman | Physical + WAL, PITR | Dedicated backup server | Python, GPLv3. Object storage support via barman-cloud. |
| eeshugerman/postgres-backup-s3 | Logical (`pg_dump`) | Docker image, shell + cron | Closest to this idea. Single database per container, shell scripts, limited restore. |
| Databasus (formerly Postgresus) | Logical (`pg_dump`) | Docker, web UI | UI-driven, many storage targets and notifiers. Heavier than a headless sidecar. |

The physical-backup tools all need access to the server's data directory or a replication connection with host-level setup, which rules them out for managed databases and for "just point it at a connection string". The simple Docker images that do work over SQL are mostly shell scripts wrapping one database, with weak restore, no manifest, and no handling of roles.

**The gap pg-lifeboat fills:** a headless, config-by-env container that handles the whole server (all databases plus globals), streams without disk, and treats restore as a first-class command rather than a README snippet.

## 4. Backup strategy: logical vs physical

| | Logical (`pg_dump`) | Physical (base backup + WAL) |
| --- | --- | --- |
| Access needed | SQL connection only | Data directory or replication slot, plus `archive_command` config |
| Works on managed Postgres | Yes | Generally no |
| Per-database select and restore | Yes, natively | No, whole cluster only |
| Restore across major versions | Yes (same or newer) | No, same major version only |
| Point-in-time recovery | No, only to the backup instant | Yes |
| Speed on large data | Slow; restore rebuilds indexes | Fast |
| Operational complexity | Low | High |

**Recommendation: logical only for v1.** The requirement to back up and restore *selected* databases is something only logical backups do, and "any Postgres server" includes managed services where physical access doesn't exist. Physical/PITR could be a later, separate mode, but it is close to a different product.

### Dump format

`pg_dump` custom format (`-Fc`) written to stdout.

- It is the only format that is both streamable to a pipe and usable by `pg_restore` for selective restore (single table, schema-only, reordering).
- Plain SQL is streamable but loses selective restore.
- Directory format (`-Fd`) is the only one that supports parallel dump (`-j`), but it writes to local disk, which breaks the no-disk goal. It can be an opt-in later for large databases when a scratch volume is mounted.

### Globals

Roles, role memberships and tablespaces are cluster-level and are not in any per-database dump. Each backup run also captures `pg_dumpall --globals-only`. On managed services the backup user cannot read password hashes. Before dumping, pg-lifeboat checks whether the connecting role can read `pg_authid` (`has_table_privilege`); if it cannot, `--no-role-passwords` is applied and the manifest records that passwords were not captured. *(Changed in the backup-and-restore change: the first draft retried after a failed attempt instead.)*

### Client version handling

`pg_dump` refuses to dump a server newer than itself, and output from a newer `pg_dump` is not guaranteed to load into an older server. So using only the latest client would break "restore to the same server version".

Proposal: the image bundles the client tools for every supported major version side by side (the PGDG Debian packages install to `/usr/lib/postgresql/<N>/bin`). At run time the tool reads `server_version_num` and picks the matching major. Initial range: **14 through 19**. PostgreSQL 15–19 are community-supported today; 14 reached end of life on 2026-11-12 but is still widely deployed.

## 5. Features

### MVP

- **Scheduled backups** with a cron expression (`PGL_SCHEDULE`), plus one-shot `backup` for use under an external scheduler such as host cron.
- **Database selection:** `all` (every database that allows connections and is not a template), an include list, or an exclude list. Databases are discovered at each run, so new ones are picked up automatically.
- **Globals backup** (roles, tablespaces).
- **Streaming pipeline** with zstd compression and bounded memory.
- **S3-compatible storage** with custom endpoint, region and path-style addressing.
- **Manifest per backup set**, written last, acting as the completion marker.
- **Retention:** keep last N sets, sets newer than N days, and/or grandfather-father-son (GFS) tiers: the newest set from each of the last N days, weeks and months. Rules combine: a set is kept if any rule keeps it. Only complete sets count toward "keep last N" and fill GFS slots. See [Retention](#retention) in 6.2.
- **Restore command:** latest or a named backup set; all or selected databases; optional globals; to the source server or a different target; optional rename on restore.
- **`list` command** showing backup sets, their databases, sizes and status.
- **Failure handling:** multipart uploads aborted on error, non-zero exit code, structured log lines, no overlapping runs.
- **Heartbeat URL:** ping a URL on success and on failure (works with healthchecks.io, Uptime Kuma, Better Stack and similar).
- **Client-side encryption** with [age](https://age-encryption.org), post-quantum hybrid keys only (ML-KEM-768 + X25519, the `age-keygen` default since age 1.3). Backup needs only public-key recipients, so the scheduled container holds no decryption secret. Restore takes the private key through `PGL_ENCRYPTION_IDENTITY` or `PGL_ENCRYPTION_IDENTITY_FILE`. The manifest stays unencrypted so `list` and retention work without the key.

### Soon after

- **Per-database concurrency** (dump N databases at once).

Dropped on 2026-12-07: a `verify` command, webhook notifications and a Prometheus metrics endpoint. The heartbeat covers alerting (heartbeat services forward to chat and email), and `restore --target-url` onto a scratch server covers restore testing.

### Later, if wanted

- YAML config for multiple servers in one container.
- Parallel directory-format dump with a scratch volume.
- Table/schema include and exclude filters.
- Other storage backends.

## 6. Technical design

### 6.1 Architecture

```mermaid
flowchart LR
    subgraph container[pg-lifeboat container]
        sched[Scheduler / CLI] --> orch[Backup orchestrator]
        orch -->|spawn| dump[pg_dump -Fc -Z0]
        dump -->|stdout pipe| zstd[zstd]
        zstd --> enc[encrypt, optional]
        enc --> up[S3 multipart uploader]
        orch --> man[Manifest writer]
    end
    pg[(PostgreSQL server)] -->|SQL| dump
    orch -->|list databases, version| pg
    up --> s3[(S3-compatible bucket)]
    man --> s3
```

The process is an orchestrator around the official PostgreSQL client tools. It does not reimplement the dump format. Its own work is discovery, process supervision, stream plumbing, upload, bookkeeping and scheduling.

### 6.2 Backup run

1. Under `schedule`, wait for the next matching time. Runs are sequential in one loop, so they never overlap: a time that passes during a run is skipped and counted, with one warning when the run ends.
2. Connect, read `server_version_num`, select the matching client binaries.
3. Resolve the database list from the selection rules.
4. Create the backup set ID (UTC timestamp).
5. Dump globals → compress → encrypt → upload.
6. For each database: spawn `pg_dump -Fc -Z0`, pipe stdout through zstd and optional encryption into a multipart upload. Compute SHA-256 and byte count on the way through. Capture stderr for the log.
7. If `pg_dump` exits non-zero or the upload fails: abort that multipart upload, record the database as failed, continue with the rest.
8. Write `manifest.json` last, with per-database status. Set status is `complete` when the roles file and every selected database were stored, `failed` when no database was stored, and `partial` otherwise.
9. Apply retention, send the heartbeat. The exit code reflects the set status: 0 for `complete`, 3 for `partial`, 1 for `failed`. A retention failure makes it 1 even for a `complete` set, which stays stored. The heartbeat reports success only for a `complete` set with retention succeeded; its delivery never changes the exit code.

Compression is done by pg-lifeboat rather than by `pg_dump` (`-Z0`) so that behaviour is identical across client versions (built-in zstd only exists from PostgreSQL 16) and so compression can use multiple cores.

**Multipart sizing.** S3 allows at most 10,000 parts of 5 MiB–5 GiB each, and the dump size is unknown up front. A fixed 16 MiB part caps an object at roughly 156 GiB. The uploader will start at 16 MiB and grow the part size as the part count rises, so the cap is never hit in practice. Memory use is roughly part size × upload concurrency.

#### Retention

Retention runs after the manifest is written, using only manifests, so it works without the decryption key. It applies when at least one `PGL_RETENTION_*` variable is set. Each rule picks sets to keep, and a set is deleted only if no rule keeps it.

| Rule | Keeps |
| --- | --- |
| `PGL_RETENTION_COUNT=N` | The N newest complete sets |
| `PGL_RETENTION_DAYS=N` | Every set newer than N days, whatever its status |
| `PGL_RETENTION_DAILY=N` | The newest complete set from each of the N most recent days that have one |
| `PGL_RETENTION_WEEKLY=N` | The newest complete set from each of the N most recent ISO weeks that have one |
| `PGL_RETENTION_MONTHLY=N` | The newest complete set from each of the N most recent calendar months that have one |

The daily, weekly and monthly rules are grandfather-father-son tiers. Each is the same algorithm with a different bucket key: walk complete sets newest first, take the first set in each new bucket, and stop after N buckets. One set can fill a slot in several tiers at once; it is stored once.

- **Buckets are in UTC**, the same clock as the set ID, so a run near midnight never lands in two days depending on the container's time zone.
- **Buckets count backups, not calendar time.** "Daily 7" means the last 7 days that have a complete set. Days with no backup do not use up a slot, so an outage does not shrink history.
- **The newest complete set is never deleted**, whatever the rules say, and neither is anything newer than it. A long outage combined with `PGL_RETENTION_DAYS` alone cannot empty the bucket, and tonight's partial set survives until a complete one replaces it.
- **Retention can be previewed:** `prune --dry-run` shows what the rules keep and delete, without taking a backup.
- **Partial sets never fill a count or GFS slot.** They survive only through `PGL_RETENTION_DAYS`, or the safeguard for sets newer than the newest complete set.
- **Deletion removes the manifest first**, then the set's other objects, so a set that fails halfway lists as incomplete and is retried later. Some S3-compatible servers (SeaweedFS among them) keep an empty folder once its objects are gone; a set folder with no manifest and no objects is not treated as a set.

Example: daily 7, weekly 4, monthly 6 holds at most 17 sets, and usually fewer because of overlap. Together they cover about six months.

### 6.3 Storage layout

```
s3://<bucket>/<prefix>/<server-id>/
  2026-12-07T020000Z/
    manifest.json
    globals.sql.zst
    databases/
      app_production.dump.zst
      analytics.dump.zst
  2026-12-06T020000Z/
    ...
```

`<server-id>` is a user-supplied name (`PGL_SERVER_NAME`), defaulting to the host name from the connection string, so several servers can share one bucket.

Manifest sketch:

```json
{
  "format_version": 1,
  "set_id": "2026-12-07T020000Z",
  "status": "complete",
  "server": { "name": "prod-main", "version": "17.12", "version_num": 170012 },
  "tool": { "version": "0.1.0", "pg_dump_version": "17.12" },
  "compression": "zstd",
  "encryption": null,
  "globals": { "key": "globals.sql.zst", "bytes": 4211, "sha256": "…", "role_passwords": true },
  "databases": [
    {
      "name": "app_production",
      "key": "databases/app_production.dump.zst",
      "status": "ok",
      "bytes": 1837264512,
      "sha256": "…",
      "duration_seconds": 412,
      "owner": "app",
      "encoding": "UTF8",
      "collate": "en_US.UTF-8"
    }
  ]
}
```

Owner, encoding and collation are recorded because `restore` needs them to recreate a database correctly when it does not exist on the target.

A bucket lifecycle rule to abort incomplete multipart uploads is recommended in the README as a backstop for hard crashes.

### 6.4 Restore

```
pg-lifeboat restore \
  [--set latest | <set-id>] \
  [--databases all | a,b,c] \
  [--target-url <connection string>] \
  [--rename old:new]... \
  [--globals] \
  [--clean] \
  [--no-owner] \
  [--no-acl]
```

`--target-url` overrides `PGL_RESTORE_TARGET_URL` (or `PGL_RESTORE_TARGET_URL_FILE`), which keeps the target's password off the command line. With neither, restore writes to the source server.

- Default set is the latest `complete` one; `partial` sets must be named explicitly.
- For each database: create it if missing, then stream S3 → decrypt → decompress → `pg_restore` stdin, verifying size and SHA-256 against the manifest. A missing database restored under its own name is created by `pg_restore --create`, which keeps every database-level setting; a renamed one is created from the owner, encoding, collation and locale provider in the manifest, without database-level settings.
- All checks (set, databases, renames, versions, target state, owner roles) run before anything is changed, and every failed check is reported.
- `--no-owner` and `--no-acl` are passed to `pg_restore`, for targets without the source's roles or with a restricted superuser (managed services). Without `--no-owner`, the owner role of every restored database must exist on the target or come from `--globals`.
- The exit code is 0 when everything restored, 3 when some of it did, and 1 when the restore was refused or nothing was restored.
- **Safe by default:** if the target database exists and is non-empty, restore refuses unless `--clean` is passed. `--clean` drops and recreates the database.
- `--globals` applies roles first. It is off by default because role restore onto an existing server produces "already exists" noise and can change role attributes.
- Client binaries are chosen to match the *target* server. Restoring to an older major version than the source is refused with a clear message.
- Parallel restore (`pg_restore -j`) requires a regular file, not a pipe. If `PGL_SCRATCH_DIR` is set, restore downloads to disk first and uses `-j`; otherwise it streams single-threaded.

Known limitation to document: extensions used by a database must be installable on the target server.

### 6.5 Configuration

Environment variables, prefixed `PGL_`. Standard `AWS_*` variables and IAM role credentials are honoured by the SDK.

| Variable | Default | Purpose |
| --- | --- | --- |
| `PGL_DATABASE_URL` | required | Connection string for the server. `PG*` variables also accepted. |
| `PGL_DATABASES` | `all` | `all` or comma-separated list |
| `PGL_EXCLUDE_DATABASES` | none | Comma-separated; managed-service system databases such as `rdsadmin` are excluded automatically |
| `PGL_SERVER_NAME` | host from URL | Path segment in the bucket |
| `PGL_SCHEDULE` | none | Cron expression for the `schedule` command, which is the image's default. Required by `schedule`; one-shot backups use `backup`. |
| `PGL_S3_BUCKET` | required | |
| `PGL_S3_PREFIX` | empty | |
| `PGL_S3_ENDPOINT` | AWS | For R2, B2, MinIO and others |
| `PGL_S3_REGION` | `us-east-1` | |
| `PGL_S3_FORCE_PATH_STYLE` | `false` | Needed by most S3-compatible services |
| `PGL_RETENTION_COUNT` | none | Keep last N complete sets |
| `PGL_RETENTION_DAYS` | none | Keep sets newer than N days |
| `PGL_RETENTION_DAILY` | none | GFS: keep the newest complete set from each of the last N days |
| `PGL_RETENTION_WEEKLY` | none | GFS: keep the newest complete set from each of the last N ISO weeks |
| `PGL_RETENTION_MONTHLY` | none | GFS: keep the newest complete set from each of the last N months |
| `PGL_COMPRESSION_LEVEL` | `3` | zstd level |
| `PGL_RESTORE_TARGET_URL` | none | Server to restore onto; `--target-url` overrides it |
| `PGL_ENCRYPTION_RECIPIENTS` | none | Comma-separated age post-quantum public keys (`age1pq1…`); enables encryption. Classic X25519 keys are rejected. |
| `PGL_ENCRYPTION_IDENTITY` | none | age post-quantum identities (`AGE-SECRET-KEY-PQ-1…`), needed only for `restore` |
| `PGL_HEARTBEAT_URL` | none | Pinged on success; `/fail` appended to the path on failure. Only scheme and host are ever logged. |
| `TZ` | UTC | Time zone `PGL_SCHEDULE` is evaluated in; the zone database is built into the binary |
| `PGL_SCRATCH_DIR` | none | Enables parallel restore |

Secrets can also be supplied as `*_FILE` variants for Docker secrets.

Minimal usage:

```
docker run -d \
  -e PGL_DATABASE_URL=postgres://backup:secret@db:5432/postgres \
  -e PGL_S3_BUCKET=my-backups \
  -e PGL_SCHEDULE="0 2 * * *" \
  -e AWS_ACCESS_KEY_ID=… -e AWS_SECRET_ACCESS_KEY=… \
  ghcr.io/<owner>/pg-lifeboat
```

### 6.6 Required database privileges

Documented in the README: the backup role needs `CONNECT` on each database and read access to all objects. On PostgreSQL 14+ the simplest grant is membership of `pg_read_all_data`. Superuser is needed only to capture role password hashes.

### 6.7 Image

Debian-slim base with PGDG client packages for majors 14–19, plus the pg-lifeboat binary. Runs as a non-root user. Multi-arch (amd64, arm64). The client tools dominate the image size regardless of implementation language.

### 6.8 Testing

*(S3 test server: MinIO no longer publishes community images, so the backup-and-restore change uses SeaweedFS, pinned by digest, in its place.)*

Integration tests are the ones that matter: spin up Postgres (one per supported major) and an S3-compatible server with Testcontainers, seed data, back up, restore into a fresh server, and compare schema and row counts. Unit tests cover selection rules, retention, manifest and part sizing. Retention tests are table-driven over synthetic set lists: gaps in the schedule, partial sets, several sets in one day, ISO weeks that cross a year boundary, and the newest-set safeguard.

## 7. Language choice

What the program actually does: supervise child processes, move bytes between pipes with backpressure, do S3 multipart uploads of unknown-length streams, run a cron loop, parse config. It is I/O orchestration, not CPU-bound or memory-layout-sensitive work.

| Criterion | Go | Rust | .NET |
| --- | --- | --- | --- |
| Stream plumbing (process → compress → encrypt → upload) | `io.Reader`/`io.Pipe` compose directly; little code | Fully capable; async stream adapters and child-process piping take more care | `Stream`/`System.IO.Pipelines` work well |
| S3 unknown-length multipart | Official SDK v2 upload manager takes an `io.Reader` | Official SDK is GA; multipart loop is written by hand or via a helper crate | Official SDK `TransferUtility` supports non-seekable streams |
| Postgres driver (for discovery queries only) | pgx | tokio-postgres / sqlx | Npgsql |
| zstd | Pure Go (`klauspost/compress`) | Bindings to the C library | Bindings to the C library; built-in support is recent |
| age encryption | Reference implementation is Go (`filippo.io/age`) | Mature `age` crate | No comparably established library that I know of; likely custom AES-GCM chunking instead |
| Deployment | Static binary, trivial cross-compile | Static binary, cross-compile needs more setup | Native AOT gives a single binary but needs checking every dependency for AOT compatibility; otherwise ships a runtime |
| Memory at idle | Low | Lowest | Higher without AOT |
| Build and iteration speed | Fast | Slowest | Fast |
| Ecosystem precedent | WAL-G, Databasus, most container-native ops tools | Fewer in this niche | Rare in this niche |
| Contributor reach for an ops tool | Largest | Growing | Smallest |

**Recommendation: Go.** Every piece needed exists as a well-used library, the streaming model matches the problem almost one-to-one, and it is the language people who would use or contribute to this kind of tool expect.

**Rust** would produce an equally good artefact. The cost is development time on async plumbing, and its main advantages (no GC, memory safety without a runtime) buy little here, because the heavy lifting happens inside `pg_dump` and the network.

**.NET** is the weakest technical fit, mainly on encryption library availability and deployment footprint. It is still a legitimate choice if it is the language you are fastest in and you intend to maintain this largely alone: none of the gaps are blockers.

One thing that weakens the usual "tiny static binary" argument for Go and Rust: the image must carry the PostgreSQL client tools anyway, so the base image and size are similar in all three.

## 8. Decisions and open questions

Decided on 2026-12-07:

| Topic | Decision |
| --- | --- |
| Language | Go |
| Scope | Logical backups only. No PITR or physical backups. |
| Client bundling | One image carrying clients for PostgreSQL 14–19 |
| Encryption | In the MVP (age) |
| Failed database in a run | Keep the rest; mark the set `partial` (exit code 3), or `failed` when no database was stored |
| Retention | pg-lifeboat deletes old sets itself when `PGL_RETENTION_*` is set. With none set it never deletes, so a write-only credential plus bucket lifecycle rules remains possible. |
| GFS retention | In the MVP: daily, weekly and monthly tiers, combined with count and age rules as a union. No yearly tier for now. |
| Licence and audience | Public open-source project, MIT |
| Multi-server | One container per server. Several containers can share a bucket through the `<server-id>` path segment. A YAML multi-server mode can be layered on later without changing the storage format. |
| Milestone 3 scope | Cron mode with run locking, retention, heartbeat, age encryption, a docker-compose example, README updates and tag-driven release automation. Dropped: `verify`, webhooks, Prometheus metrics and testing against real managed services. Kubernetes is not a target: no manifests, examples or docs for it. |

No questions are open.

## 9. Proposed milestones

1. **Skeleton.** Repo, config loading, connect and discover databases, select client version, Dockerfile, CI.
2. **Backup and restore.** Streaming `pg_dump` → zstd → S3 multipart, globals, manifest, one-shot `backup` command; `list` and `restore` with database selection, rename, `--clean`, cross-server restore; integration and end-to-end tests against an S3-compatible test server, including round-trip tests across supported majors.
3. **Scheduling, hygiene and hardening.** Cron mode with run locking, retention, heartbeat, age encryption on backup and restore, a docker-compose example, README updates and release automation. Structured logs, exit codes and the MIT licence file already landed in milestones 1 and 2.

The first release is cut at the end of milestone 3.

## Sources

- [PostgreSQL versioning policy](https://www.postgresql.org/support/versioning/): supported versions and EOL dates
- [pg_dump documentation (PostgreSQL 19)](https://www.postgresql.org/docs/current/app-pgdump.html): formats, compression, parallel dump, version compatibility
- [pg_restore documentation (PostgreSQL 19)](https://www.postgresql.org/docs/current/app-pgrestore.html): parallel restore requires a regular file; `--create`/`--clean`
- [Amazon S3 multipart upload limits](https://docs.aws.amazon.com/AmazonS3/latest/userguide/qfacts.html)
- [The Register: pgBackRest funding, May 2026](https://www.theregister.com/databases/2026/05/20/postgresql-backup-tool-gets-some-backup-of-its-own-after-sole-maintainer-sounds-alarm/5242822) and [Percona: Keeping pgBackRest open](https://www.percona.com/blog/keeping-pgbackrest-open-healthy-and-community-driven/) (search results, not read in full)
- [PostgreSQL wiki: backup ecosystem](https://wiki.postgresql.org/wiki/Ecosystem%3ABackup) and [tool comparison on DEV](https://dev.to/piteradyson/postgresql-backup-tools-comparison-databasus-wal-g-pgbackrest-and-barman-2kg) (search results, not read in full)

Library and SDK claims in section 7 are from my own knowledge, not checked against current releases; worth a quick confirmation for whichever language is chosen.
