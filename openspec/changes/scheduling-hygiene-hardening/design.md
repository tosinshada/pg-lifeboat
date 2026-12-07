# Design

## Context

See `proposal.md` for the motivation. The code this change builds on:

- `internal/cli/backup.go` runs one backup: it loads config, opens the store, calls `backup.Run`, prints the summary and maps the set status to an exit code. Every other new step (retention, heartbeat, repeating on a schedule) hangs off that sequence.
- `internal/stream` already has a `Stage` seam between compression and the hash on both the backup and restore sides (zstd → stage → SHA-256 → storage). Only `stream.Identity` implements it today. `backup.Deps.Stage` exists and is never set.
- `manifest.Encryption` is reserved: it keeps raw JSON and only `null` is written. The format is still 1, and no release has been published.
- `storage.Store` can create, put, get and list "directories". It cannot list objects or delete. `storage.FindSets` already sorts sets as `complete`, `partial`, `failed`, `incomplete` and `unreadable`, fetching manifests eight at a time.
- `config.Load` validates every variable in one pass and reports all problems together. Secrets have `_FILE` variants through the loader. `Config.String` and `LogValue` redact.
- `ENTRYPOINT ["pg-lifeboat"]` with no `CMD`. CI runs on pushes to `main` only and publishes nothing.
- `restore-globals-existing-roles` (in flight) reads the roles file during restore planning. Whichever change lands second must pass that read through the decryption stage (see D6).

## Goals / Non-Goals

**Goals:**
- One backup code path (`backupOnce`) shared by `backup` and every `schedule` run, so retention, heartbeat and exit-code rules cannot drift between them.
- Retention as a pure decision function over manifests, tested table-driven, separate from the code that deletes.
- Every new failure mode is checked before anything is written or changed: configuration at load time, identity matching at restore planning.

**Non-Goals:**
- Locking across processes or containers. One container per server is the documented model. Two schedulers for the same server produce duplicate sets but never corrupt each other's.
- Catching up on runs missed while the process was down, and a "run on start" option.
- Classic X25519, SSH or plugin age recipients and identities, passphrase-encrypted identity files, and key rotation or re-encryption of old sets.
- A heartbeat "start" signal, request bodies, or a separate failure URL setting.
- Signing images (cosign) and publishing standalone binaries.

## Decisions

### D1. `schedule` is an explicit command, made the default by the image

`pg-lifeboat schedule` is a new subcommand. The image gains `CMD ["schedule"]`, so `docker run -d <image>` starts the scheduler, while `docker run <image> backup` still works. Without `PGL_SCHEDULE`, `schedule` is a configuration error (exit 2) whose message points to `backup`.

*Alternatives considered:*
- Make the root command (no arguments) run the scheduler. This contradicts the existing "no command shows usage" requirement and makes a typo-free empty invocation start a daemon.
- Keep the design doc's original "no `PGL_SCHEDULE` → one backup and exit". Under `restart: unless-stopped` or `--restart always`, every exit restarts the container, so this turns into a backup loop. That failure is silent and expensive.

### D2. Cron parsing in-repo (`internal/cron`)

A small parser produces one bitset per field (minute, hour, day of month, month, day of week), plus flags recording whether the day-of-month and day-of-week fields were restricted (Vixie OR rule). `Next(after time.Time) time.Time` walks forward in absolute time and accepts an instant when:
1. its wall clock in the schedule's location matches every field, and
2. it is the first instant with that wall clock. The instant one zone-offset change earlier must not show the same wall clock, which is checked by comparing `t.Add(-Δ)` where Δ is the offset difference around `t`.

Walking in absolute time means non-existent local times never come up (they are skipped), and repeated ones match once, as the `scheduling` spec requires. The walk jumps whole days or hours when the day or hour field does not match, so a search across years stays cheap. At load time, an expression for which `Next` finds nothing within 8 years is rejected as "never matches". Eight years covers 29 February, including the skipped leap year at a century.

*Alternative considered:* `robfig/cron/v3`. It is widely used but has had no release since 2020, has known DST edge cases, and accepts more syntax than we want to document (seconds, `?`, `L`). The parser is about 250 lines and can be tested table-driven against the spec's scenarios.

