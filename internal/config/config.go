package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// Variable names recognised in this milestone.
const (
	EnvDatabaseURL      = "PGL_DATABASE_URL"
	EnvDatabases        = "PGL_DATABASES"
	EnvExcludeDatabases = "PGL_EXCLUDE_DATABASES"
	EnvServerName       = "PGL_SERVER_NAME"
	EnvConnectTimeout   = "PGL_CONNECT_TIMEOUT"
	EnvPGClientRoot     = "PGL_PG_CLIENT_ROOT"
	EnvLogLevel         = "PGL_LOG_LEVEL"
	EnvLogFormat        = "PGL_LOG_FORMAT"

	// FileSuffix turns a secret variable name into the name of the variable
	// that points at a file holding its value.
	FileSuffix = "_FILE"
)

// Defaults for optional variables.
const (
	DefaultDatabases      = "all"
	DefaultConnectTimeout = 30 * time.Second
	DefaultPGClientRoot   = "/usr/lib/postgresql"
	DefaultLogLevel       = "info"
	DefaultLogFormat      = LogFormatText
)

// Log formats accepted by PGL_LOG_FORMAT.
const (
	LogFormatText = "text"
	LogFormatJSON = "json"
)

// LookupFunc reports the value of an environment variable and whether it is
// set. os.LookupEnv satisfies it; tests inject a map-backed lookup instead.
type LookupFunc func(name string) (string, bool)

// DatabaseSelection is the parsed form of PGL_DATABASES.
type DatabaseSelection struct {
	// All is true when every eligible database is selected.
	All bool
	// Names lists the databases to select when All is false. Order follows
	// the variable, without duplicates.
	Names []string
}

// Config is the validated configuration. It is safe to print: the connection
// settings it holds only ever render in redacted form.
type Config struct {
	Connection       Connection
	ServerName       string
	Databases        DatabaseSelection
	ExcludeDatabases []string
	ConnectTimeout   time.Duration
	PGClientRoot     string
	LogLevel         slog.Level
	LogFormat        string
}

// Error is a configuration error. It lists every problem found in one load.
type Error struct {
	Problems []string
}

func (e *Error) Error() string {
	if len(e.Problems) == 1 {
		return "invalid configuration: " + e.Problems[0]
	}
	return "invalid configuration:\n  - " + strings.Join(e.Problems, "\n  - ")
}

// variable describes one recognised setting.
type variable struct {
	name        string
	def         string
	allowsFile  bool
	description string
}

// variables is the table that drives loading. Order is the order problems are
// reported in.
var variables = []variable{
	{name: EnvDatabaseURL, allowsFile: true, description: "PostgreSQL connection string"},
	{name: EnvDatabases, def: DefaultDatabases, description: "databases to select"},
	{name: EnvExcludeDatabases, description: "databases to exclude"},
	{name: EnvServerName, description: "server identifier"},
	{name: EnvConnectTimeout, def: DefaultConnectTimeout.String(), description: "connect timeout"},
	{name: EnvPGClientRoot, def: DefaultPGClientRoot, description: "client tool root"},
	{name: EnvLogLevel, def: DefaultLogLevel, description: "log level"},
	{name: EnvLogFormat, def: DefaultLogFormat, description: "log format"},
}

// loader accumulates problems while reading variables.
type loader struct {
	lookup   LookupFunc
	problems []string
}

func (l *loader) problem(format string, args ...any) {
	l.problems = append(l.problems, fmt.Sprintf(format, args...))
}

// get returns a variable's value, reading the _FILE variant when the table
// allows one. An empty value counts as unset.
func (l *loader) get(v variable) (string, bool) {
	value, ok := l.lookup(v.name)
	set := ok && value != ""
	if !v.allowsFile {
		if set {
			return value, true
		}
		return v.def, false
	}

	fileVar := v.name + FileSuffix
	filePath, fileOK := l.lookup(fileVar)
	fileSet := fileOK && filePath != ""
	switch {
	case set && fileSet:
		l.problem("only one of %s and %s may be set", v.name, fileVar)
		return "", false
	case fileSet:
		content, err := readSecretFile(filePath)
		if err != nil {
			l.problem("%s: cannot read file %s: %v", fileVar, filePath, describeFileError(err))
			return "", false
		}
		return content, true
	case set:
		return value, true
	default:
		return v.def, false
	}
}

func readSecretFile(name string) (string, error) {
	data, err := os.ReadFile(name) //nolint:gosec // the path is operator configuration by design
	if err != nil {
		return "", err
	}
	s := string(data)
	switch {
	case strings.HasSuffix(s, "\r\n"):
		s = strings.TrimSuffix(s, "\r\n")
	case strings.HasSuffix(s, "\n"):
		s = strings.TrimSuffix(s, "\n")
	}
	return s, nil
}

// describeFileError strips the path from an *os.PathError, since the caller
// already names it.
func describeFileError(err error) error {
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Err
	}
	return err
}

