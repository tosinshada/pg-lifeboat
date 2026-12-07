package pgserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/tosinshada/pg-lifeboat/internal/config"
)

// Version is the server's version as reported by the server itself.
type Version struct {
	// Num is server_version_num, for example 170012.
	Num int
	// Full is the version from server_version without distribution suffixes,
	// for example "17.12".
	Full string
	// Major is the major version, for example 17.
	Major int
}

// Locale providers.
const (
	ProviderLibc    = "libc"
	ProviderICU     = "icu"
	ProviderBuiltin = "builtin"
)

// Database is one entry of the server's database listing.
type Database struct {
	Name     string
	Owner    string
	Encoding string
	Collate  string
	CType    string
	// LocaleProvider is libc, icu or builtin; libc on servers without
	// locale providers.
	LocaleProvider string
	// Locale is the provider's locale (datlocale, or daticulocale before
	// PostgreSQL 17); empty for libc.
	Locale string
	// ICURules are the ICU collation rules; empty when none.
	ICURules   string
	IsTemplate bool
	AllowConn  bool
}

// Session is an open connection to the server.
type Session struct {
	conn *pgx.Conn
}

// Target describes where a connection goes, for error messages.
type Target struct {
	Host string
	Port uint16
	User string
	// Password is scrubbed from error text; it is never printed.
	Password string
}

func (t Target) address() string {
	if strings.HasPrefix(t.Host, "/") {
		return t.Host + ":" + strconv.Itoa(int(t.Port))
	}
	return net.JoinHostPort(t.Host, strconv.Itoa(int(t.Port)))
}

// TargetOf returns the target of the given connection settings.
func TargetOf(c config.Connection) Target {
	return Target{Host: c.Host(), Port: c.Port(), User: c.User(), Password: c.Password()}
}

// Connect opens one connection to the server, giving up after timeout or
// when ctx is cancelled. Errors name the host, port and user.
func Connect(ctx context.Context, conn config.Connection, timeout time.Duration) (*Session, error) {
	cfg := conn.PGXConfig()
	if cfg == nil {
		return nil, errors.New("no connection settings")
	}
	// The overall deadline below bounds every attempt, including fallbacks.
	cfg.ConnectTimeout = timeout

	connectCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	c, err := pgx.ConnectConfig(connectCtx, cfg)
	if err != nil {
		return nil, ConnectError(ctx, err, TargetOf(conn), timeout)
	}
	return &Session{conn: c}, nil
}

// Authentication-related SQLSTATE codes.
const (
	sqlstateInvalidPassword      = "28P01"
	sqlstateInvalidAuthorization = "28000"
)

// ConnectError maps a failed connection attempt to an error that names the
// target and states the cause, with the password scrubbed. parent is the
// caller's context, used to tell an interruption from a timeout.
func ConnectError(parent context.Context, err error, t Target, timeout time.Duration) error {
	var mapped error
	var pgErr *pgconn.PgError
	switch {
	case errors.As(err, &pgErr) && (pgErr.Code == sqlstateInvalidPassword || pgErr.Code == sqlstateInvalidAuthorization):
		mapped = fmt.Errorf("connecting to %s: authentication failed for user %q", t.address(), t.User)
	case parent.Err() != nil:
		mapped = fmt.Errorf("connecting to %s as user %q: interrupted", t.address(), t.User)
	case errors.Is(err, context.DeadlineExceeded) || pgconn.Timeout(err):
		mapped = fmt.Errorf("connecting to %s as user %q: no response within %s", t.address(), t.User, timeout)
	default:
		mapped = fmt.Errorf("connecting to %s as user %q: %s", t.address(), t.User, cause(err))
	}
	return scrub(mapped, t.Password)
}

// cause returns the most specific message in err's chain that still says
// something useful, without pgconn's "failed to connect to ..." preamble.
func cause(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Severity + ": " + pgErr.Message + " (SQLSTATE " + pgErr.Code + ")"
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Err != nil {
		return opErr.Err.Error()
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return dnsErr.Error()
	}
	return err.Error()
}