### D3. Scheduler loop

`internal/cli/schedule.go` holds a sequential loop with an injectable clock (`Now`, `After`), so tests run in fake time:

```
next := sched.Next(now)
loop:
  wait until now >= next, waking at least once a minute to re-read the clock
  run backupOnce
  skipped := count of sched times in (next, now]   // capped, only for the log
  next = sched.Next(now)
```

- Waking every minute handles wall-clock jumps (NTP corrections, VM suspend) without trusting one long timer.
- Overlap is impossible by construction: there is one goroutine, and the "lock" is the loop itself. Skipped times are counted only to warn.
- Configuration is loaded once. The store is opened again for each run (cheap, and the SDK credential chain refreshes on its own), and the server is discovered on each run by `backup.Run`, as it already is.
- The signal context: cancelled while waiting → return nil (exit 0). Cancelled during a run → `backupOnce` reports an interrupted run → return its error (exit 1) after the failure heartbeat (D5).
- Scheduled runs write no summary to stdout. One structured `backup finished` log line carries the outcome (`scheduling` spec).

### D4. `backupOnce` and the outcome

```
backupOnce(ctx, st, cfg) Outcome
  store  := open
  res, err := backup.Run(...)              // unchanged contract
  if manifest written && retention configured: rep, rerr := retention.Apply(...)
  heartbeat.Report(ctx, outcome)           // success only if complete && rerr == nil
  return Outcome{Result, Retention, Err}
```

`runBackup` prints the summary (now with a retention line) and maps `Outcome` to the exit code: retention error → 1, else the existing status mapping. `schedule` logs the outcome instead. The heartbeat is sent from `backupOnce`, so it covers both commands and runs that never got a manifest. A configuration error happens before `backupOnce` and sends nothing.

### D5. Retention: decide, then delete

`internal/retention`:

- `Decide(sets []storage.Set, rules Rules, now time.Time) []Decision` is pure. Each decision holds the set, keep or delete, and the reasons (`count`, `days`, `daily`, `weekly`, `monthly`, `newest-complete`, `newer-than-complete`, `in-progress`, `unreadable`). A set's time comes from parsing its set ID (UTC). GFS uses one helper with a bucket-key function per tier: `YYYY-MM-DD`, ISO `year-Www` from `time.ISOWeek`, and `YYYY-MM`.
- `Apply(ctx, store, layout, decisions, dryRun)` deletes each set marked for deletion: it first deletes `<set>/manifest.json` alone, then lists the set's remaining keys and deletes them in batches. Errors are collected per set, and the other sets are still processed.
- `prune` calls `FindSets` → `Decide` → `Apply` and prints the decisions. `prune --dry-run` stops before deleting.
- Sets marked unreadable are always kept and logged as warnings. Retention never deletes what it cannot read.

Storage gains two methods on `Store`:
- `ListKeys(ctx, prefix) ([]string, error)`: every object key under a prefix, paginated.
- `Delete(ctx, keys []string) error`: `DeleteObjects` in batches of at most 1000. Per-key errors in the response are turned into one error naming the keys.

The S3 store falls back to one `DeleteObject` per key when the endpoint rejects `DeleteObjects`. Some S3-compatible services reject the checksum the SDK sends for that call (`NotImplemented`, or a 400 about `Content-MD5`). The in-memory fake implements both methods, and can be told to fail chosen keys for tests.

*Alternative considered:* rely on bucket lifecycle rules. They cannot tell complete sets from partial ones, cannot apply GFS, and can delete the only good backup. It remains possible: with no `PGL_RETENTION_*` set, pg-lifeboat never deletes.

### D6. Encryption as a `stream.Stage` (`internal/crypt`)

