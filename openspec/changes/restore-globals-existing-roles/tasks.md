# Tasks

## 1. Roles file parser and filter

- [ ] 1.1 In `internal/restore`, add a quote-aware splitter that turns a roles file into psql meta-command lines and SQL statements, keeping each unit's original bytes (design D1). Verify with unit tests:
  - splitting and rejoining `globals-14.sql` and `globals-19.sql` reproduces them byte for byte;
  - a `COMMENT ON ROLE` literal containing `;` and a newline stays one statement;
  - double-quoted identifiers with `""` and dollar-quoted text are handled.
- [ ] 1.2 Add statement classification and role attribution per the design D2 table, including unquoting of identifiers. Verify with table-driven unit tests:
  - every statement in both samples is classified;
  - quoted, mixed-case and spaced role names are attributed;
  - `CREATE USER`, `ALTER GROUP`, `ALTER ROLE ... IN DATABASE ... SET` and `SECURITY LABEL FOR p ON ROLE` are role statements;
  - `DROP ROLE` and an unreadable identifier return the refusal error.
- [ ] 1.3 Add the filter with `GlobalsMissing` and `GlobalsReplace`. It produces the filtered script and the `File`, `Created` and `Unchanged` lists from design D3. Verify with unit tests on both samples:
  - with `existing={postgres, plain}` and `self=postgres`, missing mode keeps only the statements for `app_owner` and `reader`, plus the membership grant and the `\restrict`/`SET` lines;
  - replace mode drops only the `postgres` statements;
  - the filtered script contains no `PASSWORD` for a skipped role.

## 2. Planning

- [ ] 2.1 Replace `Options.Globals bool` with a `GlobalsMode` type (`GlobalsOff`, `GlobalsMissing`, `GlobalsReplace`) and update every caller. Verify `go build ./...` and the existing restore and CLI unit tests pass.
- [ ] 2.2 Add `SessionUser` to the restore `Session` interface and to `pgserver` (`SELECT session_user`), and record it in the snapshot `Target`. Verify:
  - the pgserver integration test asserts the value for the superuser and for an ordinary role on `PGL_TEST_PG_MAJOR` 14 and 19;
  - the restore fakes are updated.
- [ ] 2.3 In `Run`, when globals are requested, download the roles object into memory with the 64 MiB cap, check its size and SHA-256 against the manifest, decompress and parse it before `Build` (design D4). Pass the parsed file, or the read error, into `Build` as a refusal. Verify with unit tests on the in-memory storage fake:
  - a corrupted object, a missing object and an oversized object each give a `Refusal`;
  - in each case no executor step and no `psql` call ran.
- [ ] 2.4 Make the owner-role check in `Build` run whenever `--no-owner` is absent, checking against `existing` ∪ `File` when globals are requested (design D5). Verify unit tests cover:
  - "Owner role missing";
  - "Owner role absent from the roles file";
  - an owner created by the roles file, which passes;
  - "No owner";
  - the message mentions `--globals` only when it was not given.
- [ ] 2.5 Add the plan warnings: the replace-mode warning naming the connecting role when it is in the file, and the reworded no-passwords warning. Verify unit tests assert each warning's presence and absence.

## 3. Execution and CLI

- [ ] 3.1 Change `applyRoles` to feed the filtered script to `psql` from memory, keeping SQLSTATE collection and the partial-result rules. Record `Created` and `Unchanged` in `RolesOutcome`. Verify existing executor unit tests still pass, and new ones assert:
  - the bytes given to the fake `psql` equal the filtered script;
  - a non-42710 error still produces a partial result.
- [ ] 3.2 Change `--globals` to a string flag with `NoOptDefVal = "missing"`, accepting `missing` and `replace` (design D6). Verify CLI unit tests cover:
  - bare `--globals`, `--globals=missing` and `--globals=replace`;
  - `--globals=all`, which gives exit 2 with an error naming both values;
  - `--globals replace`, which gives exit 2 with a hint to use `--globals=replace`.
- [ ] 3.3 Update `writeRestoreSummary` and `rolesState` to show the mode, counts, and `Created:` / `Left unchanged:` lists (design D8). Verify a CLI summary unit test pins the output for missing mode, replace mode and no globals.

## 4. End-to-end tests and documentation

- [ ] 4.1 Give the e2e harness different superuser passwords for the source and target servers, and add e2e scenarios:
  - "Existing role keeps its password": `app` and `postgres` still accept their target passwords, and every database is restored;
  - "Missing role is created": the role logs in with the source password and holds its membership;
  - "Replace mode overwrites existing roles";
  - "Replace mode keeps the connecting role", including the warning text;
  - "Roles file altered": the object is corrupted in the bucket, the restore exits 1 and the target is unchanged.

  Verify `go test -tags e2e ./internal/e2e/...` passes on 14, on 19, and cross 14→19.
- [ ] 4.2 Remove the shared-password workaround from the existing e2e tests and the README walkthrough. Replace the `--globals` known limitation in the README with a description of both modes, the connecting-role safeguard, and the membership caveat. Verify `scripts/smoke.sh` passes and the README walkthrough runs with different passwords.
- [ ] 4.3 Run `go test -race ./...`, the integration tests on 14 and 19, and `golangci-lint run` with the `integration` and `e2e` tags; verify each passes with 0 issues. Run `openspec validate restore-globals-existing-roles --strict` and verify it reports the change valid.
