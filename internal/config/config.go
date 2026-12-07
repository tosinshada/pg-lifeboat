package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/tosinshada/pg-lifeboat/internal/cron"
)

// Recognised variable names.
const (
	EnvDatabaseURL      = "PGL_DATABASE_URL"
	EnvDatabases        = "PGL_DATABASES"
	EnvExcludeDatabases = "PGL_EXCLUDE_DATABASES"
	EnvServerName       = "PGL_SERVER_NAME"
	EnvConnectTimeout   = "PGL_CONNECT_TIMEOUT"
	EnvPGClientRoot     = "PGL_PG_CLIENT_ROOT"
	EnvLogLevel         = "PGL_LOG_LEVEL"
	EnvLogFormat        = "PGL_LOG_FORMAT"
	EnvS3Bucket         = "PGL_S3_BUCKET"
	EnvS3Prefix         = "PGL_S3_PREFIX"
	EnvS3Endpoint       = "PGL_S3_ENDPOINT"
	EnvS3Region         = "PGL_S3_REGION"
	EnvS3ForcePathStyle = "PGL_S3_FORCE_PATH_STYLE"
	EnvCompressionLevel = "PGL_COMPRESSION_LEVEL"
	EnvRestoreTargetURL = "PGL_RESTORE_TARGET_URL"
	EnvSchedule         = "PGL_SCHEDULE"
	EnvRetentionCount   = "PGL_RETENTION_COUNT"
	EnvRetentionDays    = "PGL_RETENTION_DAYS"
	EnvRetentionDaily   = "PGL_RETENTION_DAILY"
	EnvRetentionWeekly  = "PGL_RETENTION_WEEKLY"
	EnvRetentionMonthly = "PGL_RETENTION_MONTHLY"
	EnvHeartbeatURL     = "PGL_HEARTBEAT_URL"

	EnvEncryptionRecipients = "PGL_ENCRYPTION_RECIPIENTS"
	EnvEncryptionIdentity   = "PGL_ENCRYPTION_IDENTITY"

	// EnvTZ is the standard variable naming the schedule's time zone.
	EnvTZ = "TZ"

	// FlagTargetURL is the restore flag that overrides PGL_RESTORE_TARGET_URL.
	FlagTargetURL = "--target-url"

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
	DefaultS3Region       = "us-east-1"
	DefaultCompression    = 3
	MinCompression        = 1
	MaxCompression        = 19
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

// Storage holds the bucket settings. Credentials are not part of it: they
// come from the standard AWS sources.
type Storage struct {
	// Bucket is empty when storage is not configured.
	Bucket string
	// Prefix has no leading or trailing '/'.
	Prefix   string
	Endpoint string
	Region   string
	// ForcePathStyle puts the bucket name in the path.
	ForcePathStyle bool
}

// Configured reports whether a bucket is set.
func (s Storage) Configured() bool { return s.Bucket != "" }

// Config is the validated configuration. It is safe to print: the connection
// settings it holds only ever render in redacted form.
type Config struct {
	// Connection is the source server; IsSet is false when the command did
	// not need it and none was configured.
	Connection Connection
	// RestoreTarget is the server to restore onto; IsSet is false when none
	// was given.
	RestoreTarget    Connection
	ServerName       string
	Databases        DatabaseSelection
	ExcludeDatabases []string
	ConnectTimeout   time.Duration
	PGClientRoot     string
	LogLevel         slog.Level
	LogFormat        string
	Storage          Storage
	CompressionLevel int
	// Schedule is nil when PGL_SCHEDULE is not set.
	Schedule   *cron.Schedule
	Retention  Retention
	Heartbeat  SecretURL
	Encryption Encryption
	// IdentityGiven is true when PGL_ENCRYPTION_IDENTITY or its _FILE
	// variant is set, even if it failed to parse.
	IdentityGiven bool
}

// Requirement says whether a command needs a group of settings.
type Requirement int

// Requirement levels.
const (
	// Unused settings are not read or validated.
	Unused Requirement = iota
	// Optional settings are validated when present.
	Optional
	// Required settings must be present.
	Required
)

// Profile states what one command requires.
type Profile struct {
	// Source is the source connection requirement.
	Source Requirement
	// SourceOptionalWithTarget relaxes Source to Optional when a restore
	// target is configured.
	SourceOptionalWithTarget bool
	// Storage is the requirement for PGL_S3_BUCKET.
	Storage Requirement
	// ReadTarget reads the restore target (PGL_RESTORE_TARGET_URL or
	// TargetURL).
	ReadTarget bool
	// TargetURL is the --target-url flag value; when not empty it overrides
	// PGL_RESTORE_TARGET_URL.
	TargetURL string
	// Schedule is the requirement for PGL_SCHEDULE.
	Schedule Requirement
	// Retention is the requirement for at least one PGL_RETENTION_* rule.
	Retention Requirement
}

// Profiles of the commands.
var (
	ProfileCheck  = Profile{Source: Required, Storage: Optional}
	ProfileBackup = Profile{Source: Required, Storage: Required}
	ProfileList   = Profile{Source: Optional, Storage: Required}
	// ProfileSchedule is the schedule command's profile.
	ProfileSchedule = Profile{Source: Required, Storage: Required, Schedule: Required}
	// ProfilePrune is the prune command's profile.
	ProfilePrune = Profile{Source: Optional, Storage: Required, Retention: Required}
)

// ProfileRestore returns the restore profile with the --target-url value.
func ProfileRestore(targetURL string) Profile {
	return Profile{
		Source: Required, SourceOptionalWithTarget: true,
		Storage: Required, ReadTarget: true, TargetURL: targetURL,
	}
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
	{name: EnvS3Bucket, description: "bucket"},
	{name: EnvS3Prefix, description: "key prefix"},
	{name: EnvS3Endpoint, description: "S3 endpoint"},
	{name: EnvS3Region, def: DefaultS3Region, description: "S3 region"},
	{name: EnvS3ForcePathStyle, def: "false", description: "path-style addressing"},
	{name: EnvCompressionLevel, def: strconv.Itoa(DefaultCompression), description: "compression level"},
	{name: EnvRestoreTargetURL, allowsFile: true, description: "restore target connection string"},
	{name: EnvSchedule, description: "backup schedule"},
	{name: EnvRetentionCount, description: "retention: newest complete sets"},
	{name: EnvRetentionDays, description: "retention: days"},
	{name: EnvRetentionDaily, description: "retention: daily sets"},
	{name: EnvRetentionWeekly, description: "retention: weekly sets"},
	{name: EnvRetentionMonthly, description: "retention: monthly sets"},
	{name: EnvHeartbeatURL, allowsFile: true, description: "heartbeat URL"},
	{name: EnvEncryptionRecipients, description: "encryption recipients"},
	{name: EnvEncryptionIdentity, allowsFile: true, description: "encryption identity"},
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

// Load reads and validates the configuration through lookup, requiring the
// settings profile names. On failure it returns an *Error listing every
// problem found; no connection is attempted.
func Load(lookup LookupFunc, profile Profile) (*Config, error) {
	l := &loader{lookup: lookup}
	values := make(map[string]string, len(variables))
	explicit := make(map[string]bool, len(variables))
	failed := make(map[string]bool, len(variables))
	for _, v := range variables {
		if v.name == EnvRestoreTargetURL && (!profile.ReadTarget || profile.TargetURL != "") {
			continue
		}
		before := len(l.problems)
		values[v.name], explicit[v.name] = l.get(v)
		failed[v.name] = len(l.problems) > before
	}

	cfg := &Config{}

	// Restore target, read first because it relaxes the source requirement.
	targetGiven := false
	if profile.ReadTarget {
		src := connSource{name: EnvRestoreTargetURL}
		targetString, targetExplicit := values[EnvRestoreTargetURL], explicit[EnvRestoreTargetURL]
		if profile.TargetURL != "" {
			src.name, targetString, targetExplicit = FlagTargetURL, profile.TargetURL, true
		}
		targetGiven = targetExplicit || failed[EnvRestoreTargetURL]
		if targetExplicit {
			if conn, ok := parseConnection(l, src, targetString, true); ok {
				cfg.RestoreTarget = conn
			}
		}
	}

	// Source connection and server name.
	source := profile.Source
	if profile.SourceOptionalWithTarget && targetGiven && source == Required {
		source = Optional
	}
	conn, connOK := Connection{}, false
	sourceGiven := explicit[EnvDatabaseURL] || failed[EnvDatabaseURL] || hasEnvConnection(lookup)
	switch {
	case source == Unused:
	case failed[EnvDatabaseURL]:
	case sourceGiven:
		conn, connOK = parseConnection(l, connSource{name: EnvDatabaseURL, envFallback: true},
			values[EnvDatabaseURL], explicit[EnvDatabaseURL])
	case source == Required:
		l.problem("%s is required (or set PGHOST and the related PG* variables)", EnvDatabaseURL)
	}
	if connOK {
		cfg.Connection = conn
	}
	// Without a configured source the name cannot be derived; when the source
	// is required, its own problem already says what is missing.
	nameRequired := !sourceGiven && source != Required
	cfg.ServerName = resolveServerName(l, values[EnvServerName], explicit[EnvServerName], conn, connOK, nameRequired)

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

	// Storage and compression.
	if profile.Storage != Unused {
		cfg.Storage = parseStorage(l, values, profile.Storage)
		cfg.CompressionLevel = parseCompression(l, values[EnvCompressionLevel])

		// Backup settings: validated whenever set, required only where the
		// profile says so.
		cfg.Schedule = parseSchedule(l, values[EnvSchedule], explicit[EnvSchedule], profile.Schedule)
		cfg.Retention = parseRetention(l, values, explicit, profile.Retention)
		cfg.Heartbeat = parseHeartbeat(l, values[EnvHeartbeatURL], explicit[EnvHeartbeatURL])
		cfg.Encryption.Recipients = parseRecipients(l, values[EnvEncryptionRecipients])
		cfg.IdentityGiven = explicit[EnvEncryptionIdentity] || failed[EnvEncryptionIdentity]
		cfg.Encryption.Identities = parseIdentities(l, values[EnvEncryptionIdentity], explicit[EnvEncryptionIdentity])
	}

	if len(l.problems) > 0 {
		return nil, &Error{Problems: l.problems}
	}
	return cfg, nil
}

// parseStorage validates the PGL_S3_* settings.
func parseStorage(l *loader, values map[string]string, req Requirement) Storage {
	st := Storage{
		Bucket: strings.TrimSpace(values[EnvS3Bucket]),
		Prefix: strings.Trim(strings.TrimSpace(values[EnvS3Prefix]), "/"),
		Region: strings.TrimSpace(values[EnvS3Region]),
	}
	if st.Bucket == "" && req == Required {
		l.problem("%s is required", EnvS3Bucket)
	}
	if st.Region == "" {
		st.Region = DefaultS3Region
	}
	if ep := strings.TrimSpace(values[EnvS3Endpoint]); ep != "" {
		if validEndpoint(ep) {
			st.Endpoint = ep
		} else {
			// The value is not echoed: it may hold credentials.
			l.problem("%s: must be an http or https URL with a host and no credentials, query or fragment (example: https://s3.example.com:9000)", EnvS3Endpoint)
		}
	}
	switch strings.ToLower(strings.TrimSpace(values[EnvS3ForcePathStyle])) {
	case "true":
		st.ForcePathStyle = true
	case "false":
	default:
		l.problem("%s: %q is not one of true, false", EnvS3ForcePathStyle, values[EnvS3ForcePathStyle])
	}
	return st
}

func validEndpoint(s string) bool {
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	return (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.Hostname() != "" &&
		u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && u.Opaque == ""
}

func parseCompression(l *loader, value string) int {
	n, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || n < MinCompression || n > MaxCompression {
		l.problem("%s: %q must be an integer from %d to %d", EnvCompressionLevel, value, MinCompression, MaxCompression)
		return 0
	}
	return n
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
	return fmt.Sprintf("server=%s connection=%s restore_target=%s databases=%s exclude=%s connect_timeout=%s client_root=%s log_level=%s log_format=%s"+
		" s3_bucket=%s s3_prefix=%s s3_endpoint=%s s3_region=%s s3_force_path_style=%t compression_level=%d"+
		" schedule=%q retention=%q heartbeat=%s encryption=%s",
		c.ServerName, c.Connection.Redacted(), c.RestoreTarget.Redacted(), mode, strings.Join(c.ExcludeDatabases, ","),
		c.ConnectTimeout, c.PGClientRoot, c.LogLevel, c.LogFormat,
		c.Storage.Bucket, c.Storage.Prefix, c.Storage.Endpoint, c.Storage.Region, c.Storage.ForcePathStyle, c.CompressionLevel,
		c.scheduleString(), c.Retention, c.Heartbeat, c.Encryption)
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
		slog.String("restore_target", c.RestoreTarget.Redacted()),
		slog.String("s3_bucket", c.Storage.Bucket),
		slog.String("s3_prefix", c.Storage.Prefix),
		slog.String("s3_endpoint", c.Storage.Endpoint),
		slog.String("s3_region", c.Storage.Region),
		slog.Bool("s3_force_path_style", c.Storage.ForcePathStyle),
		slog.Int("compression_level", c.CompressionLevel),
		slog.String("schedule", c.scheduleString()),
		slog.String("retention", c.Retention.String()),
		slog.String("heartbeat", c.Heartbeat.String()),
		slog.Any("encryption", c.Encryption.LogValue()),
	)
}

// scheduleString renders the schedule and its time zone, or "".
func (c Config) scheduleString() string {
	if c.Schedule == nil {
		return ""
	}
	return c.Schedule.String() + " (" + c.Schedule.Location().String() + ")"
}
