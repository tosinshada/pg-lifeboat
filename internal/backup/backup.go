// Package backup runs one backup: it discovers the server's databases,
// stores the roles file and one dump per selected database, and writes the
// manifest last.
package backup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"time"

	"github.com/tosinshada/pg-lifeboat/internal/config"
	"github.com/tosinshada/pg-lifeboat/internal/manifest"
	"github.com/tosinshada/pg-lifeboat/internal/pgclient"
	"github.com/tosinshada/pg-lifeboat/internal/pgserver"
	"github.com/tosinshada/pg-lifeboat/internal/pgtool"
	"github.com/tosinshada/pg-lifeboat/internal/selection"
	"github.com/tosinshada/pg-lifeboat/internal/storage"
	"github.com/tosinshada/pg-lifeboat/internal/stream"
)

// Session is what a backup needs from a connection to the server.
type Session interface {
	Version(ctx context.Context) (pgserver.Version, error)
	Databases(ctx context.Context) ([]pgserver.Database, error)
	RolePasswordsReadable(ctx context.Context) (bool, error)
	Close(ctx context.Context) error
}

// ConnectFunc opens a session.
type ConnectFunc func(ctx context.Context, conn config.Connection, timeout time.Duration) (Session, error)

// Deps are the backup's collaborators.
type Deps struct {
	Connect ConnectFunc
	Store   storage.Store
	// Run runs client tools; nil uses pgtool.Run.
	Run RunFunc
	// Now returns the current time; nil uses time.Now.
	Now    func() time.Time
	Logger *slog.Logger
	// Version is the pg-lifeboat version recorded in the manifest.
	Version string
	// Stage is the encryption seam; nil uses stream.Identity.
	Stage stream.Stage
	// Encryption is recorded in the manifest; it must describe Stage.
	Encryption manifest.Encryption
}

// Result is what a run that reached the manifest produced.
type Result struct {
	Manifest *manifest.Manifest
	// Location is s3://bucket/<set path>.
	Location string
}

// ManifestError reports a manifest that could not be written.
type ManifestError struct {
	Key string
	Err error
}

func (e *ManifestError) Error() string {
	return fmt.Sprintf("writing the manifest %s: %v", e.Key, e.Err)
}

func (e *ManifestError) Unwrap() error { return e.Err }

// closeTimeout bounds closing the discovery connection.
const closeTimeout = 5 * time.Second

