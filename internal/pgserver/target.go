package pgserver

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/tosinshada/pg-lifeboat/internal/config"
)

// ConnectDatabase opens a connection with the given settings to database db
// instead of the configured one.
func ConnectDatabase(ctx context.Context, conn config.Connection, db string, timeout time.Duration) (*Session, error) {
	cfg := conn.PGXConfig()
	if cfg == nil {
		return nil, errors.New("no connection settings")
	}
	cfg.Database = db
	cfg.ConnectTimeout = timeout
	connectCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	c, err := pgx.ConnectConfig(connectCtx, cfg)
	if err != nil {
		return nil, fmt.Errorf("database %q: %w", db, ConnectError(ctx, err, TargetOf(conn), timeout))
	}
	return &Session{conn: c}, nil
}

// CurrentDatabase returns the database the session is connected to.
func (s *Session) CurrentDatabase(ctx context.Context) (string, error) {
	var name string
	if err := s.conn.QueryRow(ctx, "SELECT current_database()").Scan(&name); err != nil {
		return "", fmt.Errorf("reading the current database: %w", err)
	}
	return name, nil
}

// SessionUser returns the role the session logged in as. It is unaffected
// by SET ROLE, unlike current_user.
func (s *Session) SessionUser(ctx context.Context) (string, error) {
	var name string
	if err := s.conn.QueryRow(ctx, "SELECT session_user").Scan(&name); err != nil {
		return "", fmt.Errorf("reading the session user: %w", err)
	}
	return name, nil
}

