# Design

## Context

See `proposal.md` for motivation and `docs/exploratory-design.md` (sections 6.1 to 6.4) for the product design this implements.

Observed state of the code on 2026-12-07 (branch `project-skeleton`):

- `internal/config` loads eight `PGL_*` variables through one `Load(lookup)` function that always requires connection settings. `config.Connection` wraps a parsed `pgx.ConnConfig` and deliberately does not keep the original connection string, so nothing can print it.
- `internal/pgserver` opens one pgx connection and offers `Version` and `Databases`. `internal/selection` and `internal/pgclient` are pure. `pgclient.ToolNames` lists `pg_dump`, `pg_dumpall` and `pg_restore`; nothing executes them yet.
- `internal/cli` has `check` and `version`, a `Discoverer` seam for tests, and maps errors to exit codes 0, 1 and 2.
- The image already contains `psql` for every major, because it is part of `postgresql-client-<N>`. `scripts/smoke.sh` does not assert it.
- Integration tests (build tag `integration`) start `postgres:<major>` with testcontainers-go and use a fake client-tool tree. No test runs a real `pg_dump`.
- `klauspost/compress` v1.18.7 is already an indirect dependency.

Constraints carried from the product design: nothing on local disk during backup or restore; constant memory; only a SQL connection to the server; backup must work with write-only bucket credentials; the manifest stays readable without any key.

## Goals / Non-Goals

**Goals:**

- A pipeline in which a truncated or failed dump can never become a finished object.
- Storage, manifest and restore planning as code that is testable without a database or a bucket.
- A seam where the encryption stage (milestone 3) slots in without changing the manifest format or the pipeline's shape.
- End-to-end tests that exercise the real image with real client tools on every supported major.

**Non-Goals:**

- Running databases in parallel, or parallel restore from a scratch directory.
- `--json` output for `list`, and listing which server identifiers exist in a bucket.
- Force-disconnecting sessions when `--clean` drops a database.
- Resuming an interrupted backup or restore.
- Deleting anything from the bucket.

## Decisions

### D1. Package layout

New packages, all under `internal/`:

```
storage/    S3 client construction, key layout, multipart uploader, get, list
manifest/   manifest types, encode/decode, status rules, version check
stream/     zstd encode/decode, hashing byte counter, the stage chain
pgtool/     run a client tool: arguments, environment, stderr capture, shutdown
backup/     backup orchestrator
restore/    restore planning (pure) and execution
```

`storage` exposes a small interface (put a stream, get a stream, list set prefixes, get a manifest) that `backup`, `restore` and `cli` depend on, so their unit tests use an in-memory fake. `restore` splits into a pure planner (manifest + flags + observed target state → plan, or a list of refusals) and an executor; the spec's rule that every refusal happens before any change is then a property of the planner alone.

### D2. Configuration requirements per command

`config.Load` takes a requirement profile saying whether the source connection and storage are required, optional or unused; each command passes its own. The table in the `configuration` spec maps directly onto these profiles. The loader still validates every variable that is set and still reports all problems together.

The restore target is loaded by the same connection parser as the source, producing a second `config.Connection`. `--target-url` is handed to the loader as an override of `PGL_RESTORE_TARGET_URL`, so one code path validates and redacts both.

*Alternative considered:* separate `LoadBackup`, `LoadList` and `LoadRestore` functions. Rejected: the variable table and error aggregation would be duplicated or threaded through anyway.

### D3. Giving the connection to client tools

The client tools speak libpq, not pgx, and the password must not appear in their arguments. `config.Connection` therefore gains a normalised libpq keyword set, built once at load time:

- URL-form strings are converted to keywords (user, password, host list, port list, dbname, and each query parameter).
- Keyword/value strings are tokenised with libpq's quoting rules.
- The `PG*` fallback already builds a keyword string (`keywordStringFromEnv`), which goes through the same tokeniser.

For a tool run, `Connection` renders:

