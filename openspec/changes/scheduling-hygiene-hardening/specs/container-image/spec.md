# Spec Delta

## ADDED Requirements

### Requirement: Image runs the scheduler by default
When the container is started without a command, the image SHALL run `pg-lifeboat schedule`. A command given to `docker run <image>` SHALL replace this default.

#### Scenario: No command given
- **WHEN** the container is started with connection and storage settings and `PGL_SCHEDULE`, and no command
- **THEN** the scheduler starts and the container keeps running

#### Scenario: No command and no schedule
- **WHEN** the container is started without a command and without `PGL_SCHEDULE`
- **THEN** an error naming `PGL_SCHEDULE` is written and the container exits with code 2

### Requirement: Image supports schedule time zones
The image SHALL be able to evaluate the schedule in any IANA time zone named by `TZ`, without depending on time-zone files in the base image.

#### Scenario: Time zone on a read-only filesystem
- **WHEN** the container runs `check` with `TZ` of `America/New_York`, a `PGL_SCHEDULE` and a read-only root filesystem
- **THEN** the report shows the next run time in that time zone and the exit code is 0
