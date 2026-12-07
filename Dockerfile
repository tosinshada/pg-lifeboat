# syntax=docker/dockerfile:1

# ---------------------------------------------------------------------------
# Build stage: runs on the build platform and cross-compiles for the target,
# so arm64 images are built without emulating the Go toolchain.
# ---------------------------------------------------------------------------
FROM --platform=$BUILDPLATFORM golang:1.27 AS build

ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
ARG COMMIT=dev

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath \
      -ldflags "-s -w \
        -X github.com/tosinshada/pg-lifeboat/internal/buildinfo.Version=${VERSION} \
        -X github.com/tosinshada/pg-lifeboat/internal/buildinfo.Commit=${COMMIT}" \
      -o /out/pg-lifeboat ./cmd/pg-lifeboat

# ---------------------------------------------------------------------------
# Runtime stage: Debian with the PostgreSQL client tools for every supported
# major version, installed side by side under /usr/lib/postgresql/<major>/bin.
# ---------------------------------------------------------------------------
FROM debian:trixie-slim

ARG PG_MAJORS="14 15 16 17 18 19"

# Signing key for apt.postgresql.org, pinned by checksum.
ADD --chmod=644 \
    --checksum=sha256:0144068502a1eddd2a0280ede10ef607d1ec592ce819940991203941564e8e76 \
    https://www.postgresql.org/media/keys/ACCC4CF8.asc \
    /etc/apt/keyrings/apt.postgresql.org.asc

RUN set -eux; \
    export DEBIAN_FRONTEND=noninteractive; \
    apt-get update; \
    apt-get install -y --no-install-recommends ca-certificates; \
    echo "deb [signed-by=/etc/apt/keyrings/apt.postgresql.org.asc] https://apt.postgresql.org/pub/repos/apt trixie-pgdg main" \
      > /etc/apt/sources.list.d/pgdg.list; \
    apt-get update; \
    packages=""; \
    for major in $PG_MAJORS; do packages="$packages postgresql-client-$major"; done; \
    apt-get install -y --no-install-recommends $packages; \
    for major in $PG_MAJORS; do \
      for tool in pg_dump pg_dumpall pg_restore psql; do \
        test -x "/usr/lib/postgresql/$major/bin/$tool"; \
      done; \
    done; \
    rm -rf /var/lib/apt/lists/*; \
    groupadd --system --gid 10001 pglifeboat; \
    useradd --system --uid 10001 --gid 10001 --no-create-home --home-dir /nonexistent \
      --shell /usr/sbin/nologin pglifeboat

COPY --from=build /out/pg-lifeboat /usr/local/bin/pg-lifeboat

USER 10001:10001
ENTRYPOINT ["pg-lifeboat"]
# With no command the container runs the scheduler, which needs PGL_SCHEDULE.
CMD ["schedule"]
