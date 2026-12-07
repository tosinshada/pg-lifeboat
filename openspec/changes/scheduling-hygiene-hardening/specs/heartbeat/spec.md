# Spec Delta

## Purpose

Reports the outcome of every backup run to an external monitoring URL, so that a failed or missing backup raises an alert without anyone reading the logs.

## ADDED Requirements

### Requirement: Every backup run pings the heartbeat URL
When `PGL_HEARTBEAT_URL` is set, every backup run (the `backup` command and each `schedule` run) SHALL send one heartbeat after the run, including its retention, has finished. The run SHALL count as a success only when its set is `complete` and retention, if configured, succeeded. Every other outcome SHALL count as a failure: a `partial` or `failed` set, a manifest that could not be written, a retention failure, a run that could not start (for example the server or bucket was unreachable), and an interrupted run. A configuration error SHALL NOT send a heartbeat. Without `PGL_HEARTBEAT_URL`, no heartbeat SHALL be sent.

#### Scenario: Complete backup
- **WHEN** a backup stores every database and the roles file
- **THEN** one request is sent to the heartbeat URL

#### Scenario: Partial backup
- **WHEN** a backup stores two of three databases
- **THEN** one request is sent to the failure URL

#### Scenario: Server unreachable
- **WHEN** a backup cannot connect to the server
- **THEN** one request is sent to the failure URL

### Requirement: The failure URL is the heartbeat URL with `/fail` appended
A success SHALL be reported by a request to `PGL_HEARTBEAT_URL` as given. A failure SHALL be reported by a request to the same URL with the path segment `fail` appended to its path, keeping its query string.

#### Scenario: Plain URL
- **WHEN** `PGL_HEARTBEAT_URL` is `https://hc-ping.com/0f3a` and a run fails
- **THEN** the request goes to `https://hc-ping.com/0f3a/fail`

#### Scenario: URL with a trailing slash and a query
- **WHEN** `PGL_HEARTBEAT_URL` is `https://status.example.com/ping/abc/?source=pgl` and a run fails
- **THEN** the request goes to `https://status.example.com/ping/abc/fail?source=pgl`

### Requirement: Heartbeat requests are bounded and never change the outcome
A heartbeat SHALL be an HTTP `GET` request. Each attempt SHALL time out after 10 seconds. A network error or an HTTP status of 429 or 5xx SHALL be retried, up to 3 attempts in total, with a delay between attempts. Any other non-2xx status SHALL NOT be retried. When the heartbeat cannot be delivered, a warning SHALL be logged, and the run's exit code SHALL be the same as it would be without a heartbeat. After an interrupt or termination signal, the failure heartbeat SHALL be attempted once, with at most 5 seconds allowed.

#### Scenario: Monitoring service down
- **WHEN** a backup completes and the heartbeat URL answers 503 three times
- **THEN** three attempts are made, a warning is logged, and the exit code is 0

#### Scenario: Wrong URL
- **WHEN** a backup completes and the heartbeat URL answers 404
- **THEN** one attempt is made, a warning is logged, and the exit code is 0

### Requirement: The heartbeat URL is treated as a secret
The heartbeat URL usually contains a token, so the system SHALL NOT write its path, query or user information to logs, reports or error messages. Wherever the heartbeat is mentioned, only its scheme and host SHALL be shown.

#### Scenario: Debug logging
- **WHEN** `PGL_LOG_LEVEL` is `debug`, `PGL_HEARTBEAT_URL` is `https://hc-ping.com/0f3a-secret`, and a backup runs
- **THEN** no line of output contains `0f3a-secret`
