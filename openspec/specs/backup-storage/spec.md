# backup-storage Specification

## Purpose

Defines how pg-lifeboat uses an S3-compatible bucket as a backup store: where objects are placed, what the manifest records and guarantees, how data is uploaded without local disk, and how stored backup sets are found and classified.

## Requirements

### Requirement: Backup sets are stored under a per-server path
The system SHALL store each backup set under `<prefix>/<server-id>/<set-id>/` in the configured bucket, where `<prefix>` is the configured key prefix (omitted, with no leading separator, when empty), `<server-id>` is the server identifier, and `<set-id>` is the UTC start time of the run in the form `YYYY-MM-DDTHHMMSSZ`. Within a set the manifest SHALL be `manifest.json`, the roles and tablespaces file SHALL be `globals.sql.zst`, and each database dump SHALL be `databases/<encoded-name>.dump.zst`.

#### Scenario: Layout with a prefix
- **WHEN** the prefix is `pg`, the server identifier is `prod-main`, a run starts at 02:00:00 UTC on 7 December 2026 and backs up database `app`
- **THEN** the objects are `pg/prod-main/2026-12-07T020000Z/manifest.json`, `pg/prod-main/2026-12-07T020000Z/globals.sql.zst` and `pg/prod-main/2026-12-07T020000Z/databases/app.dump.zst`

#### Scenario: Layout without a prefix
- **WHEN** the prefix is empty and the server identifier is `prod-main`
- **THEN** every key begins with `prod-main/`

#### Scenario: Several servers share a bucket
- **WHEN** two servers with identifiers `a` and `b` back up to the same bucket and prefix
- **THEN** listing the sets of `a` shows none of the sets of `b`

### Requirement: Database names map to unambiguous object keys
The system SHALL derive `<encoded-name>` from the database name by keeping ASCII letters, digits, `.`, `_` and `-` unchanged and replacing every other byte of the UTF-8 name with `%` followed by two uppercase hexadecimal digits. Two different database names SHALL never produce the same key. The manifest SHALL record both the real name and the key, and readers SHALL locate a dump by the key recorded in the manifest.

#### Scenario: Plain name
- **WHEN** the database is named `app_production`
- **THEN** its key ends with `databases/app_production.dump.zst`

#### Scenario: Name with special characters
- **WHEN** the database is named `sales/eu 2026`
- **THEN** its key ends with `databases/sales%2Feu%202026.dump.zst` and the manifest records the name `sales/eu 2026`

### Requirement: The manifest is written last and marks the set as usable
The system SHALL write `manifest.json` only after every other object of the set has been uploaded or abandoned. A set with a manifest is a recorded set; a set path that holds objects but no manifest is an incomplete set and SHALL NOT be offered for restore.

#### Scenario: Manifest follows the data
- **WHEN** a backup run finishes
- **THEN** every object the manifest refers to already exists in the bucket at the moment the manifest appears

#### Scenario: Run dies before the manifest
- **WHEN** a backup run is killed after uploading one database and before writing the manifest
- **THEN** the set is reported as `incomplete` and cannot be selected for restore

### Requirement: The manifest describes the set completely
The manifest SHALL be an unencrypted JSON document with `format_version` 1 containing at least:

| Field | Content |
| --- | --- |
| `format_version` | `1` |
| `set_id` | The set identifier |
| `status` | `complete`, `partial` or `failed` |
| `started_at`, `finished_at` | UTC timestamps of the run |
| `server` | Server identifier, full version and version number |
| `tool` | pg-lifeboat version and the client tool version used |
| `compression` | `zstd` |
| `encryption` | `null` |
| `globals` | Status, and when stored: key, stored size in bytes, SHA-256 of the stored object, and whether role passwords are included |
| `databases` | One entry per selected database |

Each database entry SHALL carry the name, status (`ok` or `failed`), and the owner, encoding, collation, character type, locale provider, provider locale and ICU rules of the database. An entry with status `ok` SHALL also carry its key, stored size in bytes, SHA-256 of the stored object and dump duration. An entry with status `failed` SHALL carry an error message and SHALL NOT carry a key.

#### Scenario: Successful database entry
- **WHEN** database `app` is dumped successfully
- **THEN** its manifest entry has status `ok`, a key, a byte count equal to the stored object's size, and a SHA-256 equal to the hash of the stored object's bytes

#### Scenario: Failed database entry
- **WHEN** the dump of database `broken` fails
- **THEN** its manifest entry has status `failed` and an error message, has no key, and no object for `broken` exists in the set

