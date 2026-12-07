# Spec Delta

## MODIFIED Requirements

### Requirement: Restore command
The system SHALL provide a `restore` command with these flags:

| Flag | Default | Meaning |
| --- | --- | --- |
| `--set <latest\|set-id>` | `latest` | The set to restore; `latest` is the latest complete set |
| `--databases <all\|a,b,c>` | `all` | The databases to restore |
| `--target-url <connection string>` | none | The server to restore onto; overrides `PGL_RESTORE_TARGET_URL` |
| `--rename <old:new>` | none | Restore `old` as `new`; repeatable |
| `--globals[=missing\|replace]` | off | Apply the roles file first. `--globals` alone means `missing`: create missing roles and leave existing ones unchanged. `replace` also overwrites existing roles |
| `--clean` | off | Drop and recreate existing target databases |
| `--no-owner` | off | Do not restore ownership |
| `--no-acl` | off | Do not restore access privileges |

It SHALL write the restore summary to standard output. An invalid flag value SHALL be a usage error.

#### Scenario: Default restore
- **WHEN** `pg-lifeboat restore` runs with no flags
- **THEN** every database of the latest complete set is restored onto the configured server

#### Scenario: Malformed rename
- **WHEN** `pg-lifeboat restore --rename app` runs
- **THEN** an error explaining the `old:new` form is written to standard error and the exit code is 2

#### Scenario: Target from flag
- **WHEN** both `--target-url` and `PGL_RESTORE_TARGET_URL` are given
- **THEN** the server named by `--target-url` is the target

#### Scenario: Globals mode
- **WHEN** `pg-lifeboat restore --globals=replace` runs
- **THEN** the roles file is applied in replace mode

#### Scenario: Invalid globals mode
- **WHEN** `pg-lifeboat restore --globals=all` runs
- **THEN** an error naming the accepted values `missing` and `replace` is written to standard error and the exit code is 2
