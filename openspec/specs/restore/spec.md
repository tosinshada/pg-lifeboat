# restore Specification

## Purpose

Defines how pg-lifeboat restores from a stored backup set: which set and databases are restored, onto which server, how databases are created, and the rules that keep a restore from destroying data it was not asked to replace.

## Requirements

### Requirement: The set to restore is the latest complete one unless named
Restore SHALL use the latest complete set of the server identifier by default. A set SHALL be selectable by its identifier, and a `partial` set SHALL be restorable only when named. Sets that are `failed`, `incomplete` or `unreadable` SHALL NOT be restorable.

#### Scenario: Default set
- **WHEN** restore runs without naming a set and the newest set is `partial` while the previous one is `complete`
- **THEN** the previous, complete set is restored

#### Scenario: Partial set named
- **WHEN** restore names a `partial` set
- **THEN** the databases stored successfully in that set are restored

#### Scenario: No complete set
- **WHEN** restore runs without naming a set and no `complete` set exists
- **THEN** restore fails with an error saying so and listing how to name a set, and the target server is unchanged

#### Scenario: Unknown set
- **WHEN** restore names a set identifier that does not exist
- **THEN** restore fails with an error naming the identifier

### Requirement: The databases to restore are all stored ones or a named subset
Restore SHALL restore every database stored successfully in the set by default, or exactly the databases named. Naming a database that is not in the set, or that failed in the set, SHALL be an error naming every such database. The backup-time selection settings SHALL NOT affect restore.

#### Scenario: Subset
- **WHEN** the set holds `app`, `analytics` and `postgres` and restore names `app`
- **THEN** only `app` is restored

#### Scenario: Database not in the set
- **WHEN** restore names `ghost` and the set has no such database
- **THEN** restore fails with an error naming `ghost`, and the target server is unchanged

#### Scenario: All from a partial set
- **WHEN** a named `partial` set holds `a` stored and `b` failed, and no databases are named
- **THEN** `a` is restored and a warning says `b` is not available in the set

### Requirement: Restore targets the source server or another one
Restore SHALL write to the server given as the restore target, or to the configured source server when no target is given. When a target is given, restore SHALL NOT connect to the source server and SHALL NOT need its connection settings.

#### Scenario: Different server
- **WHEN** a restore target is given and the source server no longer exists
- **THEN** the databases are restored onto the target

#### Scenario: Same server
- **WHEN** no restore target is given
- **THEN** the databases are restored onto the configured server

### Requirement: Client tools match the target, and downgrades are refused
Restore SHALL use the client tools matching the target server's major version. It SHALL refuse to restore a set onto a target whose major version is lower than the major version of the server the set was taken from, or outside the supported range, with an error naming both versions.

#### Scenario: Upgrade restore
- **WHEN** a set taken from PostgreSQL 14 is restored onto PostgreSQL 19
- **THEN** the version 19 client tools are used and the restore proceeds

#### Scenario: Downgrade refused
- **WHEN** a set taken from PostgreSQL 17 is restored onto PostgreSQL 15
- **THEN** restore fails with an error naming versions 17 and 15, and the target server is unchanged

### Requirement: Every refusal happens before anything is changed
Restore SHALL evaluate the set, the database selection, the renames, the target version, the state of every target database and the presence of required roles before making any change to the target server. If any check fails, restore SHALL report every failed check and change nothing.

#### Scenario: One of three databases blocked
- **WHEN** three databases are selected and one target database is non-empty without `--clean`
- **THEN** restore fails naming that database, and neither of the other two is created or modified

### Requirement: Missing databases are created
When a target database does not exist, restore SHALL create it and restore into it. A database restored under its original name SHALL be recreated from the dump itself, including its owner, encoding, locale settings and the settings and privileges attached to the database. A database restored under a new name SHALL be created with the owner, encoding, collation, character type and locale provider recorded in the manifest, and a warning SHALL state that settings and privileges attached to the database itself are not carried over.

#### Scenario: Fresh server
- **WHEN** `app` is restored onto a server that has no database `app`
- **THEN** `app` exists afterwards with the owner and encoding it had on the source, and holds the dumped schema and data

#### Scenario: Created under a new name
- **WHEN** `app` is restored as `app_restored` onto a server without `app_restored`
- **THEN** `app_restored` exists with the owner, encoding and collation recorded for `app`, and holds the dumped schema and data

