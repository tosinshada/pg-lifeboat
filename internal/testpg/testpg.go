//go:build integration

// Package testpg starts throwaway PostgreSQL servers for integration tests.
// It is only compiled with the integration build tag.
package testpg

import (
	"context"
	"net"
	"net/url"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"github.com/tosinshada/pg-lifeboat/internal/pgclient"
)

// MajorEnv selects the PostgreSQL major version under test.
const MajorEnv = "PGL_TEST_PG_MAJOR"

// Major returns the major version to test against: PGL_TEST_PG_MAJOR, or the
// newest supported major when unset.
func Major(t *testing.T) int {
	t.Helper()
	v := os.Getenv(MajorEnv)
	if v == "" {
		return pgclient.MaxMajor
	}
	major, err := strconv.Atoi(v)
	if err != nil {
		t.Fatalf("%s=%q is not a number", MajorEnv, v)
	}
	return major
}

// Server is a running test server.
type Server struct {
	Major    int
	Password string
	// URL connects as the superuser "postgres" to database "postgres" with
	// TLS disabled.
	URL  string
	Host string
	Port int
}

// fixtures creates databases with distinct owners, encodings and flags.
var fixtures = []string{
	`CREATE ROLE app_owner`,
	`CREATE ROLE legacy_owner`,
	`CREATE DATABASE app OWNER app_owner ENCODING 'UTF8' LC_COLLATE 'en_US.utf8' LC_CTYPE 'en_US.utf8' TEMPLATE template0`,
	`CREATE DATABASE legacy OWNER legacy_owner ENCODING 'LATIN1' LC_COLLATE 'C' LC_CTYPE 'C' TEMPLATE template0`,
	`CREATE DATABASE locked ALLOW_CONNECTIONS false`,
	`CREATE DATABASE "App"`,
}

// Start runs postgres:<major> with the given superuser password, creates the
// fixture databases and stops the container when the test ends.
func Start(t *testing.T, password string) Server {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	major := Major(t)
	ctr, err := postgres.Run(ctx, "postgres:"+strconv.Itoa(major),
		postgres.WithUsername("postgres"),
		postgres.WithPassword(password),
		postgres.WithDatabase("postgres"),
		postgres.BasicWaitStrategies(),
	)
	testcontainers.CleanupContainer(t, ctr)
	if err != nil {
		t.Fatalf("starting postgres:%d: %v", major, err)
	}

	url, err := ctr.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	host, err := ctr.Host(ctx)
	if err != nil {
		t.Fatal(err)
	}
	port, err := ctr.MappedPort(ctx, "5432/tcp")
	if err != nil {
		t.Fatal(err)
	}

	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("connecting to set up fixtures: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	for _, stmt := range fixtures {
		if _, err := conn.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	return Server{Major: major, Password: password, URL: url, Host: host, Port: int(port.Num())}
}

// Exec runs statements as the superuser in database "postgres".
func (s Server) Exec(t *testing.T, stmts ...string) {
	t.Helper()
	s.ExecIn(t, "postgres", stmts...)
}

// ExecIn runs statements as the superuser in database db.
func (s Server) ExecIn(t *testing.T, db string, stmts ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	conn, err := pgx.Connect(ctx, s.URLAs("postgres", s.Password, db))
	if err != nil {
		t.Fatalf("connecting to %s: %v", db, err)
	}
	defer func() { _ = conn.Close(ctx) }()
	for _, stmt := range stmts {
		if _, err := conn.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
}

// URLAs returns a URL connecting as user with password to database db.
func (s Server) URLAs(user, password, db string) string {
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(user, password),
		Host:     net.JoinHostPort(s.Host, strconv.Itoa(s.Port)),
		Path:     "/" + db,
		RawQuery: "sslmode=disable",
	}
	return u.String()
}
