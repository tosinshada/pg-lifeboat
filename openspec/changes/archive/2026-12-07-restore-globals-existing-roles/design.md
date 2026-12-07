# Design

## Context

See proposal.md for the motivation. Current state of the code this change touches:

- `restore.Run` (`internal/restore/run.go`) does these steps in order:
  1. chooses the set;
  2. connects to the target;
  3. takes a `snapshot` of it (version, connection database, role names, databases);
  4. calls `Build`, which is pure and turns the manifest, options and snapshot into a plan or a refusal;
  5. runs the executor.
- The executor's `applyRoles` streams the roles object from storage through `feedObject` into `psql` on standard input. The SHA-256 check happens during that stream, so a mismatch is found only after `psql` has already run part of the file.
- `psql` runs with `ON_ERROR_STOP=0` and `VERBOSITY=verbose`. `ParsePsqlError` (`roles.go`) reads SQLSTATEs from stderr, and 42710 (duplicate object) is tolerated.
- `Options.Globals` is a `bool`. `Build` skips the owner-role check entirely when it is set.
- The roles file is plain `pg_dumpall --globals-only` output. The captured samples are in `internal/restore/testdata/globals-{14,19}.sql`. For each role, the file has:
  - `CREATE ROLE r;` followed by `ALTER ROLE r WITH <attributes> [PASSWORD '...'];`;
  - optionally `ALTER ROLE r SET ...` under "User Configurations";
  - in other sections: `GRANT a TO b ...` memberships, tablespaces, `\restrict`/`\unrestrict` and `SET` lines.
- `pg_dumpall` writes each statement on a single line, with identifiers quoted only when needed (`fmtId`). Comments on roles (`COMMENT ON ROLE`) and security labels can contain newlines inside a string literal.

## Goals / Non-Goals

**Goals:**
- The roles file is read, verified and classified before anything on the target changes.
- Statements are skipped per role, so no statement for an existing role, or for the connecting role, ever reaches `psql`.
- Existing streaming and error-reporting behaviour (SQLSTATE parsing, the partial result) is reused unchanged.

**Non-Goals:**
- Merging attributes. An existing role never receives a subset of the source's attributes, for example a password but not SUPERUSER.
- Filtering memberships or tablespaces. They apply as written, even when they involve existing roles.
- Changing what backup stores, or the manifest.
- Supporting roles files that were not produced by `pg_dumpall --globals-only`.

## Decisions

### D1. Parse the roles file into statements with a small quote-aware splitter