### Requirement: Existing data is never overwritten without `--clean`
When a target database exists and is empty, restore SHALL restore into it. When it exists and contains user-created objects, restore SHALL refuse unless `--clean` is given. A database counts as empty when it has no user-created relations, routines, types or schemas beyond those present in a newly created database.

#### Scenario: Non-empty target
- **WHEN** the target database `app` contains a table and `--clean` is not given
- **THEN** restore fails with an error naming `app` and mentioning `--clean`, and `app` is unchanged

#### Scenario: Empty target
- **WHEN** the target database `app` exists and contains no user-created objects
- **THEN** the dump is restored into it without dropping it

### Requirement: `--clean` replaces the target database
With `--clean`, restore SHALL drop each existing target database and create it again before restoring. It SHALL refuse, before changing anything, to clean the database that its own target connection uses. If a database cannot be dropped because other sessions are connected to it, that database SHALL be recorded as failed with an error saying so, and restore SHALL continue with the others.

#### Scenario: Replace existing database
- **WHEN** the target database `app` contains tables that are not in the dump and `--clean` is given
- **THEN** after restore `app` contains exactly the dumped objects

#### Scenario: Cleaning the connection's database
- **WHEN** the target connection uses database `postgres`, `postgres` is selected and non-empty, and `--clean` is given
- **THEN** restore fails before changing anything, with an error advising a target connection to a different database

#### Scenario: Database in use
- **WHEN** `--clean` is given and another session is connected to target database `app`
- **THEN** `app` is recorded as failed with an error stating that it is in use, and `app` is unchanged

### Requirement: Databases can be renamed on restore
Restore SHALL accept one or more `old:new` rename pairs and restore database `old` from the set as database `new` on the target. A rename whose `old` is not among the databases being restored, an invalid pair, or two databases resolving to the same target name SHALL be an error.

#### Scenario: Restore beside the original
- **WHEN** `app` is restored with the rename `app:app_copy` onto the source server, where `app` exists
- **THEN** `app_copy` holds the dumped data and `app` is unchanged

#### Scenario: Rename of an unselected database
- **WHEN** only `app` is selected and the rename is `analytics:analytics_copy`
- **THEN** restore fails with an error naming `analytics`

#### Scenario: Colliding target names
- **WHEN** `a` and `b` are selected with the rename `a:b`
- **THEN** restore fails with an error stating that two databases would be restored as `b`

### Requirement: Roles are restored only on request
Restore SHALL apply the set's roles file to the target, before restoring any database, only when `--globals` is given. It SHALL support two modes:

- **missing** (the default for `--globals`): roles that do not exist on the target SHALL be created with the attributes, password and per-role settings recorded in the roles file. Roles that already exist on the target SHALL NOT be altered: no attribute, password or per-role setting of an existing role SHALL change.
- **replace** (`--globals=replace`): every role in the roles file SHALL be given the attributes, password and per-role settings recorded there, including roles that already exist on the target.

In both modes, role memberships and tablespaces in the roles file SHALL be applied, and the role used by the target connection SHALL NOT be altered. In replace mode, a warning SHALL say that this role was left unchanged.

Before changing anything, restore SHALL read the roles file and verify it against the manifest. Restore SHALL refuse, with nothing changed, when any of these holds:
- `--globals` is given and the set has no stored roles file;
- the roles file cannot be read;
- the roles file does not match the manifest;
- the roles file contains a role statement that restore cannot attribute to a role.

Statements that fail because the object already exists SHALL be tolerated. Any other failed statement SHALL be reported as an error, SHALL NOT stop the database restores, and SHALL make the overall result partial. When the roles file has no passwords, a warning SHALL say that the roles it creates have none. The summary SHALL list the roles created and, in missing mode, the existing roles left unchanged.

#### Scenario: Roles not requested
- **WHEN** restore runs without `--globals`
- **THEN** no role on the target is created or altered

#### Scenario: Roles already present
- **WHEN** `--globals` is given and every role in the file already exists on the target
- **THEN** the databases are restored and the exit code is 0

#### Scenario: Existing role keeps its password
- **WHEN** `--globals` is given, role `app` exists on both servers with different passwords, and the target connection uses role `postgres` with a password different from the source's
- **THEN** after restore `app` and `postgres` on the target still accept their previous passwords, every database is restored, and the summary lists `app` and `postgres` as left unchanged