- Dependency: `filippo.io/age`, the reference implementation, which uses only the standard library and `x/crypto`. It streams in 64 KiB authenticated chunks, so memory stays constant.
- `crypt.Age{Recipients []*age.HybridRecipient; Identities []*age.HybridIdentity}` implements `WrapWriter` with `age.Encrypt` and `WrapReader` with `age.Decrypt`. The existing order (zstd → age → hash) means the manifest's size and SHA-256 cover the ciphertext, as the `encryption` spec requires. The stored-object checksum is still checked before decryption is trusted.
- **Post-quantum keys only.** Recipients are parsed with `age.ParseHybridRecipient` (`age1pq1…`, ML-KEM-768 + X25519) and identities line by line with `age.ParseHybridIdentity` (`AGE-SECRET-KEY-PQ-1…`), skipping blank and `#` lines. age v1.4 deprecates classic X25519 keys, `age-keygen` generates hybrid keys by default, and age refuses to encrypt one file to both kinds, so accepting classic keys would only add a configuration error for mixes and keys that a future quantum computer could break. Classic keys get a dedicated error that points to `age-keygen`. Nothing has been released, so no stored set uses classic keys. The manifest stores recipient strings, so another key type could be added later without a format change.
- Hybrid public keys are about 1,950 characters. The manifest and the age header of each object grow by about 2 KB and 1 KB per recipient, which is negligible. `list --set` shows each recipient shortened to its first and last characters.
- **Planning-time match.** For an encrypted set, restore computes `identity.Recipient().String()` for each identity and intersects the results with `manifest.encryption.recipients`. An empty intersection, or a missing identity, becomes a refusal collected with the other plan checks, with nothing changed. If someone edits the manifest's recipient list, the planning check can pass and decryption still fails. That case is caught per object, as a failed database (spec: "Encrypted objects are authenticated on restore").
- `backup.Deps.Stage` is set from config. In `internal/restore`, the stage comes from the plan (Decrypter for encrypted sets, Identity otherwise) and is used for both dumps and the roles file. If `restore-globals-existing-roles` lands first, its planning-time roles-file read must go through the same stage. If this change lands first, that change picks it up when it rebases. Tasks call this out.

### D7. Manifest stays format 1

`manifest.Encryption` gains typed fields (`Method string`, `Recipients []string`) and keeps the raw JSON, so that an unknown shape is detected (`Known() bool`) instead of decoded wrongly. Marshal writes `null` when unencrypted, so unencrypted manifests are byte-for-byte what they are today. No bump to format 2: there is no published reader that would misread an encrypted set, and every unencrypted set written so far stays valid.

### D8. Heartbeat (`internal/heartbeat`)

- `Client{URL *url.URL, HTTP *http.Client, Sleep func(time.Duration)}` with `Report(ctx, ok bool)`. The failure URL is built from a parsed copy: the trailing `/` is trimmed from `Path` (and from `RawPath` when set), then `/fail` is appended, and `RawQuery` is kept.
- `GET`, a 10 s timeout per attempt, 3 attempts with 1 s and 2 s delays, retried on network errors, 429 and 5xx. `User-Agent: pg-lifeboat/<version>`.
- **Redaction:** `net/http` errors are `*url.Error`, which embed the full URL. The client unwraps to the inner error and reports `scheme://host` only. Logging uses a `Redacted()` method, and `Config.String`/`LogValue` show the heartbeat as host only.
- For an interrupted run, `backupOnce` calls `Report` with a fresh context (`context.WithoutCancel` + 5 s timeout) and one attempt.

### D9. Configuration

New fields on `config.Config`: `Schedule *cron.Schedule` (parsed) with `Location *time.Location`, `Retention retention.Rules` (zero means off), `Heartbeat *url.URL`, `Encryption struct{ Recipients; Identities }`. Validation goes into the existing one-pass loader, so every new error is reported together with the others.

- `TZ` is loaded with `time.LoadLocation` only when `PGL_SCHEDULE` is set. Go otherwise falls back to UTC silently on an unknown `TZ`, which would run backups at the wrong hour.
- `ProfileSchedule` (source, storage and schedule required) and `ProfilePrune` (storage required, source optional, at least one retention rule) join the existing profiles.
- Error messages for the identity and the heartbeat URL never echo the value. A recipient error may name the entry's position, since recipients are public.

### D10. Time-zone data in the binary