// RoleNames lists the names of the server's roles.
func (s *Session) RoleNames(ctx context.Context) ([]string, error) {
	rows, err := s.conn.Query(ctx, "SELECT rolname FROM pg_catalog.pg_roles ORDER BY rolname")
	if err != nil {
		return nil, fmt.Errorf("listing roles: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("listing roles: %w", err)
	}
	return names, nil
}

// emptinessQuery reports whether the connected database holds user-created
// relations, routines, types or schemas beyond those of a newly created
// database. Objects belonging to an extension do not count: an extension's
// members, and objects tied to a member by an internal dependency (array and
// multirange types, a composite type's relation).
const emptinessQuery = `
WITH member AS (
    SELECT classid, objid FROM pg_catalog.pg_depend WHERE deptype = 'e'
),
owned AS (
    SELECT classid, objid FROM member
    UNION
    SELECT d.classid, d.objid
    FROM pg_catalog.pg_depend AS d
    JOIN member AS m ON m.classid = d.refclassid AND m.objid = d.refobjid
    WHERE d.deptype = 'i'
    UNION
    SELECT d.refclassid, d.refobjid
    FROM pg_catalog.pg_depend AS d
    JOIN member AS m ON m.classid = d.classid AND m.objid = d.objid
    WHERE d.deptype = 'i'
),
sys AS (
    SELECT oid FROM pg_catalog.pg_namespace
    WHERE nspname IN ('pg_catalog', 'information_schema')
       OR nspname LIKE 'pg\_toast%'
       OR nspname LIKE 'pg\_temp\_%'
)
SELECT NOT (
    EXISTS (
        SELECT 1 FROM pg_catalog.pg_namespace AS n
        WHERE n.oid NOT IN (SELECT oid FROM sys) AND n.nspname <> 'public'
          AND (('pg_catalog.pg_namespace'::regclass, n.oid) NOT IN (SELECT classid, objid FROM owned)))
    OR EXISTS (
        SELECT 1 FROM pg_catalog.pg_class AS c
        WHERE c.relnamespace NOT IN (SELECT oid FROM sys)
          AND c.relkind NOT IN ('i', 'I', 't')
          AND (('pg_catalog.pg_class'::regclass, c.oid) NOT IN (SELECT classid, objid FROM owned))
          AND (('pg_catalog.pg_type'::regclass, c.reltype) NOT IN (SELECT classid, objid FROM owned)))
    OR EXISTS (
        SELECT 1 FROM pg_catalog.pg_proc AS p
        WHERE p.pronamespace NOT IN (SELECT oid FROM sys)
          AND (('pg_catalog.pg_proc'::regclass, p.oid) NOT IN (SELECT classid, objid FROM owned)))
    OR EXISTS (
        SELECT 1 FROM pg_catalog.pg_type AS t
        WHERE t.typnamespace NOT IN (SELECT oid FROM sys)
          AND t.typrelid = 0
          AND (('pg_catalog.pg_type'::regclass, t.oid) NOT IN (SELECT classid, objid FROM owned)))
)`

// IsEmpty reports whether the connected database holds no user-created
// relations, routines, types or schemas.
func (s *Session) IsEmpty(ctx context.Context) (bool, error) {
	var empty bool
	if err := s.conn.QueryRow(ctx, emptinessQuery).Scan(&empty); err != nil {
		return false, fmt.Errorf("checking whether the database is empty: %w", err)
	}
	return empty, nil
}

// DatabaseSpec is the metadata a database is created from.
type DatabaseSpec struct {
	Name     string
	Owner    string
	Encoding string
	Collate  string
	CType    string
	// LocaleProvider is libc, icu or builtin; empty means libc.
	LocaleProvider string
	Locale         string
	ICURules       string
}

// QuoteIdent quotes an identifier.
func QuoteIdent(s string) string { return pgx.Identifier{s}.Sanitize() }

// QuoteLiteral quotes a string literal for a statement that takes no bind
// parameters. Backslashes are doubled and an E” literal is used when one is
// present, so the result is correct whatever standard_conforming_strings is.
func QuoteLiteral(s string) string {
	q := "'" + strings.ReplaceAll(s, "'", "''") + "'"
	if strings.Contains(s, `\`) {
		return "E" + strings.ReplaceAll(q, `\`, `\\`)
	}
	return q
}

// CreateDatabaseSQL renders CREATE DATABASE for spec. The OWNER clause is
// left out when noOwner is set.
func CreateDatabaseSQL(spec DatabaseSpec, noOwner bool) string {
	var b strings.Builder
	b.WriteString("CREATE DATABASE " + QuoteIdent(spec.Name))
	if !noOwner && spec.Owner != "" {
		b.WriteString(" OWNER " + QuoteIdent(spec.Owner))
	}
	b.WriteString(" TEMPLATE template0")
	if spec.Encoding != "" {
		b.WriteString(" ENCODING " + QuoteLiteral(spec.Encoding))
	}
	if spec.Collate != "" {
		b.WriteString(" LC_COLLATE " + QuoteLiteral(spec.Collate))
	}
	if spec.CType != "" {
		b.WriteString(" LC_CTYPE " + QuoteLiteral(spec.CType))
	}
	switch spec.LocaleProvider {
	case ProviderICU:
		b.WriteString(" LOCALE_PROVIDER icu")
		if spec.Locale != "" {
			b.WriteString(" ICU_LOCALE " + QuoteLiteral(spec.Locale))
		}
		if spec.ICURules != "" {
			b.WriteString(" ICU_RULES " + QuoteLiteral(spec.ICURules))
		}
	case ProviderBuiltin:
		b.WriteString(" LOCALE_PROVIDER builtin")
		if spec.Locale != "" {
			b.WriteString(" BUILTIN_LOCALE " + QuoteLiteral(spec.Locale))
		}
	}
	return b.String()
}

// DropDatabaseSQL renders DROP DATABASE for name.
func DropDatabaseSQL(name string) string {
	return "DROP DATABASE " + QuoteIdent(name)
}

// sqlstateObjectInUse is raised when a database to drop has other sessions.
const sqlstateObjectInUse = "55006"

// ErrInUse reports a database that cannot be dropped because other sessions
// are connected to it.
var ErrInUse = errors.New("it is in use by other sessions; disconnect them and retry")

// CreateDatabase creates a database from spec.
func (s *Session) CreateDatabase(ctx context.Context, spec DatabaseSpec, noOwner bool) error {
	if _, err := s.conn.Exec(ctx, CreateDatabaseSQL(spec, noOwner)); err != nil {
		return fmt.Errorf("creating database %q: %w", spec.Name, statementError(err))
	}
	return nil
}

// DropDatabase drops a database. A database other sessions are connected to
// yields an error wrapping ErrInUse.
func (s *Session) DropDatabase(ctx context.Context, name string) error {
	_, err := s.conn.Exec(ctx, DropDatabaseSQL(name))
	if err == nil {
		return nil
	}
	if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) && pgErr.Code == sqlstateObjectInUse {
		return fmt.Errorf("dropping database %q: %w", name, ErrInUse)
	}
	return fmt.Errorf("dropping database %q: %w", name, statementError(err))
}

// statementError renders a server error with its SQLSTATE.
func statementError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return fmt.Errorf("%s: %s (SQLSTATE %s)", pgErr.Severity, pgErr.Message, pgErr.Code)
	}
	return err
}
