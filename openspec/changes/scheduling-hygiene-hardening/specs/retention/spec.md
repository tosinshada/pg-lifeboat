# Spec Delta

## Purpose

Deletes old backup sets from the bucket by count, age and daily, weekly and monthly tiers, with safeguards that keep the bucket from ever losing its last good backup.

## ADDED Requirements

### Requirement: Retention applies only when a rule is configured
Retention SHALL apply only when at least one of `PGL_RETENTION_COUNT`, `PGL_RETENTION_DAYS`, `PGL_RETENTION_DAILY`, `PGL_RETENTION_WEEKLY` and `PGL_RETENTION_MONTHLY` is set. With none set, pg-lifeboat SHALL NOT delete any object from the bucket.

#### Scenario: No rules
- **WHEN** a backup runs with no `PGL_RETENTION_*` variable set and fifty older sets are stored
- **THEN** all fifty older sets are still stored afterwards

### Requirement: Each rule keeps a defined group of sets
Each configured rule SHALL select sets to keep, and a set SHALL be deleted only when no rule keeps it and no safeguard protects it. The rules SHALL be:

| Variable | Keeps |
| --- | --- |
| `PGL_RETENTION_COUNT=N` | The N newest complete sets |
| `PGL_RETENTION_DAYS=N` | Every set whose set identifier is less than N × 24 hours before the time retention runs, whatever its status |
| `PGL_RETENTION_DAILY=N` | The newest complete set of each of the N most recent UTC days that have a complete set |
| `PGL_RETENTION_WEEKLY=N` | The newest complete set of each of the N most recent ISO 8601 weeks (UTC) that have a complete set |
| `PGL_RETENTION_MONTHLY=N` | The newest complete set of each of the N most recent UTC calendar months that have a complete set |

A set's time SHALL be the time in its set identifier. Days, weeks and months with no complete set SHALL NOT use up a slot. Partial, failed and incomplete sets SHALL NOT be counted by, or kept by, the count, daily, weekly and monthly rules.

#### Scenario: Count keeps the newest complete sets
- **WHEN** `PGL_RETENTION_COUNT` is 3 and the stored sets, newest first, are complete, partial, complete, complete, complete
- **THEN** the three newest complete sets are kept, and the oldest complete set is deleted

#### Scenario: Rules combine as a union
- **WHEN** `PGL_RETENTION_COUNT` is 2 and `PGL_RETENTION_MONTHLY` is 3, and complete sets exist for every day from 1 October to 7 December
- **THEN** the sets of 6 and 7 December and the newest sets of October and November are kept, and every other set is deleted

#### Scenario: Gaps do not shrink history
- **WHEN** `PGL_RETENTION_DAILY` is 7 and there are complete sets on 20 of the last 30 days, with no backups for the 5 days before today
- **THEN** the newest complete sets of the 7 most recent days that have one are kept, reaching back past the gap

#### Scenario: Several sets in one day
- **WHEN** `PGL_RETENTION_DAILY` is 2 and today has complete sets at 02:00 and 14:00
- **THEN** for today only the 14:00 set fills the daily slot

#### Scenario: ISO week across a year boundary
- **WHEN** `PGL_RETENTION_WEEKLY` is 1 and complete sets exist on 2026-12-31 and 2027-01-02, which are in the same ISO week
- **THEN** only the 2027-01-02 set fills that week's slot

#### Scenario: Partial set kept only by age
- **WHEN** `PGL_RETENTION_COUNT` is 1 and `PGL_RETENTION_DAYS` is 2, and a partial set is 1 day old, older than the newest complete set
- **THEN** the partial set is kept

### Requirement: Safeguards protect the newest usable data
Whatever the rules select, retention SHALL NOT delete:
- the newest complete set;
- any set newer than the newest complete set, or any set at all when no complete set exists;
- an incomplete set (no manifest) whose set identifier is less than 24 hours old, because it may still be in progress;
- an unreadable set, such as one whose manifest is in a newer format. Each unreadable set SHALL be named in a warning.

#### Scenario: Long outage with an age rule only
- **WHEN** `PGL_RETENTION_DAYS` is 7 and the newest complete set is 30 days old
- **THEN** that set is kept

#### Scenario: Partial run after a complete one
- **WHEN** `PGL_RETENTION_COUNT` is 1 and tonight's set is partial, and the newest complete set is from last night
- **THEN** both tonight's partial set and last night's complete set are kept

#### Scenario: No complete set at all
- **WHEN** retention runs and every stored set is partial or failed
- **THEN** no set is deleted

#### Scenario: Set from a newer pg-lifeboat
- **WHEN** an old set's manifest has a newer `format_version`
- **THEN** the set is kept and a warning names it

### Requirement: Retention runs after each backup's manifest
When retention is configured, every backup run (the `backup` command and each `schedule` run) SHALL apply retention after its manifest has been written, whatever the set's status. Retention SHALL NOT run when the backup stopped before writing its manifest. The sets that a run deletes SHALL each be logged with their status.

#### Scenario: Retention after a backup
- **WHEN** `backup` runs with `PGL_RETENTION_COUNT` of 7 and 7 complete sets are already stored
- **THEN** after the new manifest is written, the oldest complete set is deleted, and a log line names it

#### Scenario: Interrupted backup
- **WHEN** a backup with retention configured is interrupted before its manifest is written
- **THEN** no set is deleted

### Requirement: A set is deleted manifest first
Deleting a set SHALL remove its manifest before its other objects, so that a deletion that stops partway leaves an incomplete set and never a manifest pointing to missing objects. Every object under the set's path SHALL be removed. When deleting one set fails, retention SHALL continue with the other sets and report every failure.

#### Scenario: Deletion fails partway
- **WHEN** deleting a set's manifest succeeds and deleting its dump objects fails
- **THEN** the set is listed as `incomplete`, the failure is reported, and a later retention run deletes the remaining objects once the incomplete set is at least 24 hours old

### Requirement: A retention failure is reported as a failure
When retention cannot list, read or delete what it needs, the run SHALL report an error that names the operation and the key or path, and states that the new backup set itself was stored. The exit code of `backup` SHALL be 1, and a heartbeat SHALL report failure, even when the set is `complete`.

#### Scenario: Delete permission missing
- **WHEN** a backup with `PGL_RETENTION_COUNT` set stores a complete set using credentials that cannot delete objects, and a set is due for deletion
- **THEN** an error names the object that could not be deleted and says that the set was stored, and the exit code is 1

### Requirement: Prune command
The system SHALL provide a `prune` command that applies the configured retention rules without taking a backup and without connecting to any PostgreSQL server. It SHALL write to standard output one line per stored set, newest first, giving the set identifier, its status, whether it is kept or deleted, and the rules or safeguards that keep it. With `--dry-run` it SHALL write the same report and delete nothing. `prune` SHALL exit with code 1 when any deletion fails.

#### Scenario: Dry run
- **WHEN** `pg-lifeboat prune --dry-run` runs with `PGL_RETENTION_DAILY` of 7 and 10 daily complete sets stored
- **THEN** the report marks the 3 oldest sets as deleted and the others as kept by `daily`, and all 10 sets are still stored

#### Scenario: Prune
- **WHEN** `pg-lifeboat prune` runs with the same settings
- **THEN** the 3 oldest sets are deleted and the exit code is 0

#### Scenario: No rule configured
- **WHEN** `pg-lifeboat prune` runs with no `PGL_RETENTION_*` variable set
- **THEN** an error states that no retention rule is configured, nothing is deleted, and the exit code is 2
