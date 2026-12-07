# Tasks

## 1. Repository bootstrap

- [ ] 1.1 Create a working branch off `main` for this change; verify `git status` shows the new branch with a clean tree
- [ ] 1.2 Review the committed `.gitignore` against the planned layout (binary at repo root, coverage files, editor folders) and extend it only if something is missing; verify `git status` stays clean after `go build ./cmd/pg-lifeboat` once that package exists
- [ ] 1.3 Add `.dockerignore` and `.gitattributes` forcing LF for `*.sh` and `Dockerfile`; verify `git check-attr eol scripts/smoke.sh` reports `lf`
- [ ] 1.4 Add `LICENSE` (MIT, "Copyright (c) 2026 Tosin Shada"); verify the file's first line is `MIT License`
- [ ] 1.5 Run `go mod init github.com/tosinshada/pg-lifeboat` with `go 1.27`; verify `go version` reports `amd64` and `go mod verify` succeeds
- [ ] 1.6 Create the package directories from design D1 with a `doc.go` in each; verify `go build ./...` succeeds
- [ ] 1.7 Add `.golangci.yml` enabling `errcheck`, `govet`, `staticcheck`, `revive`, `gosec`, `gofmt`; verify `golangci-lint run` passes on the empty skeleton

## 2. Configuration

- [ ] 2.1 Implement the variable table and loader in `internal/config` with an injected environment lookup, defaults per the `configuration` spec, and list parsing (trim, drop empties, de-duplicate); verify with table-driven unit tests for the "Defaults apply" and "List values tolerate whitespace" scenarios
- [ ] 2.2 Implement `_FILE` handling for `PGL_DATABASE_URL` (trim one trailing line ending, error when both forms set, error naming variable and path when unreadable); verify unit tests cover all three "Secrets can be supplied through files" scenarios
- [ ] 2.3 Parse the connection string with pgx `ParseConfig`, including `PG*` fallback and the "no connection settings" error, replacing pgx parse errors with a message that does not echo the input; verify unit tests cover both fallback scenarios and assert the unparseable-value error does not contain the value
- [ ] 2.4 Implement validation of `PGL_LOG_LEVEL`, `PGL_LOG_FORMAT`, `PGL_CONNECT_TIMEOUT` and `PGL_PG_CLIENT_ROOT`, aggregating all errors into one configuration error; verify a unit test with two invalid variables finds both names in the error
- [ ] 2.5 Implement server-name resolution (explicit validation, derivation from host with character replacement, explicit name required for multi-host and Unix-socket connections); verify unit tests cover the four "Server name" scenarios
- [ ] 2.6 Implement the redacted connection display form and ensure no config type prints the password via `String`, `GoString` or `slog.LogValuer`; verify a unit test formats the config with `%v`, `%+v`, `%#v` and through `slog` and asserts the password is absent

## 3. Server discovery

- [ ] 3.1 Implement connect in `internal/pgserver` with the configured timeout and context cancellation, mapping unreachable and authentication failures to errors naming host, port and user; verify unit tests on the error mapping, with integration coverage in 3.6
- [ ] 3.2 Implement version detection from `server_version_num` and `server_version`; verify a unit test of the major-version arithmetic for 14.x through 19.x
- [ ] 3.3 Implement the database listing query from design D6 returning name, owner, encoding, collation, ctype, template and allow-connection flags ordered by name; verified by the integration test in 3.6
- [ ] 3.4 Implement the selection rules in `internal/selection` as a pure function over the listing: `all` mode with template, non-connectable, managed-service and user exclusions; named mode with case-sensitive matching and an error listing every missing or ineligible name; empty-result error; verify table-driven unit tests cover every scenario under "Selecting all databases", "Selecting named databases" and "An empty selection is an error"
- [ ] 3.5 Implement client tool lookup in `internal/pgclient` (`<root>/<major>/bin`, range 14–19, all three tools present and executable); verify unit tests against a temporary directory tree cover the four "Client tools match" scenarios
- [ ] 3.6 Add integration tests behind the `integration` build tag using testcontainers-go with the major from `PGL_TEST_PG_MAJOR`: create databases with distinct owner and encoding, then assert version, listing metadata, `all` selection, named selection, missing-name error, wrong-password error and unreachable-port error; verify `go test -tags integration ./...` passes locally against the default major

