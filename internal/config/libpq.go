package config

import (
	"errors"
	"net/url"
	"sort"
	"strings"
)

// keywords is a normalised set of libpq connection keywords. It is
// unexported, has no formatting methods and is only ever rendered through
// ToolConnInfo, which leaves the secrets out.
type keywords map[string]string

// secretKeywords are never rendered into a tool's arguments; they travel in
// the environment instead.
var secretKeywords = map[string]string{
	"password":    "PGPASSWORD",
	"sslpassword": "PGSSLPASSWORD",
}

var errBadConnString = errors.New("cannot be parsed as a PostgreSQL connection string")

func isURLForm(s string) bool {
	return strings.HasPrefix(s, "postgres://") || strings.HasPrefix(s, "postgresql://")
}

// parseKeywords converts a connection string in URL or keyword/value form to
// a keyword set, following libpq's rules.
func parseKeywords(s string) (keywords, error) {
	if isURLForm(s) {
		return urlKeywords(s)
	}
	return tokenizeKeywords(s)
}

// urlKeywords converts a postgres:// URL. Hosts and ports become
// comma-separated lists, as libpq expects for several hosts. The authority
// is split by hand because net/url rejects multi-host lists that contain
// IPv6 addresses.
func urlKeywords(s string) (keywords, error) {
	rest := s[strings.Index(s, "://")+3:]
	authority, tail := rest, ""
	if i := strings.IndexAny(rest, "/?"); i >= 0 {
		authority, tail = rest[:i], rest[i:]
	}
	kw := keywords{}
	if at := strings.LastIndex(authority, "@"); at >= 0 {
		userinfo := authority[:at]
		authority = authority[at+1:]
		name, pw, hasPW := strings.Cut(userinfo, ":")
		u, err := url.PathUnescape(name)
		if err != nil {
			return nil, errBadConnString
		}
		if u != "" {
			kw["user"] = u
		}
		if hasPW {
			p, err := url.PathUnescape(pw)
			if err != nil {
				return nil, errBadConnString
			}
			kw["password"] = p
		}
	}
	if authority != "" {
		var hosts, ports []string
		anyPort := false
		for _, hp := range strings.Split(authority, ",") {
			host, port := splitHostPort(hp)
			h, err := url.PathUnescape(host)
			if err != nil {
				return nil, errBadConnString
			}
			hosts = append(hosts, h)
			ports = append(ports, port)
			if port != "" {
				anyPort = true
			}
		}
		kw["host"] = strings.Join(hosts, ",")
		if anyPort {
			kw["port"] = strings.Join(ports, ",")
		}
	}
	path, rawQuery, _ := strings.Cut(tail, "?")
	if db := strings.TrimPrefix(path, "/"); db != "" {
		d, err := url.PathUnescape(db)
		if err != nil {
			return nil, errBadConnString
		}
		kw["dbname"] = d
	}
	// Query parameters are percent-decoded as libpq does it: '+' stays '+'.
	for _, pair := range strings.Split(rawQuery, "&") {
		if pair == "" {
			continue
		}
		k, v, ok := strings.Cut(pair, "=")
		if !ok {
			return nil, errBadConnString
		}
		key, err1 := url.PathUnescape(k)
		val, err2 := url.PathUnescape(v)
		if err1 != nil || err2 != nil {
			return nil, errBadConnString
		}
		kw[key] = val
	}
	return kw, nil
}

// splitHostPort splits "host:port", "[v6]:port", "host" or "[v6]".
func splitHostPort(hp string) (host, port string) {
	if strings.HasPrefix(hp, "[") {
		end := strings.Index(hp, "]")
		if end < 0 {
			return hp, ""
		}
		host = hp[1:end]
		rest := hp[end+1:]
		return host, strings.TrimPrefix(rest, ":")
	}
	if i := strings.LastIndex(hp, ":"); i >= 0 {
		return hp[:i], hp[i+1:]
	}
	return hp, ""
}

// tokenizeKeywords parses keyword/value form: keyword = value pairs separated
// by whitespace, values optionally single-quoted, with backslash escaping
// the next character.
func tokenizeKeywords(s string) (keywords, error) {
	kw := keywords{}
	i := 0
	skipSpace := func() {
		for i < len(s) && isSpace(s[i]) {
			i++
		}
	}
	for {
		skipSpace()
		if i >= len(s) {
			return kw, nil
		}
		start := i
		for i < len(s) && s[i] != '=' && !isSpace(s[i]) {
			i++
		}
		key := s[start:i]
		skipSpace()
		if key == "" || i >= len(s) || s[i] != '=' {
			return nil, errBadConnString
		}
		i++
		skipSpace()
		var b strings.Builder
		if i < len(s) && s[i] == '\'' {
			i++
			closed := false
			for i < len(s) {
				c := s[i]
				if c == '\\' && i+1 < len(s) {
					b.WriteByte(s[i+1])
					i += 2
					continue
				}
				if c == '\'' {
					i++
					closed = true
					break
				}
				b.WriteByte(c)
				i++
			}
			if !closed {
				return nil, errBadConnString
			}
		} else {
			for i < len(s) && !isSpace(s[i]) {
				c := s[i]
				if c == '\\' && i+1 < len(s) {
					b.WriteByte(s[i+1])
					i += 2
					continue
				}
				b.WriteByte(c)
				i++
			}
		}
		kw[key] = b.String()
	}
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v'
}

// quoteConnValue quotes a value for a keyword/value connection string.
func quoteConnValue(v string) string {
	v = strings.ReplaceAll(v, `\`, `\\`)
	v = strings.ReplaceAll(v, `'`, `\'`)
	return "'" + v + "'"
}

// render returns the keyword/value form of kw without the secret keywords,
// with dbname replaced when dbname is not empty. Keywords are sorted so the
// result is deterministic.
func (kw keywords) render(dbname string) string {
	names := make([]string, 0, len(kw)+1)
	for k := range kw {
		if _, secret := secretKeywords[k]; secret || k == "dbname" {
			continue
		}
		names = append(names, k)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names)+1)
	if dbname == "" {
		dbname = kw["dbname"]
	}
	if dbname != "" {
		parts = append(parts, "dbname="+quoteConnValue(dbname))
	}
	for _, k := range names {
		parts = append(parts, k+"="+quoteConnValue(kw[k]))
	}
	return strings.Join(parts, " ")
}

// ToolConnInfo returns the connection string to pass to a client tool as
// --dbname: every libpq keyword except the password and SSL key password,
// connecting to database dbname (or the configured database when empty).
// It contains no secrets.
func (c Connection) ToolConnInfo(dbname string) string {
	return c.kw.render(dbname)
}

// ToolSecretEnv returns the environment entries ("NAME=value") that carry
// the connection's secrets to a client tool.
func (c Connection) ToolSecretEnv() []string {
	var env []string
	if pw := c.Password(); pw != "" {
		env = append(env, "PGPASSWORD="+pw)
	}
	if v := c.kw["sslpassword"]; v != "" {
		env = append(env, "PGSSLPASSWORD="+v)
	}
	return env
}

// Database returns the database the connection opens, defaulting to the
// user name as libpq does.
func (c Connection) Database() string {
	if c.pgx == nil {
		return ""
	}
	if c.pgx.Database != "" {
		return c.pgx.Database
	}
	return c.pgx.User
}

// IsSet reports whether connection settings are present.
func (c Connection) IsSet() bool { return c.pgx != nil }
