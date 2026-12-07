# Proposal

## Why

`restore --globals` replays the source's roles file as-is. For a role that already exists on the target, `CREATE ROLE` fails harmlessly, but the `ALTER ROLE ... WITH ... PASSWORD` that follows succeeds. It replaces the role's attributes and password with the source's.

When the target's connecting role (usually `postgres`) also exists on the source, its password changes partway through the restore. Every database step after that fails to log in, and the target is left with a credential nobody asked to change. This was reproduced with the README walkthrough in the `backup-and-restore` change and is currently documented only as a known limitation. It should be fixed before `--globals` is used against a real server.

## What Changes

- **BREAKING (behaviour of `--globals`):** `--globals` now creates only the roles that are missing on the target. For every role that already exists there, it skips the role's statements in the roles file: `CREATE ROLE`, `ALTER ROLE ... WITH` (attributes and password) and `ALTER ROLE ... SET` (per-role settings). Role memberships and tablespaces still apply. The summary lists the roles created and the existing roles left unchanged.
- New `--globals=replace` keeps the previous behaviour of applying the roles file as written. Existing roles get the source's attributes, passwords and settings.
- In both modes, the statements for the target connection's own role are never applied. Replace mode warns that this role was left unchanged. Changing it would break the rest of the restore and could lock the operator out.
- The roles file is downloaded, verified against the manifest and parsed during planning, before anything changes. A file that cannot be verified, or that contains a role statement pg-lifeboat cannot classify, becomes a refusal (exit 1, nothing changed), not a mid-restore failure.
- The owner-role check becomes exact. With `--globals`, an owner role must already exist on the target or be created by the roles file. Previously pg-lifeboat assumed the roles file would create it.

Assumptions recorded here:
- `--globals` with no value means "missing". `--globals=missing` is accepted as an explicit spelling.
- This change modifies requirements that `backup-and-restore` adds, so it must be archived after that change.

## Capabilities

### New Capabilities

None.

### Modified Capabilities

- `restore`: the "Roles are restored only on request" requirement gains the create-missing default, the replace mode, the connecting-role rule and planning-time verification. "Ownership and privileges can be left out" checks owners against the roles file's contents.
- `cli`: the `--globals` row of the restore command's flag table becomes `--globals[=missing|replace]`, and an invalid value is a usage error.

## Impact

- Code:
  - `internal/restore`: roles-file parser and filter; plan gains the roles mode and the role lists; the executor feeds the filtered script to `psql`.
  - `internal/cli/restore.go`: flag parsing and summary line.
  - README: the known limitation is replaced by a description of the two modes.
- Tests:
  - Unit tests run the filter over the captured PostgreSQL 14 and 19 samples in `internal/restore/testdata`.
  - New e2e scenarios with different superuser passwords on the source and target.
- No storage or manifest format change. Backups taken before this change restore the same way.