#### Scenario: Missing role is created
- **WHEN** `--globals` is given and role `reporting` with a password exists in the roles file but not on the target
- **THEN** `reporting` exists on the target afterwards, can log in with the source's password, and holds the memberships recorded in the roles file

#### Scenario: Replace mode overwrites existing roles
- **WHEN** `--globals=replace` is given and role `app` exists on both servers with different passwords
- **THEN** after restore `app` on the target accepts the source's password

#### Scenario: Replace mode keeps the connecting role
- **WHEN** `--globals=replace` is given and the target connection's role `postgres` exists in the roles file with a different password
- **THEN** `postgres` keeps its target password, every database is restored, and a warning says that `postgres` was left unchanged

#### Scenario: Roles file altered
- **WHEN** `--globals` is given and the stored roles file does not match the manifest
- **THEN** restore fails with a checksum error before changing anything, and the exit code is 1

#### Scenario: Role statement fails for another reason
- **WHEN** `--globals` is given and a statement fails because the target role lacks the privilege to run it
- **THEN** the failure is logged as an error, the databases are still restored, and the exit code is 3

### Requirement: Ownership and privileges can be left out
Unless `--no-owner` is given, restore SHALL require, before changing anything, that the owner role of every database being restored either exists on the target or, when `--globals` is given, is created by the roles file. It SHALL fail naming the missing roles otherwise. With `--no-owner`, databases and their objects SHALL be owned by the connecting role. With `--no-acl`, access privileges recorded in the dump SHALL NOT be restored.

#### Scenario: Owner role missing
- **WHEN** `app` is owned by `app_owner` in the set, the target has no such role, and neither `--globals` nor `--no-owner` is given
- **THEN** restore fails naming `app_owner` and mentioning both flags, and the target is unchanged

#### Scenario: Owner role absent from the roles file
- **WHEN** `app` is owned by `app_owner`, the target has no such role, `--globals` is given, and the roles file does not create `app_owner`
- **THEN** restore fails naming `app_owner`, and the target is unchanged

#### Scenario: No owner
- **WHEN** `--no-owner` is given and the target has no role `app_owner`
- **THEN** `app` is restored and is owned by the connecting role

### Requirement: Restores are streamed and verified
Restore SHALL pass each dump from storage through decompression to the client tool as a stream, without writing it to local disk. It SHALL verify the stored object's size and SHA-256 against the manifest, and SHALL record the database as failed when they do not match, with an error stating that the restored database must not be trusted.

#### Scenario: Read-only filesystem
- **WHEN** restore runs in a container with a read-only root filesystem
- **THEN** the databases are restored

#### Scenario: Corrupted dump
- **WHEN** a dump object has been altered since backup
- **THEN** that database is recorded as failed with a checksum error

### Requirement: One failed database does not stop the restore
When restoring a database fails, or the client tool reports errors for it, restore SHALL record the database as failed with the client tool's error text and continue with the remaining databases, one at a time in name order.

#### Scenario: Middle database fails
- **WHEN** `a`, `b` and `c` are restored and `b` fails
- **THEN** `a` and `c` are restored and `b` is reported as failed

### Requirement: The outcome is reported and reflected in the exit code
Restore SHALL write a summary to standard output naming the set, the target server, and for each database its source name, target name, result and duration. The exit code SHALL be 0 when the roles step, if requested, and every database succeeded; 1 when a refusal prevented the restore from starting or no database was restored; and 3 otherwise.

#### Scenario: Everything restored
- **WHEN** all selected databases are restored without errors
- **THEN** the exit code is 0

#### Scenario: Some restored
- **WHEN** one of two databases fails
- **THEN** the summary shows one restored and one failed, and the exit code is 3

#### Scenario: Refused
- **WHEN** a pre-restore check fails
- **THEN** the exit code is 1

### Requirement: An interrupted restore stops promptly
On an interrupt or termination signal, restore SHALL stop the client tool it started, stop reading from storage, and exit with a non-zero code. The summary or log SHALL name the database that was being restored as not finished.

#### Scenario: Terminated during a restore
- **WHEN** the process receives a termination signal while database `app` is being restored
- **THEN** the client tool process ends, the exit code is not 0, and the output names `app` as not finished
