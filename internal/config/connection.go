package config

import (
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// pgEnvKeywords maps the standard PostgreSQL environment variables to the
// connection-string keywords they set. They are read through the injected
// lookup so the fallback behaves the same in tests as in production.
var pgEnvKeywords = map[string]string{
	"PGHOST":               "host",
	"PGPORT":               "port",
	"PGDATABASE":           "dbname",
	"PGUSER":               "user",
	"PGPASSWORD":           "password",
	"PGPASSFILE":           "passfile",
	"PGAPPNAME":            "application_name",
	"PGCONNECT_TIMEOUT":    "connect_timeout",
	"PGSSLMODE":            "sslmode",
	"PGSSLKEY":             "sslkey",
	"PGSSLCERT":            "sslcert",
	"PGSSLCERTMODE":        "sslcertmode",
	"PGSSLSNI":             "sslsni",
	"PGSSLROOTCERT":        "sslrootcert",
	"PGSSLPASSWORD":        "sslpassword",
	"PGSSLNEGOTIATION":     "sslnegotiation",
	"PGTARGETSESSIONATTRS": "target_session_attrs",
	"PGSERVICE":            "service",
	"PGSERVICEFILE":        "servicefile",
	"PGOPTIONS":            "options",
	"PGCHANNELBINDING":     "channel_binding",
	"PGREQUIREAUTH":        "require_auth",
}

// Connection holds parsed connection settings. Its fields are unexported and
// every formatting path renders the redacted form, so the password cannot
// leak through fmt or slog.
type Connection struct {
	pgx      *pgx.ConnConfig
	kw       keywords
	redacted string
}

// PGXConfig returns a copy of the parsed pgx configuration for connecting.
// Callers must not log or print it.
func (c Connection) PGXConfig() *pgx.ConnConfig {
	if c.pgx == nil {
		return nil
	}
	return c.pgx.Copy()
}

// Host returns the primary host (a name, an address or a socket directory).
func (c Connection) Host() string {
	if c.pgx == nil {
		return ""
	}
	return c.pgx.Host
}

// Port returns the primary port.
func (c Connection) Port() uint16 {
	if c.pgx == nil {
		return 0
	}
	return c.pgx.Port
}

// User returns the user name the connection authenticates as.
func (c Connection) User() string {
	if c.pgx == nil {
		return ""
	}
	return c.pgx.User
}

// Password returns the password, for code that must scrub it from text it
// did not produce (such as driver error messages).
func (c Connection) Password() string {
	if c.pgx == nil {
		return ""
	}
	return c.pgx.Password
}

// Redacted returns the connection target with the password removed, in the
// form user@host:port/database?sslmode=mode.
func (c Connection) Redacted() string {
	if c.pgx == nil {
		return "(none)"
	}
	return c.redacted
}

// String implements fmt.Stringer with the redacted form.
func (c Connection) String() string { return c.Redacted() }

// GoString implements fmt.GoStringer with the redacted form.
func (c Connection) GoString() string { return "config.Connection{" + c.Redacted() + "}" }

// LogValue implements slog.LogValuer with the redacted form.
func (c Connection) LogValue() slog.Value { return slog.StringValue(c.Redacted()) }

// hosts returns the distinct hosts the connection may try, primary first.
func (c Connection) hosts() []string {
	if c.pgx == nil {
		return nil
	}
	seen := map[string]bool{c.pgx.Host: true}
	out := []string{c.pgx.Host}
	for _, fb := range c.pgx.Fallbacks {
		if !seen[fb.Host] {
			seen[fb.Host] = true
			out = append(out, fb.Host)
		}
	}
	return out
}

// connSource names where a connection string came from, for messages.
type connSource struct {
	// name is the variable or flag named in problems.
	name string
	// envFallback allows the PG* variables when no string is given.
	envFallback bool
}

// parseConnection builds connection settings from a connection string, or
// from the PG* variables when it is unset and the source allows that. Parse
// errors are replaced with a message that does not echo the input.
func parseConnection(l *loader, src connSource, connString string, explicit bool) (Connection, bool) {
	sslmode := ""
	if explicit {
		sslmode = sslModeFromConnString(connString)
	} else {
		if !src.envFallback {
			return Connection{}, false
		}
		connString = keywordStringFromEnv(l.lookup)
	}
	if sslmode == "" {
		if v, ok := l.lookup("PGSSLMODE"); ok && v != "" {
			sslmode = v
		} else {
			sslmode = "prefer"
		}
	}

	problem := func() (Connection, bool) {
		name := src.name
		if !explicit {
			name = "PG* environment variables"
		}
		l.problem("%s: cannot be parsed as a PostgreSQL connection string (URL or keyword/value form)", name)
		return Connection{}, false
	}
	parsed, err := pgx.ParseConfig(connString)
	if err != nil {
		return problem()
	}
	kw, err := parseKeywords(connString)
	if err != nil {
		return problem()
	}
	// pgx fills unset settings from the PG* variables; do the same so the
	// client tools, which get a clean environment, see the same settings.
	for envName, keyword := range pgEnvKeywords {
		if _, set := kw[keyword]; set {
			continue
		}
		if v, ok := l.lookup(envName); ok && v != "" {
			kw[keyword] = v
		}
	}
	if _, set := kw["user"]; !set && parsed.User != "" {
		kw["user"] = parsed.User
	}

	conn := Connection{pgx: parsed, kw: kw}
	conn.redacted = redactedTarget(conn, sslmode)
	return conn, true
}

// hasEnvConnection reports whether the PG* fallback provides a host.
func hasEnvConnection(lookup LookupFunc) bool {
	host, ok := lookup("PGHOST")
	return ok && host != ""
}

// keywordStringFromEnv renders the PG* variables as a keyword/value string.
func keywordStringFromEnv(lookup LookupFunc) string {
	names := make([]string, 0, len(pgEnvKeywords))
	for name := range pgEnvKeywords {
		names = append(names, name)
	}
	sort.Strings(names)
	var parts []string
	for _, name := range names {
		if v, ok := lookup(name); ok && v != "" {
			parts = append(parts, pgEnvKeywords[name]+"="+quoteConnValue(v))
		}
	}
	return strings.Join(parts, " ")
}

var keywordSSLMode = regexp.MustCompile(`(?:^|\s)sslmode\s*=\s*'?([A-Za-z-]+)`)

// sslModeFromConnString extracts sslmode for display only; pgx has already
// applied it to the TLS settings.
func sslModeFromConnString(s string) string {
	if strings.HasPrefix(s, "postgres://") || strings.HasPrefix(s, "postgresql://") {
		u, err := url.Parse(s)
		if err != nil {
			return ""
		}
		q := u.Query()
		if m := q.Get("sslmode"); m != "" {
			return m
		}
		if q.Get("ssl") == "true" {
			return "require"
		}
		return ""
	}
	if m := keywordSSLMode.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return ""
}

// redactedTarget renders user@host:port[,host:port...]/database?sslmode=mode.
func redactedTarget(c Connection, sslmode string) string {
	p := c.pgx
	addrs := []string{hostPort(p.Host, p.Port)}
	seen := map[string]bool{addrs[0]: true}
	for _, fb := range p.Fallbacks {
		a := hostPort(fb.Host, fb.Port)
		if !seen[a] {
			seen[a] = true
			addrs = append(addrs, a)
		}
	}
	return fmt.Sprintf("%s@%s/%s?sslmode=%s", p.User, strings.Join(addrs, ","), p.Database, sslmode)
}

func hostPort(host string, port uint16) string {
	if isSocketPath(host) {
		return host + ":" + strconv.Itoa(int(port))
	}
	return net.JoinHostPort(host, strconv.Itoa(int(port)))
}

// isSocketPath mirrors pgx's rule: an absolute path names a Unix socket
// directory.
func isSocketPath(host string) bool {
	if strings.HasPrefix(host, "/") {
		return true
	}
	return len(host) >= 3 && host[0] >= 'A' && host[0] <= 'Z' && host[1] == ':' && host[2] == '\\'
}
