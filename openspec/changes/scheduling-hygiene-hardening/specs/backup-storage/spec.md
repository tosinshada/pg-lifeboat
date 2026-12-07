# Spec Delta

## MODIFIED Requirements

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
| `encryption` | `null` for an unencrypted set; for an encrypted set, an object with `method` (`age`) and `recipients` (the age recipients the set was encrypted to) |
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

#### Scenario: Manifest of an encrypted set
- **WHEN** an encrypted set's manifest is fetched with read access to the bucket and no encryption identity
- **THEN** it can be parsed, every field above can be read, and `encryption` names `age` and the recipients

### Requirement: Backup needs write access only
When no retention rule is configured, writing a backup set SHALL require only permission to create objects and to create, complete and abort multipart uploads under the server's path. It SHALL NOT require permission to list, read or delete objects. When a retention rule is configured, a backup SHALL also require permission to list, read and delete objects under the server's path.

#### Scenario: Write-only credentials
- **WHEN** a backup runs with no retention rule and with credentials that allow writing objects but not listing, reading or deleting them
- **THEN** the backup completes and its manifest is written

#### Scenario: Retention with write-only credentials
- **WHEN** a backup runs with a retention rule and with credentials that allow writing objects but not listing them
- **THEN** the set and its manifest are written, retention fails with an error naming the denied operation, and the exit code is 1