- a **conninfo argument** containing every keyword except `password` and `sslpassword`, with `dbname` replaced by the database being dumped or restored, passed as `--dbname=<conninfo>`;
- an **environment** holding only `PGPASSWORD` and `PGSSLPASSWORD` when set.

The child's environment is built from scratch: `PATH`, `HOME`, `LC_MESSAGES=C`, `PGAPPNAME=pg-lifeboat`, plus the two secrets. It does not inherit `PGL_*`, `AWS_*` or stray `PG*` variables. `LC_MESSAGES=C` keeps tool error text stable for D13.

The keyword set is unexported and has no formatting methods, in line with the existing redaction design.

*Alternatives considered:* passing the original URL in `--dbname` (leaks the password through the process list); exporting every setting as a `PG*` variable (not every libpq keyword has one, and inherited variables could silently change behaviour); a temporary service or password file (needs a writable filesystem).

### D4. Running client tools

`pgtool` wraps `exec.CommandContext` with: cancellation that sends `SIGTERM` and force-kills after a 10 second wait delay; stderr read line by line, logged at `debug`, with the last 20 lines kept for the error; the password scrubbed from that text. It returns an error carrying the exit status and the stderr tail.

No init process is added to the image. Each tool is a direct child that pg-lifeboat waits for, and none of them spawn their own children in the modes used here (no `-j`).

### D5. Backup stream and its success rule

```
pg_dump -Fc -Z0 stdout → zstd encoder → [encryption seam] → SHA-256 + byte count → uploader
```

`pg_dump` compression is off (`-Z0`) so output is identical across client versions and zstd can use several cores. The hash and byte count are taken over the bytes that are stored, so they can be checked against the object without decompressing.

A database counts as stored only when all three hold: the tool exited 0, the encoder closed without error, and the upload completed. The uploader is told to complete only after the tool's exit status is known; any earlier failure aborts the upload. This ordering is what prevents a truncated dump from appearing as a finished object, and it is the first thing the pipeline tests assert.

The encryption seam is a stage interface (wrap a writer, wrap a reader) with a single identity implementation in this change. The manifest already carries `"encryption": null`.

zstd uses `klauspost/compress`. Its encoder has four speed tiers rather than nineteen distinct levels; `PGL_COMPRESSION_LEVEL` is mapped onto them with the library's own `EncoderLevelFromZstd`. The README says so, so nobody expects level 19 to match the reference implementation's ratio.

### D6. Multipart uploader

The uploader is written directly on the low-level S3 client (`CreateMultipartUpload`, `UploadPart`, `CompleteMultipartUpload`, `AbortMultipartUpload`), not on the SDK's upload manager.

- **Part size grows.** Parts 1 to 1,000 are 16 MiB; the size doubles every 1,000 parts up to a 512 MiB ceiling. That allows about 2.9 TiB in 10,000 parts, where a fixed 16 MiB part stops at about 156 GiB.
- **Memory is budgeted.** Up to 64 MiB of parts may be in flight; a part larger than the budget is sent alone. Peak buffer use is therefore the larger of 64 MiB or one part in flight, plus the part being filled. Any dump under 16 GiB compressed stays within 80 MiB.
- **Small objects skip multipart.** If the stream ends inside the first buffer, a single `PutObject` is used. This covers the manifest and almost every roles file.
- **Retries** are per part, by the SDK's standard retryer. Parts are buffered in memory, so they can be resent.
- **Abort** runs on any failure and on cancellation, with its own short timeout and a context that survives the cancelled one.

*Alternative considered:* the SDK's `feature/s3/manager` uploader. It takes an `io.Reader` but uses one part size for the whole upload, so the size ceiling must be chosen up front; it also completes the upload itself when the reader ends, which conflicts with D5's rule. The SDK is additionally moving to a newer `transfermanager` package that was still in beta when checked on 2026-12-07.

### D7. S3 client configuration

The client is built from the SDK's default configuration chain (so `AWS_*` variables, shared config, web identity and container or instance roles all work), with the region from `PGL_S3_REGION`, `BaseEndpoint` from `PGL_S3_ENDPOINT` and `UsePathStyle` from `PGL_S3_FORCE_PATH_STYLE`.

