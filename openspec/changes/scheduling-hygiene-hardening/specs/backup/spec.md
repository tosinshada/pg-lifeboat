# Spec Delta

## MODIFIED Requirements

### Requirement: The outcome is reported and reflected in the exit code
A backup run SHALL write a summary to standard output naming the set identifier, the set status, and for each database its status, stored size and duration. When retention is configured, the summary SHALL also give the number of sets deleted and any retention error. It SHALL log the start and end of each database. The exit code SHALL be 0 when the set is `complete`, 3 when it is `partial`, and 1 when it is `failed`, when the manifest could not be written, or when retention failed, whatever the set's status.

#### Scenario: Complete run
- **WHEN** every database and the roles file are stored
- **THEN** the summary shows status `complete` and the exit code is 0

#### Scenario: Partial run
- **WHEN** one of several databases fails
- **THEN** the summary names the failed database and the exit code is 3

#### Scenario: Manifest cannot be written
- **WHEN** all dumps are stored but writing the manifest fails
- **THEN** an error naming the manifest key is written to standard error and the exit code is 1

#### Scenario: Retention fails after a complete run
- **WHEN** every database is stored and retention then fails to delete an old set
- **THEN** the summary shows status `complete` and the retention error, and the exit code is 1

## ADDED Requirements

### Requirement: Retention and the heartbeat follow each run
After a backup run has written its manifest, it SHALL apply retention when retention is configured, and then send the heartbeat when one is configured. The heartbeat SHALL reflect the outcome of the backup and of retention together. A run that stops before writing its manifest SHALL skip retention and SHALL still send a failure heartbeat.

#### Scenario: Order of steps
- **WHEN** a backup with retention and a heartbeat configured stores a complete set
- **THEN** the manifest is written first, old sets are deleted next, and the heartbeat is sent last

#### Scenario: Manifest write fails
- **WHEN** writing the manifest fails and retention and a heartbeat are configured
- **THEN** no set is deleted and the failure heartbeat is sent
