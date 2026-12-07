# Proposal

## Why

pg-lifeboat can take a backup, list sets and restore one, but it is not yet a complete backup setup. Something else has to run it on a schedule, the bucket grows forever, a failed night goes unnoticed unless someone reads the logs, the data sits in the bucket unencrypted, and there is no published image to run. This change closes those gaps so that the first release can be cut at the end of it (milestone 3 of `docs/exploratory-design.md`, as narrowed on 2026-12-07).

## What Changes

- **Scheduled backups.** A new `schedule` command runs a backup on each match of the cron expression in `PGL_SCHEDULE` until the process is stopped. It is the image's default command, so `docker run -d` with a few variables is a working setup. Runs never overlap: a fire time that arrives while a run is still going is skipped and logged. A failed run does not stop the scheduler.
- **Retention.** When any `PGL_RETENTION_*` variable is set, each backup (one-shot or scheduled) deletes old sets after writing its manifest, using the count, age and daily/weekly/monthly (GFS) rules from the design doc. The newest complete set is never deleted. A new `prune` command applies the same rules without taking a backup, and `prune --dry-run` shows what would go.
- **Heartbeat.** When `PGL_HEARTBEAT_URL` is set, every backup run pings it on success, or pings it with `/fail` appended when the set is partial or failed, the manifest could not be written, or retention failed. A ping that fails is logged and never changes the run's outcome.
- **age encryption.** When `PGL_ENCRYPTION_RECIPIENTS` is set, the roles file and every dump are encrypted with age after compression, to post-quantum hybrid keys only. Backups need only the public keys. The manifest stays unencrypted and records that the set is encrypted and to which recipients. `restore` decrypts with `PGL_ENCRYPTION_IDENTITY` or `PGL_ENCRYPTION_IDENTITY_FILE`. A missing or non-matching identity is refused before anything on the target changes. `list` and retention keep working without the key.
- **Release automation.** Pushing a `vX.Y.Z` tag builds and tests the image, publishes it for amd64 and arm64 to `ghcr.io` with version tags, provenance and an SBOM, and creates a GitHub release.
- **Documentation and example.** README sections for scheduling, retention, heartbeat, encryption and releases, and a docker-compose example. Kubernetes is not a target, and the docs include nothing about it.
- **Backup storage permissions:** a backup with retention configured needs list, read and delete permissions as well. Without retention, a backup still needs write access only.
- `check` also reports the schedule and its next run time, the retention rules, whether a heartbeat is configured and whether backups will be encrypted.

Decisions and assumptions recorded here (details in `design.md`):
- With no command, the image runs `schedule`, and `schedule` without `PGL_SCHEDULE` is a configuration error (exit 2). The design doc's earlier "if unset, run one backup and exit" is dropped. Under a restart policy, that behaviour would take a backup on every restart. One-shot backups use the `backup` command.
- The manifest stays at `format_version` 1. Its `encryption` field, reserved as `null`, now carries the encryption details for encrypted sets. No release has been published, so no older reader exists.
- Dropped from milestone 3 and out of scope: `verify`, webhooks, Prometheus metrics, testing against real managed services, and anything Kubernetes-specific.

## Capabilities

### New Capabilities

- `scheduling`: the `schedule` command, cron expressions and time zone, no overlapping runs, keeping going after a failed run, and shutdown.
- `retention`: the retention rules, which sets each rule keeps, the safeguards, how a set is deleted, and the `prune` command.
- `heartbeat`: when and where the heartbeat URL is pinged, timeouts and retries, and keeping the URL out of output.
- `encryption`: age encryption of stored objects, how recipients and identities are given, how the manifest records it, and decryption on restore.
- `release`: tag-driven publishing of the multi-arch image and the GitHub release.

### Modified Capabilities

- `configuration`: new variables (`PGL_SCHEDULE`, `PGL_RETENTION_*`, `PGL_HEARTBEAT_URL`, `PGL_ENCRYPTION_*`), `_FILE` variants for the identity and heartbeat URL, which settings `schedule` and `prune` need, and keeping the new secrets out of output.
- `cli`: the `schedule` and `prune` commands, the no-arguments usage listing them, `check` reporting the new settings, and `list` showing whether a set is encrypted.
- `backup`: the run's outcome now includes retention, and the heartbeat follows it.
- `backup-storage`: the manifest's `encryption` field, and write-only access only when retention is off.
- `restore`: encrypted sets need a matching identity, checked before anything changes, and stored objects are decrypted on the way to the client tool.
- `container-image`: the default command is `schedule`, and the image carries time-zone data.

## Impact

- **Code:**
  - New packages `internal/cron` (expression parser and next-time calculation), `internal/retention` (rule evaluation and set deletion), `internal/heartbeat` and `internal/crypt` (an age `stream.Stage`).
  - `internal/cli` gains `schedule.go` and `prune.go`. `backup.go`, `check.go`, `list.go` and `restore.go` change.
  - `internal/config` parses and validates the new variables.
  - `internal/storage` gains object listing and batch delete on the `Store` interface (S3 and the in-memory fake).
  - `internal/manifest` gives the `Encryption` type real fields.
  - `internal/backup` and `internal/restore` take the encryption stage.
- **Dependencies:** `filippo.io/age`. Cron parsing is written in-repo, with no new dependency.
- **Image:** `CMD ["schedule"]`, and time-zone data embedded in the binary.
- **CI:** a new `.github/workflows/release.yml`. The compose example is validated in CI.
- **Docs:** README and `docs/exploratory-design.md`, plus a new `examples/compose/`.
- **In-flight work:** `restore-globals-existing-roles` changes other requirements of `restore` and `cli` (the `--globals` behaviour and its flag row). This change avoids those requirements, so the two can land in either order.