The file is split into units of two kinds:
- **psql meta-command lines:** a line starting with `\`, outside any statement.
- **SQL statements:** text up to a `;` that is outside single quotes, double quotes and dollar quotes.

Every unit keeps its original bytes, so the filtered script is the source text with some units removed. Nothing is regenerated.

Alternatives considered:
- A line-based filter. It is simpler, but breaks on a comment or security label with a newline in its text.
- A full SQL parser such as pg_query. It adds a cgo dependency for a file whose grammar is fixed by `pg_dumpall`.

### D2. Classify each statement by its leading keywords

| Statement starts with | Class | Attributed to |
| --- | --- | --- |
| `CREATE ROLE`, `CREATE USER`, `CREATE GROUP` | role | the next identifier |
| `ALTER ROLE`, `ALTER USER`, `ALTER GROUP` (`WITH`, `SET`, `RESET`, `IN DATABASE`, `RENAME`) | role | the next identifier |
| `COMMENT ON ROLE`, `SECURITY LABEL [FOR p] ON ROLE` | role | the identifier after `ROLE` |
| `DROP ROLE`, `DROP USER`, `DROP GROUP` | refusal | none |
| anything else (`SET`, `GRANT`, `REVOKE`, tablespace statements, parameter privileges) | pass-through | none |

An identifier is either an unquoted word or a double-quoted name with `""` escapes. It is compared after unquoting with the names from the target snapshot.

A role-class statement whose identifier cannot be read is a refusal, and so is any `DROP` of a role (D7). This is the "role statement restore cannot attribute" case in the spec.

Statements that are not about roles pass through unchanged, because a future `pg_dumpall` may add other global objects. Rejecting unknown statements would make old binaries refuse new backups for no safety gain.

### D3. Filter rule

Let `existing` be the target's role names from the snapshot, and `self` the connection's `session_user`.

For each role-class statement attributed to `r`:

| Mode | Kept when |
| --- | --- |
| missing | `r` is not in `existing` and `r` ≠ `self` |
| replace | `r` ≠ `self` |

Pass-through units are always kept.

The parser also produces the role lists the summary needs:
- `File`: every role with a `CREATE` in the file.
- `Created`: in missing mode, `File` minus `existing`. In replace mode, the same set, and those roles are reported as created.
- `Unchanged`: in missing mode, `File` ∩ (`existing` ∪ {`self`}). In replace mode, {`self`} ∩ `File`, which also drives the replace-mode warning.

`session_user` is used rather than `current_user` because the password check applies to the login role. A `SET ROLE` in the connection options must not move the safeguard to another role.

### D4. Read and verify the roles file during planning

When `--globals` is given, `Run` does these steps after `snapshot` and before `Build`:
1. downloads the roles object into memory, with a cap of 64 MiB;
2. checks its SHA-256 and size against the manifest;
3. decompresses it;
4. parses it (D1/D2).

`Build` receives the parsed file. It stays pure and testable, and adds these refusals:
- the object is missing or cannot be read;
- the checksum does not match (a `ChecksumError`, as today);
- the file exceeds the cap;
- a statement is unattributable or drops a role.

These refusals are the same kind `Build` already produces, so they exit 1 with nothing changed.

The executor feeds the filtered bytes to `psql` from a `bytes.Reader` and no longer calls `feedObject` for the roles object. Database archives still stream as before.

Alternative considered: keep streaming and filter on the fly. It was rejected because the checksum would then still be known only after part of the file had run, which is the failure mode the spec now forbids.

The memory cost is bounded and small: roles files are kilobytes even with thousands of roles.

### D5. Owner-role check uses the parsed file

The check in `Build` runs whenever `--no-owner` is absent:
- Without `--globals`, owners must be in `existing`.
- With `--globals`, owners must be in `existing` ∪ `File`.

The refusal message names the missing roles. It mentions `--globals` only when that flag was not given, and always mentions `--no-owner`.

### D6. Flag shape: a string flag with a no-value default

`--globals` becomes a pflag string flag with `NoOptDefVal = "missing"`:
- `--globals` and `--globals=missing` select missing mode.
- `--globals=replace` selects replace mode.
- Absence means off.
- Any other value is a usage error (exit 2) that names `missing` and `replace`.

As with every `NoOptDefVal` flag, `--globals replace` (with a space) parses `replace` as a positional argument. `restore` takes no arguments, so that is a usage error too, and the error message suggests `--globals=replace`.

In `restore.Options`, `Globals bool` becomes `Globals GlobalsMode`, with the values `GlobalsOff`, `GlobalsMissing` and `GlobalsReplace`.

Alternative considered: a separate `--globals-replace` boolean. It was rejected because it allows a meaningless combination, and the user asked for `--globals=replace`.

### D7. Refuse role drops

A roles file from this tool never contains `DROP ROLE`, since backup does not pass `--clean` to `pg_dumpall`. If one appears, the file was not produced by this tool, or the tool changed. Silently applying a drop, or skipping it, would both be wrong, so it is a refusal.

### D8. Summary and logs

The restore summary's `Roles file:` line reports the mode and counts, for example `applied (missing only): 2 created, 3 unchanged`. Two indented lists follow it, `Created:` and `Left unchanged:`. Each is omitted when empty.

Replace mode logs one warning naming `self` when `self` appears in the file. The existing passwords warning keeps its wording but says "roles it creates", as the spec requires.

## Risks / Trade-offs

- **[Risk]** A future `pg_dumpall` adds a role statement form that D2 does not recognise, such as a new `ALTER ROLE` variant. → It still starts with `ALTER ROLE <ident>`, so it is attributed and filtered correctly. A form that does not start with a known prefix but alters a role would pass through. Unit tests pin the classification against every captured major. CI runs e2e on 14 and 19, and new samples are captured when a major is added.
- **[Risk]** Memberships are applied to existing roles in missing mode, so an existing role can gain memberships. → This is documented in the README and the spec. It never changes passwords or attributes, which is the failure being fixed.
- **[Trade-off]** In missing mode, an existing role whose attributes differ from the source's, for example NOLOGIN on the target and LOGIN on the source, keeps the target's attributes, and the restore still reports success. → The summary lists it as unchanged. Operators who want the source's attributes use `--globals=replace`.
- **[Risk]** The connecting role connects through a pooler, where `session_user` is the pooler's role. → The safeguard protects that role, which is the one whose password the rest of the restore needs, so the outcome is still correct.
- **[Trade-off]** `--globals` changes meaning for existing scripts. → This is marked BREAKING in the proposal and README. No release has shipped `--globals` yet; it exists only on this branch.

## Migration Plan

- There is no data migration. Sets taken before this change restore with the new rules, since the roles file format is unchanged.
- The README "Known limitations" entry is replaced by a description of both modes.
- Rollback: `--globals=replace` restores the previous behaviour, except for the connecting-role safeguard.
- This change must be archived after `backup-and-restore`, whose requirements it modifies.
