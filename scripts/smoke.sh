#!/usr/bin/env bash
# Smoke test for the pg-lifeboat container image.
#
# Usage: scripts/smoke.sh [image]            (default image: pg-lifeboat:dev)
#
# Environment:
#   SMOKE_PG_MAJORS  space-separated PostgreSQL majors of the servers `check`
#                    runs against (default "17"; CI uses "14 15 16 17 18 19")
#
# Asserts that the image runs the binary, bundles client tools for majors
# 14-19 including psql (each reporting its own major), runs as a non-root user, carries no
# PostgreSQL server packages, carries a public CA bundle, and that `check`
# succeeds against a real server with a read-only root filesystem, selects
# the matching client tools and shows the schedule's next run in TZ. With no
# command the image runs `schedule`, which needs PGL_SCHEDULE.
set -euo pipefail

# Stop Git Bash on Windows from rewriting container paths such as /usr/lib.
export MSYS_NO_PATHCONV=1

IMAGE="${1:-pg-lifeboat:dev}"
PG_MAJORS="${SMOKE_PG_MAJORS:-17}"
MIN_MAJOR=14
MAX_MAJOR=19

RUN_ID="pgl-smoke-$$"
NETWORK="$RUN_ID-net"
SERVER="$RUN_ID-pg"
PASSWORD="smoke-$RANDOM-$RANDOM"

failures=0
pass() { echo "ok   - $*"; }
fail() { echo "FAIL - $*" >&2; failures=$((failures + 1)); }

cleanup() {
  docker ps -aq --filter "name=^$SERVER-" | xargs -r docker rm -f >/dev/null 2>&1 || true
  docker network rm "$NETWORK" >/dev/null 2>&1 || true
}
trap cleanup EXIT

# Run a command in the image with a different entrypoint.
in_image() {
  local entrypoint="$1"
  shift
  docker run --rm --entrypoint "$entrypoint" "$IMAGE" "$@"
}

echo "# image: $IMAGE"

# 1. The entrypoint is the binary and `version` exits 0.
if out=$(docker run --rm "$IMAGE" version); then
  pass "version exits 0: $out"
else
  fail "version exited non-zero"
fi

# 2. Client tools for every supported major, each reporting its own major.
versions=$(in_image sh -c '
  for dir in /usr/lib/postgresql/*/bin; do
    major=$(basename "$(dirname "$dir")")
    for tool in pg_dump pg_dumpall pg_restore psql; do
      printf "%s %s %s\n" "$major" "$tool" "$("$dir/$tool" --version)"
    done
  done')
for major in $(seq "$MIN_MAJOR" "$MAX_MAJOR"); do
  for tool in pg_dump psql; do
    count=$(grep -cE "^${major} ${tool} ${tool} \(PostgreSQL\) ${major}([.]|beta|rc)" <<<"$versions" || true)
    if [ "$count" -eq 1 ]; then
      pass "$tool --version in the $major directory reports major $major"
    else
      fail "$tool --version in the $major directory reports major $major $count times"
    fi
  done
done
dump_dirs=$(grep -c ' pg_dump pg_dump ' <<<"$versions" || true)
if [ "$dump_dirs" -eq $((MAX_MAJOR - MIN_MAJOR + 1)) ]; then
  pass "exactly $dump_dirs per-major client directories"
else
  fail "found $dump_dirs per-major client directories, want $((MAX_MAJOR - MIN_MAJOR + 1))"
fi
mismatched=$(awk '{ v = $5; sub(/[.].*/, "", v); sub(/(beta|rc|devel).*/, "", v); if (v != $1) print }' <<<"$versions")
if [ -z "$mismatched" ]; then
  pass "every tool reports the major of its directory"
else
  fail "tools reporting the wrong major:"$'\n'"$mismatched"
fi

# 3. The default user is not root.
uid=$(in_image id -u)
if [ "$uid" != "0" ]; then
  pass "default user id is $uid"
else
  fail "default user is root"
fi

# 4. No PostgreSQL server packages are installed.
servers=$(in_image sh -c "dpkg-query -W -f='\${Package}\n' | grep -E '^postgresql-[0-9]+\$' || true")
if [ -z "$servers" ]; then
  pass "no postgresql-<N> server packages installed"
else
  fail "server packages installed: $servers"
fi

# 5. A public CA bundle is present for verified TLS connections.
if in_image test -s /etc/ssl/certs/ca-certificates.crt; then
  pass "public CA certificate bundle present"
else
  fail "no CA certificate bundle at /etc/ssl/certs/ca-certificates.crt"
fi

# 6. With no command the image runs `schedule`, which refuses to start
#    without PGL_SCHEDULE.
set +e
out=$(docker run --rm --read-only "$IMAGE" 2>&1)
code=$?
set -e
if [ "$code" -eq 2 ] && grep -q 'PGL_SCHEDULE is required by the schedule command' <<<"$out"; then
  pass "no command and no PGL_SCHEDULE exits 2 naming PGL_SCHEDULE"
else
  fail "no command and no PGL_SCHEDULE exited $code: $out"
fi

# 7. `check` against a real server of each requested major, read-only root
#    filesystem.
docker network create "$NETWORK" >/dev/null

check_against() {
  local major="$1" server="$SERVER-$1" ready="" errfile report stderr code
  docker pull -q "postgres:$major" >/dev/null
  docker run -d --name "$server" --network "$NETWORK"     -e POSTGRES_PASSWORD="$PASSWORD" "postgres:$major" >/dev/null
  for _ in $(seq 1 60); do
    if docker exec "$server" pg_isready -U postgres -h 127.0.0.1 >/dev/null 2>&1; then
      ready=1
      break
    fi
    sleep 1
  done
  if [ -z "$ready" ]; then
    fail "postgres:$major did not become ready"
    return
  fi

  errfile=$(mktemp)
  set +e
  report=$(docker run --rm --read-only --network "$NETWORK"     -e PGL_DATABASE_URL="postgres://postgres:$PASSWORD@$server:5432/postgres?sslmode=disable"     -e TZ=America/New_York -e PGL_SCHEDULE="0 2 * * *"     "$IMAGE" check 2>"$errfile")
  code=$?
  set -e
  stderr=$(cat "$errfile")
  rm -f "$errfile"

  if [ "$code" -eq 0 ]; then
    pass "PostgreSQL $major: check exits 0 with a read-only root filesystem"
  else
    fail "PostgreSQL $major: check exited $code: $stderr"
  fi
  if grep -qE "^Client tools: +PostgreSQL $major in /usr/lib/postgresql/$major/bin$" <<<"$report"; then
    pass "PostgreSQL $major: check selected the matching client tools"
  else
    fail "PostgreSQL $major: report does not show the PostgreSQL $major client tools:"$'
'"$report"
  fi
  if grep -qE '^  Schedule: +0 2 \* \* \* \(America/New_York\); next run [0-9-]+ 02:00 E[SD]T$' <<<"$report"; then
    pass "PostgreSQL $major: check shows the next run in TZ with the bundled zone data"
  else
    fail "PostgreSQL $major: report does not show the next run in America/New_York"
  fi
  if grep -qF "$PASSWORD" <<<"$report$stderr"; then
    fail "PostgreSQL $major: check output contains the password"
  else
    pass "PostgreSQL $major: check output does not contain the password"
  fi
  echo "$report" | sed 's/^/#   /'
  docker rm -f "$server" >/dev/null 2>&1 || true
}

for major in $PG_MAJORS; do
  check_against "$major"
done

if [ "$failures" -gt 0 ]; then
  echo "# $failures check(s) failed" >&2
  exit 1
fi
echo "# all checks passed"