`cmd/pg-lifeboat` imports `time/tzdata` (about 450 KB). The schedule then works in any zone on the read-only, slim image, without installing the `tzdata` package and without depending on it staying in the base image.

### D11. Release workflow

- `ci.yml` gains `workflow_call`. The new `release.yml` runs on `push: tags: ['v[0-9]+.[0-9]+.[0-9]+*']`, calls the CI workflow (lint, unit, integration, image smoke, e2e), and publishes only if that succeeds.
- Publishing uses `docker/metadata-action` with `type=semver` patterns `{{version}}`, `{{major}}.{{minor}}` and `{{major}}`. Its defaults do not emit the short tags or `latest` for pre-releases. Then `docker/build-push-action` builds `linux/amd64,linux/arm64` with `provenance: mode=max`, `sbom: true` and build args `VERSION` (the tag without `v`) and `COMMIT`.
- Then `gh release create "$TAG" --verify-tag --generate-notes`, with `--prerelease` when the tag contains `-`, and the image reference and digest prepended to the notes.
- Permissions are scoped to the publish job: `contents: write`, `packages: write`, `id-token: write` and `attestations: write`. Actions are pinned by commit SHA, as in `ci.yml`.

### D12. Docs and example

- `examples/compose/compose.yaml` plus `examples/compose/pg-lifeboat.env.example`. It shows a `postgres` service and a `pg-lifeboat` service with `read_only: true`, `restart: unless-stopped`, every setting from one `.env` file (the connection through the standard `PGHOST`, `PGUSER` and `PGPASSWORD` variables, with the `_FILE` variables documented as the hardening option), a schedule, GFS retention, a heartbeat and encryption recipients. CI validates the file with `docker compose config -q`.
- The README gains Scheduling, Retention, Heartbeat, Encryption (including "store the identity away from the backup host; consider two recipients") and Releases sections. It also updates the status banner and the storage-permissions text. No Kubernetes content.

## Risks / Trade-offs

- [A retention bug deletes good backups] → Decision logic is pure and tested table-driven over the spec's scenarios. The newest complete set, anything newer than it, sets less than 24 hours old with no manifest, and unreadable sets are always kept. Manifests are deleted first. `prune --dry-run` previews any rule change.
- [`DeleteObjects` incompatibility on some S3-compatible services] → Automatic per-key fallback, covered by a unit test on the store with a fake that answers `NotImplemented`. The SeaweedFS integration test covers the batch path.
- [The identity is lost, so encrypted sets cannot be read] → The README recommends a second recipient held offline. `list` shows the recipients a set needs. pg-lifeboat cannot mitigate this further by design.
- [The heartbeat URL token leaks through error strings] → `*url.Error` is unwrapped and only the host is reported. A test runs a failing heartbeat at debug level and asserts that the token never appears in output.
- [Clock jumps or a suspended host shift runs] → The loop re-reads the clock at least once a minute. Missed times are skipped rather than run in a burst.
- [Long-running process hits stale credentials or connections] → Store and server connection are opened per run. Nothing is held between runs except parsed config.
- [Two schedulers for one server] → Not prevented (non-goal). Each writes its own sets. Retention safeguards keep in-progress sets less than 24 hours old with no manifest. The README states one container per server.
- [Image CMD change] → Users who ran the image with no command got usage and exit 2. They now get the scheduler, or exit 2 with a clear message if `PGL_SCHEDULE` is unset. No release has been published, so nobody depends on the old behaviour.

## Migration Plan

- No storage format change. Existing unencrypted sets list, prune and restore unchanged, and can sit in the same bucket next to encrypted sets.
- Enabling encryption affects new sets only. Disabling it does too. Old encrypted sets still need their identity.
- Enabling retention on an existing bucket applies to all existing sets on the next run. The README tells users to run `prune --dry-run` first.
- Rollback: revert the commits. Sets written by this version are readable by the previous build only when unencrypted. Encrypted sets would fail to decompress there, which is acceptable before the first release.
- The first release (`v0.1.0`) is tagged after this change and `restore-globals-existing-roles` are both merged.