// scrub removes the password from an error's text, as a last line of defence.
func scrub(err error, password string) error {
	if err == nil || password == "" || !strings.Contains(err.Error(), password) {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), password, "[redacted]"))
}

// Close releases the connection.
func (s *Session) Close(ctx context.Context) error {
	return s.conn.Close(ctx)
}

// Version reads the server version.
func (s *Session) Version(ctx context.Context) (Version, error) {
	var num, full string
	if err := s.conn.QueryRow(ctx, "SHOW server_version_num").Scan(&num); err != nil {
		return Version{}, fmt.Errorf("reading server_version_num: %w", err)
	}
	if err := s.conn.QueryRow(ctx, "SHOW server_version").Scan(&full); err != nil {
		return Version{}, fmt.Errorf("reading server_version: %w", err)
	}
	return ParseVersion(num, full)
}

// ParseVersion derives a Version from server_version_num and server_version.
// The major version is server_version_num / 10000, which holds for
// PostgreSQL 10 and later.
func ParseVersion(num, full string) (Version, error) {
	n, err := strconv.Atoi(strings.TrimSpace(num))
	if err != nil || n <= 0 {
		return Version{}, fmt.Errorf("unexpected server_version_num %q", num)
	}
	display := strings.TrimSpace(full)
	if fields := strings.Fields(display); len(fields) > 0 {
		display = fields[0]
	}
	return Version{Num: n, Full: display, Major: n / 10000}, nil
}

// databasesQuery lists databases with the metadata needed to recreate them.
// pg_database is readable by every role. The locale provider columns were
// added in PostgreSQL 15 and 16 and one was renamed in 17; reading them
// through to_jsonb yields null where a column does not exist, so one query
// serves every supported major.
const databasesQuery = `
SELECT d.datname,
       COALESCE(r.rolname, ''),
       pg_encoding_to_char(d.encoding),
       COALESCE(d.datcollate, ''),
       COALESCE(d.datctype, ''),
       COALESCE(to_jsonb(d) ->> 'datlocprovider', 'c'),
       COALESCE(to_jsonb(d) ->> 'datlocale', to_jsonb(d) ->> 'daticulocale', ''),
       COALESCE(to_jsonb(d) ->> 'daticurules', ''),
       d.datistemplate,
       d.datallowconn
FROM pg_catalog.pg_database AS d
LEFT JOIN pg_catalog.pg_roles AS r ON r.oid = d.datdba
ORDER BY d.datname`

// ProviderName maps a datlocprovider code to its name.
func ProviderName(code string) string {
	switch code {
	case "i":
		return ProviderICU
	case "b":
		return ProviderBuiltin
	default:
		return ProviderLibc
	}
}

// Databases lists the server's databases ordered by name.
func (s *Session) Databases(ctx context.Context) ([]Database, error) {
	rows, err := s.conn.Query(ctx, databasesQuery)
	if err != nil {
		return nil, fmt.Errorf("listing databases: %w", err)
	}
	dbs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Database, error) {
		var d Database
		var provider string
		err := row.Scan(&d.Name, &d.Owner, &d.Encoding, &d.Collate, &d.CType,
			&provider, &d.Locale, &d.ICURules, &d.IsTemplate, &d.AllowConn)
		d.LocaleProvider = ProviderName(provider)
		return d, err
	})
	if err != nil {
		return nil, fmt.Errorf("listing databases: %w", err)
	}
	return dbs, nil
}

// RolePasswordsReadable reports whether the connecting role may read role
// password hashes, without reading them.
func (s *Session) RolePasswordsReadable(ctx context.Context) (bool, error) {
	var ok bool
	if err := s.conn.QueryRow(ctx, "SELECT has_table_privilege('pg_catalog.pg_authid', 'SELECT')").Scan(&ok); err != nil {
		return false, fmt.Errorf("checking access to role passwords: %w", err)
	}
	return ok, nil
}
