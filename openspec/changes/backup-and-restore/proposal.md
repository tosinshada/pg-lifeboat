# Proposal

## Why

pg-lifeboat can connect to a server and report what a backup would cover, but it cannot yet back anything up. This change adds the product's core: writing a backup set to S3-compatible storage and restoring from it. Backup and restore are built together so that every backup format decision is proven by a restore before the format is relied on.

This is milestone 2 ("Backup and restore") from section 9 of `docs/exploratory-design.md`.

## What Changes

- Add a `backup` command that runs one backup and exits. For each selected database it streams `pg_dump` output through zstd compression into an S3 multipart upload, without writing to local disk. It also captures roles and tablespaces, and finishes by writing a manifest that marks the set as usable.
- Add a `list` command that shows the backup sets stored for a server, and the databases inside one set.
- Add a `restore` command that restores the latest complete set or a named one: all databases or a chosen subset, to the source server or a different one, with optional rename, optional role restore, and a refusal to overwrite non-empty databases unless `--clean` is given.
- Add S3 settings (`PGL_S3_BUCKET`, `PGL_S3_PREFIX`, `PGL_S3_ENDPOINT`, `PGL_S3_REGION`, `PGL_S3_FORCE_PATH_STYLE`), `PGL_COMPRESSION_LEVEL` and `PGL_RESTORE_TARGET_URL`. Credentials come from the standard `AWS_*` variables and IAM roles.
- Make required settings depend on the command: `list` and `restore` to another server work without `PGL_DATABASE_URL`, which matters when the source server is gone.
- Extend `check` to report on storage when a bucket is configured.
- Add exit code 3 for a run that finished with some databases failed.
- Require `psql` alongside the other client tools (it applies the roles file on restore), and record each database's locale provider during discovery.
- Add end-to-end tests that run the built image against real PostgreSQL servers of each supported major and an S3-compatible server, including a restore from the oldest supported major to the newest.

Not in this change (milestone 3): scheduling and run locking, retention, heartbeat and notifications, encryption, `verify`, metrics. Also not in this change: parallel restore through `PGL_SCRATCH_DIR`, per-database concurrency, and table or schema filters.

Assumptions recorded here because the design document does not state them, or says something different:

- **A third set status, `failed`.** The design has `complete` and `partial`. A run where no database was dumped successfully writes a manifest with status `failed`, so that `list` shows the failure instead of an unexplained gap.
- **Exit code 3** means "finished, but partially". Exit code 1 remains "failed".
- **Running with no command still prints usage.** The design's eventual default (run a backup, or the scheduler) arrives with the scheduling change, so that default changes once rather than twice.
- **Role password capture is decided by a privilege check**, not by retrying after a failed attempt as the design describes. The outcome is the same.
- **The restore target can be given as `PGL_RESTORE_TARGET_URL`** (or its `_FILE` form) as well as `--target-url`, so the password need not appear on the command line.
- **`--no-owner` and `--no-acl` restore flags are new.** Restoring to a different server often fails without them because the original roles do not exist there.
- **Renamed restores lose database-level properties.** A database restored under its own name is recreated from the dump itself, with full fidelity. A renamed one is created from manifest metadata, so settings attached to the database (`ALTER DATABASE ... SET`, its comment, privileges on the database itself) are not carried over.
- **An interrupted backup writes no manifest.** Its objects stay in the bucket and `list` shows the set as `incomplete`. Cleaning these up belongs to the retention change.
- **Tests do not use MinIO**, which the design names. MinIO's community images were withdrawn in October 2025 and the project was archived in 2026. The integration and end-to-end tests use SeaweedFS instead (decided on 2026-12-07).

## Capabilities

### New Capabilities

- `backup-storage`: the S3-compatible bucket as a backup store: object layout, the manifest and what it guarantees, set statuses, streaming upload behaviour, and how sets are found.
- `backup`: what a backup run does: what it captures, how failures are handled, and what the result looks like.
- `restore`: restoring from a backup set: set and database selection, target server, database creation, safety rules and failure handling.

### Modified Capabilities

- `cli`: adds the `backup`, `list` and `restore` commands and exit code 3; `check` gains a storage section; usage lists the new commands.
- `configuration`: adds storage, compression and restore-target settings; which settings are required now depends on the command; the new secret is covered by the file and redaction rules.
- `server-discovery`: database metadata gains the locale provider and its locale; the required client tools gain `psql`.
- `container-image`: the image must provide `psql` per major, and the new commands must work with a read-only root filesystem.

## Impact

- **Code:** new packages for storage, manifest, stream pipeline, client-tool process supervision, backup and restore; changes to `internal/config` (new variables, per-command requirements, connection settings usable by the client tools), `internal/pgserver` (extra metadata, privilege and emptiness queries), `internal/pgclient` (`psql`), and `internal/cli` (three commands, exit code 3, `check` storage section).
- **Dependencies:** AWS SDK for Go v2 (`config`, `service/s3`); `klauspost/compress` becomes a direct dependency for zstd. No new image packages: `psql` is already part of `postgresql-client-<N>`.
- **Storage format:** this change defines manifest `format_version` 1 and the bucket layout. Later changes (retention, encryption) build on both.
- **Tests and CI:** a new end-to-end suite that needs Docker and the built image; the CI workflow gains a job for it. `scripts/smoke.sh` gains `psql` assertions.
- **Docs:** README (commands, variables, required privileges, bucket lifecycle rule, restore walkthrough) and the testing notes in `docs/exploratory-design.md`.
- **Users:** none yet; the project is pre-release, so nothing here is breaking.