#### Scenario: Manifest readable without secrets
- **WHEN** a manifest is fetched with read access to the bucket and nothing else
- **THEN** it can be parsed and every field above can be read

### Requirement: Set status reflects what the set contains
The status of a recorded set SHALL be `complete` when the roles file and every selected database were stored successfully, `failed` when no database was stored successfully, and `partial` in every other case.

#### Scenario: Everything stored
- **WHEN** the roles file and all three selected databases are stored
- **THEN** the status is `complete`

#### Scenario: One database failed
- **WHEN** two of three selected databases are stored and one fails
- **THEN** the status is `partial`

#### Scenario: Only the roles file failed
- **WHEN** every selected database is stored but the roles file is not
- **THEN** the status is `partial`

#### Scenario: Nothing stored
- **WHEN** every selected database fails
- **THEN** the status is `failed`

### Requirement: Manifests from a newer format are rejected
The system SHALL refuse to use a manifest whose `format_version` is greater than the version it understands, with an error naming the set, the version found and the version supported. A manifest that cannot be parsed SHALL be reported as unreadable for that set without preventing other sets from being listed.

#### Scenario: Newer format
- **WHEN** a set's manifest has `format_version` 2
- **THEN** restoring that set fails with an error naming the set and both version numbers

#### Scenario: Corrupt manifest among good ones
- **WHEN** one set's manifest is not valid JSON and two other sets are intact
- **THEN** listing shows the two intact sets and marks the third as `unreadable`

### Requirement: Uploads stream without local disk and with bounded memory
The system SHALL upload data whose size is not known in advance without writing it to local disk and without holding the whole object in memory. The memory used to buffer an upload SHALL have a fixed upper bound that does not depend on the size of the object. A single object of at least 2 TiB SHALL be storable.

#### Scenario: Object larger than memory
- **WHEN** a stream several times larger than the memory available to the process is uploaded
- **THEN** the upload succeeds and no file is created on local disk

#### Scenario: Read-only filesystem
- **WHEN** an upload runs in a container whose root filesystem is read-only and which has no writable volume
- **THEN** the upload succeeds

### Requirement: A failed upload leaves no object behind
When an upload fails or is cancelled, the system SHALL abort it so that no object exists at its key and no partial upload remains pending, and SHALL report the failure with the bucket and key.

#### Scenario: Source fails mid-stream
- **WHEN** the data source fails after part of an object has been sent
- **THEN** no object exists at that key and no multipart upload for it remains open

#### Scenario: Cancelled upload
- **WHEN** the run is interrupted during an upload
- **THEN** the upload in progress is aborted before the process exits

### Requirement: Stored data is verified when read back
When reading a stored object for restore, the system SHALL compare the object's size and SHA-256 with the manifest and SHALL treat any difference as a failure of that object.

#### Scenario: Object altered after backup
- **WHEN** a dump object's bytes differ from those recorded in the manifest
- **THEN** reading it for restore fails with an error stating that the checksum does not match

### Requirement: Sets are found per server, newest first
The system SHALL find the sets stored for a server identifier and return them newest first by set identifier, each classified as `complete`, `partial`, `failed`, `incomplete` (no manifest) or `unreadable`. The latest complete set SHALL be the newest set whose status is `complete`.

#### Scenario: Latest complete skips newer partial
- **WHEN** the newest set is `partial` and the one before it is `complete`
- **THEN** the latest complete set is the older one

#### Scenario: No sets
- **WHEN** nothing is stored for the server identifier
- **THEN** the result is empty and is not an error

### Requirement: Backup needs write access only
Writing a backup set SHALL require only permission to create objects and to create, complete and abort multipart uploads under the server's path. It SHALL NOT require permission to list, read or delete objects.

#### Scenario: Write-only credentials
- **WHEN** a backup runs with credentials that allow writing objects but not listing, reading or deleting them
- **THEN** the backup completes and its manifest is written

### Requirement: Any S3-compatible endpoint can be used
The system SHALL work with Amazon S3 and with S3-compatible services reached through a configured endpoint, including services that require path-style addressing. Storage errors SHALL name the bucket and the key or path involved and SHALL NOT contain credentials.

#### Scenario: Custom endpoint with path-style addressing
- **WHEN** an endpoint is configured and path-style addressing is enabled
- **THEN** requests are sent to that endpoint with the bucket name in the path

#### Scenario: Bucket missing
- **WHEN** the configured bucket does not exist
- **THEN** the operation fails with an error naming the bucket