## 4. Command-line interface

- [ ] 4.1 Add `internal/buildinfo` with version and commit variables set through `-ldflags`, defaulting to `dev`; verify `go run ./cmd/pg-lifeboat version` prints `dev`
- [ ] 4.2 Implement the cobra root command, usage-on-no-command behaviour, and the error-to-exit-code mapping from design D4 with `main` as the only `os.Exit` caller; verify unit tests assert exit code 2 for no arguments, unknown command and unknown flag
- [ ] 4.3 Implement logging setup with `slog` (text or JSON handler, level filter, stderr only); verify unit tests assert JSON lines parse with time, level and message fields, and that `error` level suppresses info lines
- [ ] 4.4 Implement the `version` command so it runs without loading configuration; verify a test runs it with an empty environment and gets exit code 0
- [ ] 4.5 Implement the `check` command: load config, connect, detect version, select client tools, list and select databases, write the report to stdout; verify a unit test with faked discovery asserts the report content and that stdout contains only the report
- [ ] 4.6 Wire signal handling so interrupt and termination cancel the command context; verify a test that cancels the context during a blocked connect returns before the connect timeout with a non-zero exit code
- [ ] 4.7 Add an integration test that runs `check` end to end against a testcontainers server with a client root pointing at a fake tool tree, with the password set to a known marker; verify exit code 0, the expected report, and that the marker appears in neither stdout nor stderr at `debug` level

## 5. Container image

- [ ] 5.1 Write the multi-stage `Dockerfile` per design D8 (cross-compiling build stage; `debian:trixie-slim` runtime with the PostgreSQL apt repository, `postgresql-client-14` to `-19`, `ca-certificates`, UID 10001, `ENTRYPOINT ["pg-lifeboat"]`); verify `docker build -t pg-lifeboat:dev .` succeeds
- [ ] 5.2 Write `scripts/smoke.sh` asserting: `version` exits 0; `pg_dump --version` from each `/usr/lib/postgresql/<N>/bin` reports majors 14–19 exactly once each; `id -u` in the container is not 0; no `postgresql-<N>` server package is installed; verify the script passes against the image from 5.1
- [ ] 5.3 Extend `scripts/smoke.sh` to start a `postgres` container on a Docker network and run the image's `check` against it with `--read-only`; verify exit code 0 and that the report shows the matching client major
- [ ] 5.4 Build for both platforms with `docker buildx build --platform linux/amd64,linux/arm64 .`; verify both platform builds complete

## 6. Continuous integration

- [ ] 6.1 Add `.github/workflows/ci.yml` with pinned action versions, the Go version read from `go.mod`, and a `lint` job (`gofmt` check, `go vet`, `golangci-lint`); verify the job passes on a pushed branch
- [ ] 6.2 Add the `unit` job running `go test -race ./...`; verify it passes in CI
- [ ] 6.3 Add the `integration` job with a matrix over PostgreSQL majors 14–19 setting `PGL_TEST_PG_MAJOR`; verify all six matrix entries pass in CI
- [ ] 6.4 Add the `image` job: buildx build for `linux/amd64` and `linux/arm64` without pushing, then load the amd64 image and run `scripts/smoke.sh`; verify the job passes in CI

## 7. Documentation and wrap-up

- [ ] 7.1 Write the README stub: what pg-lifeboat is, pre-release status, the variables from the `configuration` spec, how to build, run unit and integration tests, build the image and run `check`, plus a development prerequisites note (Go 1.27, Docker, and on Windows a 64-bit MinGW-w64 GCC for `-race`); verify each documented command runs as written
- [ ] 7.2 Record the measured image size in the README; verify the figure matches `docker image ls`
- [ ] 7.3 Run `go test -race ./...` locally across the finished code; verify it passes with no race reports
- [ ] 7.4 Run `openspec validate project-skeleton --strict` and walk every spec scenario against a test or smoke-script assertion, listing any scenario without coverage; verify validation passes and the uncovered list is empty or each gap is explained