When a custom endpoint is set, request checksum calculation and response checksum validation are set to "when required". Recent SDK versions add CRC checksums to uploads by default, which some S3-compatible services reject. Confirmed by task 3.1 against the pinned SDK (`aws-sdk-go-v2` v1.49.0, `service/s3` v1.117.1): the client options are `s3.Options.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired` and `s3.Options.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired`, and with them a `PutObject` to a custom endpoint carries no `x-amz-checksum-*` header (unit test `TestEndpointAndAddressingStyle`).

The SDK does not report missing credentials when the client is built, only on the first request. `storage.New` therefore retrieves credentials once from the configured chain and maps a failure to the `configuration` spec's message.

A missing-credentials error from the SDK is mapped to the message the `configuration` spec requires.

### D8. Finding sets

Listing uses `ListObjectsV2` with delimiter `/` under `<prefix>/<server-id>/` to get set prefixes, then fetches manifests eight at a time. A prefix with no manifest is `incomplete`; one whose manifest fails to parse is `unreadable`. Set identifiers sort lexically in time order, so "newest first" is a string sort.

Backup never calls list, head or get. The set identifier is the run's UTC start time to the second, and uniqueness is not checked, because checking would need read permission (see Risks).

### D9. Manifest

One Go struct per JSON object in the spec's field table, encoded with the standard library. Decoding rejects `format_version` greater than 1 and ignores unknown fields, so later minor additions (for example an encryption block) do not break older binaries reading newer sets of the same version. The set status is computed by one function in `manifest` from the globals and database entries, used by both the backup orchestrator and tests.

### D10. Roles file

Before dumping, the discovery connection runs `SELECT has_table_privilege('pg_catalog.pg_authid', 'SELECT')`. If false, `pg_dumpall --globals-only` runs with `--no-role-passwords` and the manifest records `role_passwords: false`. The output takes the same pipeline as a database dump.

*Alternative considered:* run without the flag, detect the `pg_authid` permission error in stderr and retry, as the product design describes. Rejected: it depends on matching error text and always costs a failed run on managed services.

### D11. Backup orchestration

`backup.Run` does: load config, connect, read version, locate tools, list and select databases, check role-password visibility; fix the set identifier; dump the roles file; dump each database in name order; write the manifest; return an outcome. Every failure before the set identifier is fixed returns a plain error (exit 1) with nothing written.

The outcome maps to exit codes in `cli.ExitCode` through a typed partial-result error (exit 3), alongside the existing usage error (exit 2). `restore` returns the same type.

On cancellation the orchestrator stops after aborting the upload in flight and does not write a manifest.

### D12. Restore planning and database creation

