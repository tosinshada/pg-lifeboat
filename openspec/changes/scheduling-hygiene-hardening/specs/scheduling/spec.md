# Spec Delta

## Purpose

Runs backups on a cron schedule from one long-running process, so that a single container is a complete backup setup without an outside scheduler.

## ADDED Requirements

### Requirement: Backups run on the configured schedule
The `schedule` command SHALL load and validate its configuration once at start, log the schedule, the time zone and the next run time, and then run a backup at each time that matches `PGL_SCHEDULE` until the process is stopped. Each scheduled run SHALL behave exactly as a `backup` command run would: the same discovery, set, manifest, retention and heartbeat. Databases SHALL be discovered again at each run. `schedule` SHALL NOT connect to the server or the bucket before the first run.

#### Scenario: Runs at matching times
- **WHEN** `schedule` runs with `PGL_SCHEDULE` set to `*/5 * * * *` and is left running for twelve minutes, starting at 10:01
- **THEN** backups start at 10:05 and 10:10, each writes its own backup set, and no other backup starts

#### Scenario: Next run logged
- **WHEN** `schedule` starts with `PGL_SCHEDULE` set to `0 2 * * *` at 2026-12-07 15:00 UTC
- **THEN** a log line states that the next run is at 2026-12-08 02:00 UTC

#### Scenario: Database created between runs
- **WHEN** a database is created on the server between two scheduled runs and selection is `all`
- **THEN** the second run's set contains that database

### Requirement: Cron expressions follow standard five-field syntax
`PGL_SCHEDULE` SHALL accept a standard five-field cron expression (minute, hour, day of month, month, day of week). Each field SHALL accept `*`, single values, ranges (`a-b`), lists (`a,b`) and steps (`*/n`, `a-b/n`). Month and weekday fields SHALL also accept three-letter English names, case-insensitively. Day of week SHALL accept both 0 and 7 for Sunday. When both day of month and day of week are restricted (neither is `*`), a day SHALL match if either field matches. The expression SHALL also be one of the descriptors `@yearly`, `@annually`, `@monthly`, `@weekly`, `@daily`, `@midnight` or `@hourly`. A seconds field SHALL NOT be accepted.

#### Scenario: Weekday names and ranges
- **WHEN** `PGL_SCHEDULE` is `30 1 * * mon-fri`
- **THEN** runs happen at 01:30 on Monday to Friday and on no other day

#### Scenario: Day of month or day of week
- **WHEN** `PGL_SCHEDULE` is `0 3 1 * sun`
- **THEN** runs happen at 03:00 on the first day of every month and on every Sunday

#### Scenario: Descriptor
- **WHEN** `PGL_SCHEDULE` is `@daily`
- **THEN** runs happen at 00:00 every day

#### Scenario: Six fields rejected
- **WHEN** `PGL_SCHEDULE` is `0 0 2 * * *`
- **THEN** configuration fails with an error naming `PGL_SCHEDULE` and stating that five fields are expected, and the exit code is 2

#### Scenario: Expression that never matches
- **WHEN** `PGL_SCHEDULE` is `0 0 30 feb *`
- **THEN** configuration fails with an error naming `PGL_SCHEDULE` and stating that the expression never matches

### Requirement: The schedule is evaluated in the configured time zone
The schedule SHALL be evaluated in the time zone named by the standard `TZ` environment variable, and in UTC when `TZ` is unset or empty. A wall-clock time that does not exist because of a daylight-saving change SHALL be skipped. A wall-clock time that occurs twice SHALL run once, at its first occurrence. Set identifiers and manifest timestamps SHALL stay in UTC whatever the time zone.

#### Scenario: Local time zone
- **WHEN** `TZ` is `Europe/Berlin` and `PGL_SCHEDULE` is `0 2 * * *`, in winter
- **THEN** runs start at 01:00 UTC and their set identifiers carry the UTC time

#### Scenario: Skipped hour
- **WHEN** `TZ` is `Europe/Berlin`, `PGL_SCHEDULE` is `30 2 * * *`, and the clocks go forward from 02:00 to 03:00 that night
- **THEN** no run happens that night, and the next run is at 02:30 the following night

#### Scenario: Repeated hour
- **WHEN** `TZ` is `Europe/Berlin`, `PGL_SCHEDULE` is `30 2 * * *`, and the clocks go back from 03:00 to 02:00 that night
- **THEN** exactly one run happens that night

### Requirement: Scheduled runs never overlap
A scheduled run SHALL NOT start while the previous one is still running. Every time that matches the schedule while a run is in progress SHALL be skipped and not run later. When at least one time was skipped, one warning SHALL be logged when the run ends, giving the number skipped and the next run time. The next run SHALL be the first matching time after the previous run ended.

#### Scenario: Long run
- **WHEN** `PGL_SCHEDULE` is `0 * * * *` and the 10:00 run takes 2 hours 20 minutes
- **THEN** no run starts at 11:00 or 12:00, a warning says that 2 scheduled runs were skipped, and the next run starts at 13:00

### Requirement: A failed run does not stop the scheduler
A run that fails or is partial SHALL be reported as a `backup` run is reported (log, retention outcome and heartbeat), and the scheduler SHALL wait for the next matching time and run again. A run that cannot start because the server or the bucket is unreachable SHALL be treated the same way.

#### Scenario: Server down for one run
- **WHEN** the server is unreachable at the 02:00 run and reachable at the next day's 02:00 run
- **THEN** the first run is reported as failed, the process keeps running, and the second run writes a complete set

### Requirement: Each scheduled run is reported in the log
Each scheduled run SHALL log its start, and at its end one line giving the set identifier, set status, number of databases stored out of those selected, duration, retention result and next run time. `schedule` SHALL write nothing to standard output.

#### Scenario: Run outcome logged
- **WHEN** a scheduled run stores 3 of 3 databases
- **THEN** a log line gives the set identifier, status `complete`, `3/3`, the duration and the next run time, and standard output stays empty

### Requirement: The scheduler stops cleanly on a signal
On an interrupt or termination signal while no run is in progress, `schedule` SHALL exit promptly with code 0. On a signal during a run, the run SHALL be stopped as an interrupted backup run is (client tool stopped, upload aborted, no manifest written), a failure heartbeat SHALL be attempted when a heartbeat is configured, and `schedule` SHALL exit with code 1.

#### Scenario: Stopped while idle
- **WHEN** the process receives a termination signal between runs
- **THEN** it exits within one second with code 0

#### Scenario: Stopped during a run
- **WHEN** the process receives a termination signal while a database is being dumped
- **THEN** the client tool process ends, the upload in progress is aborted, no manifest exists for the set, and the exit code is 1
