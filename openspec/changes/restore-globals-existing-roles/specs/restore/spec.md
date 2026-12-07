# Spec Delta

## MODIFIED Requirements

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