// Load reads and validates the configuration through lookup. On failure it
// returns an *Error listing every problem found; no connection is attempted.
func Load(lookup LookupFunc) (*Config, error) {
	l := &loader{lookup: lookup}
	values := make(map[string]string, len(variables))
	explicit := make(map[string]bool, len(variables))
	failed := make(map[string]bool, len(variables))
	for _, v := range variables {
		before := len(l.problems)
		values[v.name], explicit[v.name] = l.get(v)
		failed[v.name] = len(l.problems) > before
	}

	cfg := &Config{}

	// Connection settings and server name.
	conn, connOK := Connection{}, false
	if !failed[EnvDatabaseURL] {
		conn, connOK = parseConnection(l, values[EnvDatabaseURL], explicit[EnvDatabaseURL])
	}
	if connOK {
		cfg.Connection = conn
	}
	cfg.ServerName = resolveServerName(l, values[EnvServerName], explicit[EnvServerName], conn, connOK)

	// Database selection.
	cfg.Databases = parseSelection(l, values[EnvDatabases])
	cfg.ExcludeDatabases = ParseList(values[EnvExcludeDatabases])

	// Timeout.
	timeout, err := time.ParseDuration(strings.TrimSpace(values[EnvConnectTimeout]))
	switch {
	case err != nil:
		l.problem("%s: %q is not a duration (examples: 30s, 1m)", EnvConnectTimeout, values[EnvConnectTimeout])
	case timeout <= 0:
		l.problem("%s: must be greater than zero", EnvConnectTimeout)
	default:
		cfg.ConnectTimeout = timeout
	}

	// Client root.
	root := strings.TrimSpace(values[EnvPGClientRoot])
	if !isAbsolute(root) {
		l.problem("%s: %q must be an absolute directory path", EnvPGClientRoot, values[EnvPGClientRoot])
	} else {
		cfg.PGClientRoot = root
	}

	// Logging.
	if level, ok := parseLogLevel(values[EnvLogLevel]); ok {
		cfg.LogLevel = level
	} else {
		l.problem("%s: %q is not one of debug, info, warn, error", EnvLogLevel, values[EnvLogLevel])
	}
	switch format := strings.ToLower(strings.TrimSpace(values[EnvLogFormat])); format {
	case LogFormatText, LogFormatJSON:
		cfg.LogFormat = format
	default:
		l.problem("%s: %q is not one of text, json", EnvLogFormat, values[EnvLogFormat])
	}

	if len(l.problems) > 0 {
		return nil, &Error{Problems: l.problems}
	}
	return cfg, nil
}

// ParseList splits a comma-separated list, trimming whitespace, dropping empty
// entries and duplicates while keeping first-seen order.
func ParseList(s string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, part := range strings.Split(s, ",") {
		name := strings.TrimSpace(part)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

func parseSelection(l *loader, value string) DatabaseSelection {
	if strings.EqualFold(strings.TrimSpace(value), "all") {
		return DatabaseSelection{All: true}
	}
	names := ParseList(value)
	if len(names) == 0 {
		l.problem("%s: must be \"all\" or a comma-separated list of database names", EnvDatabases)
	}
	return DatabaseSelection{Names: names}
}

// parseLogLevel converts a PGL_LOG_LEVEL value to an slog level.
func parseLogLevel(s string) (slog.Level, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug, true
	case "info":
		return slog.LevelInfo, true
	case "warn":
		return slog.LevelWarn, true
	case "error":
		return slog.LevelError, true
	}
	return 0, false
}

// isAbsolute accepts both host-native absolute paths and slash-rooted paths,
// so the Linux default is valid when the binary is built for another OS.
func isAbsolute(p string) bool {
	return p != "" && (filepath.IsAbs(p) || path.IsAbs(filepath.ToSlash(p)))
}

// String renders the configuration without secrets.
func (c Config) String() string {
	mode := "all"
	if !c.Databases.All {
		mode = strings.Join(c.Databases.Names, ",")
	}
	return fmt.Sprintf("server=%s connection=%s databases=%s exclude=%s connect_timeout=%s client_root=%s log_level=%s log_format=%s",
		c.ServerName, c.Connection.Redacted(), mode, strings.Join(c.ExcludeDatabases, ","),
		c.ConnectTimeout, c.PGClientRoot, c.LogLevel, c.LogFormat)
}

// GoString keeps %#v from printing the connection internals.
func (c Config) GoString() string { return "config.Config{" + c.String() + "}" }

// LogValue renders the configuration for slog without secrets.
func (c Config) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("server", c.ServerName),
		slog.String("connection", c.Connection.Redacted()),
		slog.Bool("all_databases", c.Databases.All),
		slog.Any("databases", c.Databases.Names),
		slog.Any("exclude_databases", c.ExcludeDatabases),
		slog.Duration("connect_timeout", c.ConnectTimeout),
		slog.String("client_root", c.PGClientRoot),
		slog.String("log_level", c.LogLevel.String()),
		slog.String("log_format", c.LogFormat),
	)
}