The planner works from the manifest, the flags and a snapshot of the target (version, existing databases with an emptiness flag, existing roles, the connection's own database). It returns either a plan or every refusal it found.

Each planned database gets one of three creation modes:

| Target database | Mode | How it is restored |
| --- | --- | --- |
| Missing, original name | from archive | `pg_restore --create` connected to the target connection's database |
| Missing, renamed | from manifest | pg-lifeboat runs `CREATE DATABASE` using manifest metadata, then `pg_restore` into it |
| Exists and empty | into existing | `pg_restore` into it |

`--clean` on an existing database is a `DROP DATABASE` by pg-lifeboat followed by one of the first two modes. `pg_restore --clean` is never used. `--no-owner` and `--no-acl` are passed through to `pg_restore`; in "from manifest" mode `--no-owner` also omits the `OWNER` clause.

Two creation paths exist because each covers what the other cannot. `pg_restore --create` reproduces everything attached to the database (locale provider details, `ALTER DATABASE ... SET`, comment, privileges on the database) but can only create it under its original name. Renaming is a stated requirement, so the renamed case creates the database itself and says what was not carried over.

In "from manifest" mode the statement is `CREATE DATABASE <name> OWNER <owner> ENCODING <enc> LC_COLLATE <c> LC_CTYPE <t> TEMPLATE template0`, plus `LOCALE_PROVIDER` and the provider locale and ICU rules when the manifest records a provider other than libc. Identifiers are quoted with pgx's identifier sanitiser and literals are escaped by hand, since `CREATE DATABASE` takes no bind parameters.

Emptiness is one query per existing target database, over a short-lived connection to it: no rows in `pg_class`, `pg_proc` or `pg_type` outside `pg_catalog`, `information_schema` and the TOAST schemas that do not belong to an extension, and no schema other than `public` and the system ones.

To support "from manifest" mode on ICU and builtin-provider databases, the discovery query adds three columns read as `to_jsonb(d) ->> 'datlocprovider'`, `coalesce(to_jsonb(d) ->> 'datlocale', to_jsonb(d) ->> 'daticulocale')` and `to_jsonb(d) ->> 'daticurules'`. Reading through `to_jsonb` lets one query work on every supported major: the columns were added in 15 and 16 and one was renamed in 17, and a missing key simply yields null.

`pg_restore` runs without `--exit-on-error`, so a single failed statement does not abandon the rest of the database; a non-zero exit still marks the database failed, with the tool's own error count in the message.

### D13. Applying the roles file

The roles file is applied with `psql`, reading the decompressed stream on stdin, with `--no-psqlrc`, `ON_ERROR_STOP` off and `VERBOSITY=verbose`. `psql` is needed rather than sending the text over the pgx connection because the file is a psql script: recent minor releases of `pg_dumpall` emit psql meta-commands in plain-text output.

With verbose errors each failed statement prints its SQLSTATE. Errors with `42710` (duplicate object) are counted and logged at `debug`; any other error is logged at `error` and makes the result partial. Parsing SQLSTATEs avoids matching message text.

Both statements in this decision about tool output (meta-commands in the dump, the exact verbose error line) are from general knowledge; task 7.4 pins them down with a real server before the parser is written.

Confirmed by task 7.4 with the client tools in the image against `postgres:14` and `postgres:19` (samples in `internal/restore/testdata`): `pg_dumpall --globals-only` wraps its output in `\restrict <key>` and `\unrestrict <key>` meta-commands, and with `VERBOSITY=verbose` each failed statement is printed on standard error as `ERROR:  <SQLSTATE>: <message>`, followed by `DETAIL` (19) and `LOCATION` lines. A role that exists gives `42710`; a role without `CREATEROLE` gives `42501` on every statement. One detail the decision did not state: with `ON_ERROR_STOP` off, `psql` exits 0 even when statements fail, so the parsed SQLSTATEs are the only signal of a failed statement; a non-zero exit means `psql` itself could not run (for example it could not connect). The parser also accepts the `psql:<file>:<line>: ` prefix that `psql` adds when reading a named file.

### D14. `check` storage section

When a bucket is configured, `check` lists the server's set prefixes (the same call as D8, without fetching manifests) and reports the count. It does not write a probe object, because `check` makes no changes; the report says that write permission is not verified.

### D15. Testing

- **Unit** (`go test -race ./...`): part-size schedule and memory budget against a fake S3 API; abort on every failure point; the D5 success rule with a fake tool that exits non-zero after writing; key encoding; manifest round-trip and status rules; libpq keyword conversion and conninfo rendering; child environment contents; restore planner tables; SQLSTATE parsing; exit-code mapping.
- **Storage integration** (build tag `integration`): the real S3 client against an S3-compatible server in a container: multipart upload, abort leaves nothing pending, list, get, path-style addressing, write-only credentials.
- **End to end** (new build tag `e2e`): the tests start the built image as a container (`PGL_TEST_IMAGE`, default `pg-lifeboat:dev`) on a Docker network with `postgres:<major>` and the S3 server, run `backup`, `list` and `restore` through it, and inspect servers and bucket from the test process with pgx and the S3 client. This is the only layer where real `pg_dump`, `pg_restore` and `psql` run, and it works the same on a Windows development machine and in CI because the tools live in the image. A second variable, `PGL_TEST_PG_TARGET_MAJOR`, selects a different target major for the cross-version restore.
- **S3 test server:** SeaweedFS in single-container mode, pinned by digest. MinIO, which the product design names, no longer publishes community images; SeaweedFS was chosen in its place on 2026-12-07. It has not yet been run against this code, so task 3.5 starts it and runs a conformance check before other tests are built on it. A failed check is raised for a decision rather than worked around.

  Result of tasks 3.5 and 3.6 (SeaweedFS 4.56, `chrislusf/seaweedfs:4.56@sha256:01e431db…`): multi-part upload, abort leaving nothing pending, delimiter listing, full-object get and path-style addressing all behave as on AWS. Two SeaweedFS defaults differ from AWS and are set in the test helper (`internal/tests3`), not worked around in product code: (1) its coarse identity action `Write` also allows `DeleteObject`, so the write-only test identity is instead given an AWS-style policy (`Allow s3:PutObject, s3:AbortMultipartUpload` on `<bucket>/*`), which SeaweedFS enforces, denying get, list and delete; (2) it creates a missing bucket on upload for administrator identities, so the server runs with `-s3.autoCreateBucket=false`.
- **CI:** an `e2e` job with a matrix over majors 14 to 19 that builds the amd64 image from the layer cache and runs the suite, plus one entry restoring a 14 backup onto 19.

## Risks / Trade-offs

- **pgx and libpq may read a connection string differently.** Discovery uses pgx; the tools use libpq with keywords pg-lifeboat derived (D3). → Unit tests cover URL and keyword forms including multi-host and `sslmode`; the end-to-end suite uses both forms; a parameter libpq rejects fails the first tool run with libpq's own message. The README states that the connection string must be valid for libpq.
- **A database larger than about 2.9 TiB compressed cannot be stored.** → Outside the product's stated range; the upload fails with a message naming the limit rather than at an S3 error.
- **Parts above 64 MiB raise memory use**, up to roughly 1 GiB for objects beyond about 500 GiB compressed. → Documented next to the limit; only reached well past the size where logical backups are a sensible choice.
- **Two runs for one server starting in the same second would share a set path.** → Not possible within one container; the scheduling change adds run locking. Accepted so that backup needs no read permission.
- **Interrupted or crashed runs leave objects without a manifest.** → `list` shows them as `incomplete`; the README recommends a lifecycle rule for incomplete multipart uploads; removal of incomplete sets belongs to the retention change.
- **A corrupted dump is detected only after it has been fed to `pg_restore`.** Verifying first would mean downloading every object twice. → The database is reported as failed with an explicit "do not trust" message; `verify` (milestone 3) is the proactive check.
- **`pg_restore` exits non-zero for errors that leave a usable database**, for example a privilege statement a managed service rejects. The database is then reported as failed. → The message carries the tool's error count and last lines; `--no-owner` and `--no-acl` remove the common causes; documented in the restore walkthrough.
- **Renamed restores lose database-level settings.** → Warned at run time and documented; the default path keeps them.
- **`restore --clean` cannot replace the database the target connection uses**, which is usually `postgres` and is part of an `all` backup. → Refused up front with advice to connect through another database or leave `postgres` out with `--databases`.
- **Databases in a non-default tablespace fail to recreate on a server without that tablespace.** → Documented as a known limitation alongside extensions.
- **S3-compatible services differ.** The checksum defaults in D7 rest on an assumption, and SeaweedFS's handling of multipart abort, delimiter listing and restricted credentials is untested here. → Tasks 3.1 and 3.5 verify these before dependent work starts.
- **Roles restored without passwords cannot log in.** → Warned at backup and at restore.

## Migration Plan

Nothing is deployed and no stored data exists, so there is nothing to migrate. Manifest `format_version` 1 is defined here; once a release has shipped, changes to it need a version bump or must be additive.

Rollback is reverting the change. Sets written during testing can be deleted by hand.

## Open Questions

None. The S3 test server was the one open point; SeaweedFS was chosen on 2026-12-07.