// Run performs one backup. Failures before the set identifier is fixed
// return an error with nothing written. Otherwise the manifest is written
// and returned, unless the run is interrupted (no manifest, an error
// wrapping pgtool.ErrInterrupted) or the manifest write fails (a
// *ManifestError).
func Run(ctx context.Context, cfg *config.Config, deps Deps) (*Result, error) {
	if deps.Run == nil {
		deps.Run = pgtool.Run
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Stage == nil {
		deps.Stage = stream.Identity{}
	}
	logger := deps.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}

	// Discovery: everything that can refuse the run happens here, before
	// anything is written.
	logger.Info("connecting", "server", cfg.ServerName, "target", cfg.Connection, "timeout", cfg.ConnectTimeout)
	sess, err := deps.Connect(ctx, cfg.Connection, cfg.ConnectTimeout)
	if err != nil {
		return nil, err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
		defer cancel()
		_ = sess.Close(closeCtx)
	}()
	version, err := sess.Version(ctx)
	if err != nil {
		return nil, err
	}
	tools, err := pgclient.Locate(cfg.PGClientRoot, version.Major)
	if err != nil {
		return nil, err
	}
	listing, err := sess.Databases(ctx)
	if err != nil {
		return nil, err
	}
	selected, err := selection.Select(listing, selection.Rules{
		All: cfg.Databases.All, Names: cfg.Databases.Names, Exclude: cfg.ExcludeDatabases,
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(selected, func(i, j int) bool { return selected[i].Name < selected[j].Name })
	passwords, err := sess.RolePasswordsReadable(ctx)
	if err != nil {
		return nil, err
	}
	toolVersion, err := ToolVersion(ctx, deps.Run, tools.PgDump)
	if err != nil {
		return nil, err
	}

	b := &run{cfg: cfg, deps: deps, logger: logger, tools: tools}
	start := deps.Now().UTC().Truncate(time.Second)
	setID := storage.SetID(start)
	b.layout = storage.Layout{Prefix: cfg.Storage.Prefix, Server: cfg.ServerName}
	location := "s3://" + deps.Store.Bucket() + "/" + b.layout.SetPath(setID)
	logger.Info("backup started", "set", setID, "location", location, "server_version", version.Full,
		"databases", len(selected), "client_tools", tools.Dir, "encryption", deps.Encryption.Describe())

	m := &manifest.Manifest{
		FormatVersion: manifest.FormatVersion,
		SetID:         setID,
		StartedAt:     start,
		Server:        manifest.Server{Name: cfg.ServerName, Version: version.Full, VersionNum: version.Num},
		Tool:          manifest.Tool{Version: deps.Version, PgDumpVersion: toolVersion},
		Compression:   manifest.Compression,
		Encryption:    deps.Encryption,
	}

	m.Globals, err = b.dumpGlobals(ctx, setID, passwords)
	if err != nil {
		return nil, err
	}
	for _, db := range selected {
		entry, err := b.dumpDatabase(ctx, setID, db)
		if err != nil {
			return nil, err
		}
		m.Databases = append(m.Databases, entry)
	}

	m.FinishedAt = deps.Now().UTC()
	m.Status = manifest.SetStatus(m.Globals.Stored(), m.Databases)
	data, err := manifest.Encode(m)
	if err != nil {
		return nil, err
	}
	key := b.layout.Key(setID, storage.ManifestName)
	if err := deps.Store.Put(ctx, key, data); err != nil {
		return nil, &ManifestError{Key: "s3://" + deps.Store.Bucket() + "/" + key, Err: err}
	}
	logger.Info("backup finished", "set", setID, "status", m.Status,
		"stored", m.StoredCount(), "selected", len(m.Databases), "bytes", m.TotalBytes())
	return &Result{Manifest: m, Location: location}, nil
}

// run holds the state of one backup run.
type run struct {
	cfg    *config.Config
	deps   Deps
	logger *slog.Logger
	tools  pgclient.Tools
	layout storage.Layout
}

func (b *run) command(path string, args ...string) pgtool.Command {
	return pgtool.Command{
		Path:      path,
		Args:      args,
		SecretEnv: b.cfg.Connection.ToolSecretEnv(),
		Password:  b.cfg.Connection.Password(),
		Logger:    b.logger,
	}
}

// GlobalsArgs returns the pg_dumpall arguments for the roles file.
func GlobalsArgs(conn config.Connection, passwords bool) []string {
	args := []string{"--globals-only"}
	if !passwords {
		args = append(args, "--no-role-passwords")
	}
	return append(args, "--no-password", "--dbname="+conn.ToolConnInfo(""), "--database="+conn.Database())
}

// DumpArgs returns the pg_dump arguments for database name.
func DumpArgs(conn config.Connection, name string) []string {
	return []string{"--format=custom", "--compress=0", "--no-password", "--dbname=" + conn.ToolConnInfo(name)}
}

// dumpGlobals stores the roles file. Its failure is recorded, not returned,
// unless the run was interrupted.
func (b *run) dumpGlobals(ctx context.Context, setID string, passwords bool) (manifest.Globals, error) {
	if !passwords {
		b.logger.Warn("the connecting role cannot read role passwords; the roles file is stored without them, " +
			"and roles restored from it will have no password")
	}
	b.logger.Info("dumping roles and tablespaces")
	cmd := b.command(b.tools.PgDumpall, GlobalsArgs(b.cfg.Connection, passwords)...)
	stored, err := dumpObject(ctx, b.deps.Store, b.deps.Run, b.layout.Key(setID, storage.GlobalsName),
		b.cfg.CompressionLevel, b.deps.Stage, cmd)
	if err != nil {
		if interrupted(err) {
			return manifest.Globals{}, err
		}
		b.logger.Error("roles and tablespaces not stored", "error", err.Error())
		return manifest.Globals{Status: manifest.EntryFailed, Error: err.Error()}, nil
	}
	b.logger.Info("roles and tablespaces stored", "bytes", stored.Bytes, "role_passwords", passwords)
	return manifest.Globals{
		Status: manifest.EntryOK, Key: storage.GlobalsName, Bytes: stored.Bytes, SHA256: stored.SHA256,
		RolePasswords: &passwords,
	}, nil
}

// dumpDatabase stores one database's dump. Its failure is recorded, not
// returned, unless the run was interrupted.
func (b *run) dumpDatabase(ctx context.Context, setID string, db pgserver.Database) (manifest.Database, error) {
	entry := manifest.Database{
		Name: db.Name, Owner: db.Owner, Encoding: db.Encoding, Collate: db.Collate, CType: db.CType,
		LocaleProvider: db.LocaleProvider, Locale: db.Locale, ICURules: db.ICURules,
	}
	rel := storage.DatabaseKey(db.Name)
	b.logger.Info("dumping database", "database", db.Name)
	cmd := b.command(b.tools.PgDump, DumpArgs(b.cfg.Connection, db.Name)...)
	stored, err := dumpObject(ctx, b.deps.Store, b.deps.Run, b.layout.Key(setID, rel), b.cfg.CompressionLevel, b.deps.Stage, cmd)
	if err != nil {
		if interrupted(err) {
			b.logger.Error("database not finished: interrupted", "database", db.Name)
			return entry, err
		}
		b.logger.Error("database failed", "database", db.Name, "error", err.Error())
		entry.Status = manifest.EntryFailed
		entry.Error = err.Error()
		return entry, nil
	}
	entry.Status = manifest.EntryOK
	entry.Key = rel
	entry.Bytes = stored.Bytes
	entry.SHA256 = stored.SHA256
	entry.DurationSeconds = stored.Duration.Round(time.Millisecond).Seconds()
	b.logger.Info("database stored", "database", db.Name, "bytes", stored.Bytes, "duration", stored.Duration.Round(time.Millisecond))
	return entry, nil
}

var toolVersionRe = regexp.MustCompile(`\(PostgreSQL\)\s+(\S+)`)

// ToolVersion runs "<tool> --version" and returns the version it reports,
// for example "17.12".
func ToolVersion(ctx context.Context, run RunFunc, path string) (string, error) {
	var out bytes.Buffer
	if err := run(ctx, pgtool.Command{Path: path, Args: []string{"--version"}, Stdout: &out}); err != nil {
		return "", fmt.Errorf("reading the client tool version: %w", err)
	}
	m := toolVersionRe.FindStringSubmatch(out.String())
	if m == nil {
		return "", errors.New("reading the client tool version: unexpected output " + fmt.Sprintf("%q", out.String()))
	}
	return m[1], nil
}
