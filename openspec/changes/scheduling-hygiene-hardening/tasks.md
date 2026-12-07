# Tasks

## 1. Cron schedules

- [x] 1.1 Add `internal/cron` with a five-field parser (values, ranges, lists, steps, month and weekday names, 0/7 Sunday, the `@` descriptors) and a `Next(after)` that walks absolute time per design D2. Verify with table-driven unit tests:
  - each example in the `scheduling` spec's cron requirement parses and gives the expected next times;
  - the Vixie OR rule (`0 3 1 * sun`);
  - six fields, out-of-range values, bad steps and unknown names are rejected with a message naming the field;
  - `0 0 30 feb *` is reported as never matching, and `0 0 29 feb *` is accepted.
- [x] 1.2 Add DST handling tests for `Next` in `Europe/Berlin` and `America/New_York`: a time in the skipped hour is skipped, a time in the repeated hour fires once, and `0 * * * *` across both changes gives strictly increasing instants with no duplicate wall clock. Verify the tests pass and `go vet ./internal/cron` is clean.

## 2. Configuration

- [x] 2.1 Add `PGL_SCHEDULE` (parsed into a schedule plus a `time.Location` loaded from `TZ` only when the schedule is set), the five `PGL_RETENTION_*` integers (1 to 100000), and `ProfileSchedule` and `ProfilePrune` per design D9. Verify with config unit tests for each `configuration` spec scenario on these variables, including `schedule` without `PGL_SCHEDULE` (error suggests `backup`), `TZ=Mars/Olympus`, `PGL_RETENTION_COUNT=0`, and all errors reported together.
- [x] 2.2 Add `PGL_HEARTBEAT_URL` with its `_FILE` variant and validation (http/https with host, value never echoed). Show it as scheme and host in `Config.String` and `LogValue`. Verify with unit tests that the invalid-URL error and the debug-logged config never contain the URL's path or query.
- [x] 2.3 Add `filippo.io/age` to `go.mod`. Add `PGL_ENCRYPTION_RECIPIENTS` (post-quantum hybrid `age1pq1…` only, duplicates removed, errors name the entry's position) and `PGL_ENCRYPTION_IDENTITY` with its `_FILE` variant (age identity file format, hybrid `AGE-SECRET-KEY-PQ-1…` only, value never echoed). Verify with unit tests: an `age-keygen` style file with comments loads, an SSH recipient and a classic X25519 recipient and identity are rejected, and a malformed identity's error contains no part of the value.
- [x] 2.4 Import `time/tzdata` in `cmd/pg-lifeboat` (design D10). Verify `go build ./...` passes and a unit test loads `America/New_York` with `ZONEINFO` pointed at an empty directory.

## 3. Storage: listing and deleting

- [x] 3.1 Add `ListKeys` and `Delete` to `storage.Store`. In the S3 store, implement `Delete` as batched `DeleteObjects` (at most 1000 keys), turn per-key errors into one error naming the keys, and fall back to per-key `DeleteObject` when the endpoint rejects `DeleteObjects` (design D5). Implement both in `storagetest` memory, with injectable per-key failures. Verify with unit tests: pagination of `ListKeys`, batching at 1000, aggregation of per-key errors, and the fallback triggered by a fake `NotImplemented` response.
- [x] 3.2 Extend `internal/storage/integration_test.go` against SeaweedFS: list and delete a set's objects, and confirm that write-only credentials get an access-denied error naming the operation. Verify `go test -tags integration ./internal/storage/` passes.

## 4. Retention

- [x] 4.1 Add `internal/retention` with `Rules` and the pure `Decide(sets, rules, now)` returning per-set keep/delete decisions and reasons (design D5). Verify with table-driven unit tests covering every scenario in the `retention` spec's rule and safeguard requirements: union of rules, gaps, several sets per day, the ISO week across 2026/2027, partial sets only kept by age, newest complete set, sets newer than it, no complete set at all, incomplete sets under and over 24 hours, and unreadable sets.
- [x] 4.2 Add `Apply(ctx, store, layout, decisions, dryRun)`: delete the manifest first, then list and delete the set's other keys, continue past failures and return every error. Verify with unit tests on the memory store: the order of deletions, a failure after the manifest leaves the set `incomplete` in `FindSets`, dry run deletes nothing, and the errors name the keys.

## 5. Heartbeat

- [x] 5.1 Add `internal/heartbeat` per design D8: the success and failure URLs, `GET` with a 10 s timeout, 3 attempts on network errors, 429 and 5xx, a `User-Agent`, and errors reduced to scheme and host. Verify with `httptest` unit tests for both `heartbeat` spec URL scenarios, 503×3 then give up, 404 not retried, and a test asserting the token never appears in any returned error or log line.

## 6. Encryption

- [x] 6.1 Add `internal/crypt` with an age `Encrypter` and `Decrypter` implementing `stream.Stage` (design D6). Verify with unit tests: round trip through `stream.NewWriter`/`NewReader` with one and two recipients, decryption with either identity alone, a flipped ciphertext byte fails with an authentication error, and memory stays bounded on a 100 MiB stream (no full buffering).
- [x] 6.2 Give `manifest.Encryption` typed `Method` and `Recipients` fields, keeping raw JSON for unknown shapes and writing `null` when unencrypted (design D7). Verify with manifest unit tests: an unencrypted manifest is byte-identical to today's, an `age` object round-trips, and `{"method":"other"}` decodes as unknown without error.

## 7. Backup path

- [x] 7.1 Wire the encrypter into `backup.Deps.Stage` from config, and record the recipients in the manifest. Log the identity warning when `PGL_ENCRYPTION_IDENTITY` or its `_FILE` variant is set for `backup` or `schedule`. Verify with backup unit tests on the memory store: the stored objects decrypt with the identity, and the manifest's size and SHA-256 match the ciphertext.
- [x] 7.2 Extract `backupOnce` in `internal/cli` (design D4): backup, then retention when configured and a manifest exists, then the heartbeat, returning an `Outcome`. Make `runBackup` print the retention line and map a retention error to exit 1. Verify with CLI unit tests for each `backup` spec scenario added or modified here, the heartbeat success/failure choice for complete, partial, failed, manifest-write failure, retention failure and an unreachable server, and no heartbeat on a configuration error.
- [x] 7.3 Add the interrupted-run path: a failure heartbeat with a fresh 5 s context and one attempt. Verify with a CLI unit test that cancels the context mid-dump and asserts one failure request and no retention.

## 8. Restore path

- [x] 8.1 In `internal/restore`, add the encryption check to planning (identity-to-recipient match, unknown method), collected with the other refusals, and pass a `Decrypter` stage to dump restores. Verify with plan and run unit tests for every scenario in the `encryption` spec's restore requirements and the `restore` spec's "missing identity and missing database together".
- [x] 8.2 Coordinate with `restore-globals-existing-roles`: make sure its planning-time roles-file read uses the plan's stage. If that change has already landed, change its read here. Otherwise add a note to its tasks. Verify with a unit test that restores `--globals` from an encrypted set on the memory store, or with the recorded note.

## 9. Commands

- [x] 9.1 Add `schedule` (design D3) with an injectable clock: log the next run, run `backupOnce` at each fire time, skip and count overlapping times, keep running after failures, exit 0 on a signal while idle and 1 on a signal during a run, and print nothing to stdout. Verify with fake-clock unit tests for every `scheduling` spec scenario, including the 2 h 20 min run that skips 11:00 and 12:00.
- [x] 9.2 Add `prune` and `--dry-run` with the report format from the `retention` spec (set, status, kept/deleted, reasons), no database connection, exit 1 on any failed deletion, exit 2 with no rule. Verify with CLI unit tests for the three `prune` scenarios.
- [x] 9.3 Extend `check` with the backup settings section (schedule with zone and next run, retention rules, heartbeat host, recipient count) and `list` with the encrypted column and the recipients in `--set` details. Verify with CLI unit tests pinning the output for configured and unconfigured settings, and that `check` sends no heartbeat.
- [x] 9.4 Update the root command's usage test to list `prune` and `schedule`. Verify `go test ./internal/cli/` passes.

## 10. Image, examples and end-to-end tests

- [x] 10.1 Add `CMD ["schedule"]` to the Dockerfile. Extend `scripts/smoke.sh`: with no command and no `PGL_SCHEDULE` the container exits 2 naming `PGL_SCHEDULE`, and `check` with `TZ=America/New_York` and a schedule on a read-only root shows the next run. Verify `bash scripts/smoke.sh pg-lifeboat:dev` passes.
- [x] 10.2 Add e2e tests against the image:
  - an encrypted backup restored with `PGL_ENCRYPTION_IDENTITY_FILE` matches the source, and is refused with no or the wrong identity;
  - `schedule` with `* * * * *` writes at least two sets, and SIGTERM while idle exits 0;
  - `backup` with `PGL_RETENTION_COUNT=1` run three times leaves one complete set;
  - `prune --dry-run` deletes nothing.
  Verify `go test -tags e2e ./internal/e2e/` passes on 14 and 19.
- [x] 10.3 Add `examples/compose/compose.yaml` and `pg-lifeboat.env.example` per design D12 (no Kubernetes content), and a CI step running `docker compose -f examples/compose/compose.yaml config -q`. Verify the command passes locally and the stack starts with a local `.env` and runs a backup on its schedule.

## 11. Release automation

- [ ] 11.1 Add `workflow_call` to `ci.yml` and add `.github/workflows/release.yml` per design D11: a tag filter, calling CI, metadata-action semver tags, a multi-arch build with provenance and SBOM, and `gh release create` with the image digest. Pin every action by SHA. Verify with `actionlint` on both workflows, and push a `v0.0.0-rc.1` tag to a fork or a test repository to confirm that only `:0.0.0-rc.1` is pushed and a pre-release is created.

## 12. Documentation and final checks

- [x] 12.1 Update the README: status banner, `schedule` and `prune` in the command table, new variables, the Scheduling, Retention (with `prune --dry-run` advice), Heartbeat, Encryption (identity handling, two recipients) and Releases sections, storage permissions with retention, and the compose example. No Kubernetes content. Update `docs/exploratory-design.md` where it still differs from what was built. Verify by reading both against the delta specs, and confirm that `grep -ri kubernetes README.md docs examples` finds nothing.
- [x] 12.2 Run `go test -race ./...`, the integration tests on 14 and 19, `golangci-lint run` with the `integration` and `e2e` tags, and `openspec validate scheduling-hygiene-hardening --strict`. Verify each passes with 0 issues.
