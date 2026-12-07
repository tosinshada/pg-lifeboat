package restore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/tosinshada/pg-lifeboat/internal/config"
	"github.com/tosinshada/pg-lifeboat/internal/manifest"
	"github.com/tosinshada/pg-lifeboat/internal/pgclient"
	"github.com/tosinshada/pg-lifeboat/internal/pgserver"
	"github.com/tosinshada/pg-lifeboat/internal/pgtool"
	"github.com/tosinshada/pg-lifeboat/internal/storage"
	"github.com/tosinshada/pg-lifeboat/internal/stream"
)

// Session is what restore needs from a connection to the target server.
type Session interface {
	Version(ctx context.Context) (pgserver.Version, error)
	Databases(ctx context.Context) ([]pgserver.Database, error)
	RoleNames(ctx context.Context) ([]string, error)
	CurrentDatabase(ctx context.Context) (string, error)
	CreateDatabase(ctx context.Context, spec pgserver.DatabaseSpec, noOwner bool) error
	DropDatabase(ctx context.Context, name string) error
	Close(ctx context.Context) error
}

// DatabaseSession is a short-lived connection to one target database.
type DatabaseSession interface {
	IsEmpty(ctx context.Context) (bool, error)
	Close(ctx context.Context) error
}

// Connector opens connections to the target server.
type Connector interface {
	Connect(ctx context.Context, conn config.Connection, timeout time.Duration) (Session, error)
	ConnectDatabase(ctx context.Context, conn config.Connection, db string, timeout time.Duration) (DatabaseSession, error)
}

// ServerConnector is the Connector backed by pgserver.
type ServerConnector struct{}

// Connect opens the main target connection.
func (ServerConnector) Connect(ctx context.Context, conn config.Connection, timeout time.Duration) (Session, error) {
	s, err := pgserver.Connect(ctx, conn, timeout)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// ConnectDatabase opens a connection to database db.
func (ServerConnector) ConnectDatabase(ctx context.Context, conn config.Connection, db string, timeout time.Duration) (DatabaseSession, error) {
	s, err := pgserver.ConnectDatabase(ctx, conn, db, timeout)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// Deps are restore's collaborators.
type Deps struct {
	Connector Connector
	Store     storage.Store
	Run       RunFunc
	Logger    *slog.Logger
	// Stage is the stage seam; nil means stream.Identity.
	Stage stream.Stage
}

// Request is what to restore.
type Request struct {
	// Set is a set identifier, or empty or "latest" for the latest complete
	// set.
	Set     string
	Options Options
}

// Result statuses of one database.
const (
	DBRestored    = "restored"
	DBFailed      = "failed"
	DBInterrupted = "not finished"
	DBNotStarted  = "not started"
)

// DatabaseResult is the outcome for one database.
type DatabaseResult struct {
	Item     Item
	Status   string
	Error    string
	Duration time.Duration
}

// Result is the outcome of a restore that started.
type Result struct {
	Plan *Plan
	// Target is the target connection, redacted.
	Target    string
	Roles     RolesOutcome
	Databases []DatabaseResult
	// Interrupted is set when the restore was cancelled.
	Interrupted bool
}

// Restored counts the restored databases.
func (r *Result) Restored() int {
	n := 0
	for _, d := range r.Databases {
		if d.Status == DBRestored {
			n++
		}
	}
	return n
}

// Complete reports whether the roles step, if requested, and every database
// succeeded.
func (r *Result) Complete() bool {
	return !r.Interrupted && r.Roles.OK() && r.Restored() == len(r.Databases)
}

// closeTimeout bounds closing a connection after cancellation.
const closeTimeout = 5 * time.Second

func closeQuietly(ctx context.Context, logger *slog.Logger, c interface{ Close(context.Context) error }) {
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
	defer cancel()
	if err := c.Close(closeCtx); err != nil {
		logger.Debug("closing connection failed", "error", err.Error())
	}
}

// Run chooses the set, checks the restore against the target and, if every
// check passes, restores. Refusals and failures before anything changed are
// returned as errors; once the restore has started the outcome is in the
// Result, with an error only for an interruption.
func Run(ctx context.Context, cfg *config.Config, req Request, deps Deps) (*Result, error) {
	logger := deps.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	if deps.Stage == nil {
		deps.Stage = stream.Identity{}
	}
	layout := storage.Layout{Prefix: cfg.Storage.Prefix, Server: cfg.ServerName}

	set, err := ChooseSet(ctx, deps.Store, layout, req.Set)
	if err != nil {
		return nil, err
	}
	m := set.Manifest
	logger.Info("backup set chosen", "set", m.SetID, "status", m.Status, "server_version", m.Server.Version)

	conn := cfg.RestoreTarget
	if !conn.IsSet() {
		conn = cfg.Connection
	}
	logger.Info("connecting to the target", "target", conn, "timeout", cfg.ConnectTimeout)
	sess, err := deps.Connector.Connect(ctx, conn, cfg.ConnectTimeout)
	if err != nil {
		return nil, err
	}
	defer closeQuietly(ctx, logger, sess)

	target, err := snapshot(ctx, deps.Connector, sess, conn, cfg.ConnectTimeout, m, req.Options)
	if err != nil {
		return nil, err
	}
	plan, err := Build(m, req.Options, target)
	if err != nil {
		return nil, err
	}
	tools, err := pgclient.Locate(cfg.PGClientRoot, target.Version.Major)
	if err != nil {
		return nil, err
	}
	for _, w := range plan.Warnings {
		logger.Warn(w)
	}

	ex := &executor{
		deps: deps, logger: logger, conn: conn, sess: sess, tools: tools,
		layout: layout, plan: plan, connDB: target.ConnDatabase,
	}
	return ex.run(ctx)
}

// snapshot reads the target's state for planning. Only databases that the
// restore could write to are checked for emptiness.
func snapshot(ctx context.Context, cn Connector, sess Session, conn config.Connection, timeout time.Duration, m *manifest.Manifest, opts Options) (Target, error) {
	var t Target
	var err error
	if t.Version, err = sess.Version(ctx); err != nil {
		return t, err
	}
	if t.ConnDatabase, err = sess.CurrentDatabase(ctx); err != nil {
		return t, err
	}
	if t.Roles, err = sess.RoleNames(ctx); err != nil {
		return t, err
	}
	listing, err := sess.Databases(ctx)
	if err != nil {
		return t, err
	}
	candidates := map[string]bool{}
	for _, d := range m.Databases {
		candidates[d.Name] = true
	}
	for _, r := range opts.Renames {
		candidates[r.New] = true
	}
	t.Databases = map[string]TargetDatabase{}
	for _, d := range listing {
		if !candidates[d.Name] {
			t.Databases[d.Name] = TargetDatabase{Name: d.Name}
			continue
		}
		empty := false
		if d.AllowConn {
			if empty, err = isEmpty(ctx, cn, conn, d.Name, timeout); err != nil {
				return t, err
			}
		}
		t.Databases[d.Name] = TargetDatabase{Name: d.Name, Empty: empty}
	}
	return t, nil
}

func isEmpty(ctx context.Context, cn Connector, conn config.Connection, db string, timeout time.Duration) (bool, error) {
	s, err := cn.ConnectDatabase(ctx, conn, db, timeout)
	if err != nil {
		return false, err
	}
	defer closeQuietly(ctx, slog.New(slog.DiscardHandler), s)
	return s.IsEmpty(ctx)
}

type executor struct {
	deps   Deps
	logger *slog.Logger
	conn   config.Connection
	sess   Session
	tools  pgclient.Tools
	layout storage.Layout
	plan   *Plan
	connDB string
}

func (e *executor) command(path string, args ...string) pgtool.Command {
	return pgtool.Command{
		Path:      path,
		Args:      args,
		SecretEnv: e.conn.ToolSecretEnv(),
		Password:  e.conn.Password(),
		Logger:    e.logger,
	}
}

func (e *executor) run(ctx context.Context) (*Result, error) {
	res := &Result{Plan: e.plan, Target: e.conn.Redacted()}
	for _, it := range e.plan.Items {
		res.Databases = append(res.Databases, DatabaseResult{Item: it, Status: DBNotStarted})
	}

	if e.plan.Globals {
		res.Roles = e.applyRoles(ctx)
		if errors.Is(res.Roles.Err, pgtool.ErrInterrupted) {
			res.Interrupted = true
			e.logger.Error("restore interrupted while applying the roles file")
			return res, fmt.Errorf("restore interrupted while applying the roles file; no database was restored")
		}
	}

	for i := range res.Databases {
		dr := &res.Databases[i]
		it := dr.Item
		log := e.logger.With("database", it.Source.Name, "target", it.Target)
		log.Info("restoring database", "mode", it.Mode.String(), "drop", it.Drop)
		start := time.Now()
		err := e.restoreDatabase(ctx, it)
		dr.Duration = time.Since(start)
		switch {
		case err == nil:
			dr.Status = DBRestored
			log.Info("database restored", "duration", dr.Duration.Round(time.Millisecond).String())
		case errors.Is(err, pgtool.ErrInterrupted) || ctx.Err() != nil:
			dr.Status = DBInterrupted
			res.Interrupted = true
			log.Error("restore interrupted; the database is not finished")
			return res, fmt.Errorf("restore interrupted while restoring database %s; it is not finished", it.Target)
		default:
			dr.Status = DBFailed
			dr.Error = err.Error()
			log.Error("restoring database failed", "error", err.Error())
		}
	}
	return res, nil
}

// PgRestoreArgs returns the pg_restore arguments for an item. The archive is
// read from standard input.
func PgRestoreArgs(conn config.Connection, it Item, connDB string, noOwner, noACL bool) []string {
	var args []string
	if it.Mode == FromArchive {
		args = append(args, "--create", "--dbname="+conn.ToolConnInfo(connDB))
	} else {
		args = append(args, "--dbname="+conn.ToolConnInfo(it.Target))
	}
	if noOwner {
		args = append(args, "--no-owner")
	}
	if noACL {
		args = append(args, "--no-acl")
	}
	return append(args, "--no-password")
}

// PsqlArgs returns the psql arguments for applying the roles file read from
// standard input.
func PsqlArgs(conn config.Connection, connDB string) []string {
	return []string{
		"--no-psqlrc", "--no-password",
		"--set=ON_ERROR_STOP=0", "--set=VERBOSITY=verbose",
		"--dbname=" + conn.ToolConnInfo(connDB),
	}
}

func (e *executor) restoreDatabase(ctx context.Context, it Item) error {
	if it.Drop {
		if err := e.sess.DropDatabase(ctx, it.Target); err != nil {
			return err
		}
	}
	if it.Mode == FromManifest {
		s := it.Source
		spec := pgserver.DatabaseSpec{
			Name: it.Target, Owner: s.Owner, Encoding: s.Encoding, Collate: s.Collate, CType: s.CType,
			LocaleProvider: s.LocaleProvider, Locale: s.Locale, ICURules: s.ICURules,
		}
		if err := e.sess.CreateDatabase(ctx, spec, e.plan.NoOwner); err != nil {
			return err
		}
	}
	key := e.layout.Key(e.plan.Manifest.SetID, it.Source.Key)
	cmd := e.command(e.tools.PgRestore, PgRestoreArgs(e.conn, it, e.connDB, e.plan.NoOwner, e.plan.NoACL)...)
	err := feedObject(ctx, e.deps.Store, e.deps.Run, key, Expected{Bytes: it.Source.Bytes, SHA256: it.Source.SHA256}, e.deps.Stage, cmd)
	var exitErr *pgtool.ExitError
	if errors.As(err, &exitErr) {
		var lines []string
		for _, l := range exitErr.Stderr {
			if strings.TrimSpace(l) != "" {
				lines = append(lines, l)
			}
		}
		return fmt.Errorf("pg_restore reported errors (exit status %d): %s", exitErr.Status, strings.Join(lines, "\n"))
	}
	return err
}

func (e *executor) applyRoles(ctx context.Context) RolesOutcome {
	out := RolesOutcome{Requested: true}
	g := e.plan.Manifest.Globals
	e.logger.Info("applying the roles file")
	cmd := e.command(e.tools.Psql, PsqlArgs(e.conn, e.connDB)...)
	cmd.OnStderrLine = out.collect
	key := e.layout.Key(e.plan.Manifest.SetID, g.Key)
	err := feedObject(ctx, e.deps.Store, e.deps.Run, key, Expected{Bytes: g.Bytes, SHA256: g.SHA256}, e.deps.Stage, cmd)
	if err != nil {
		out.Err = err
		e.logger.Error("applying the roles file failed", "error", err.Error())
		return out
	}
	e.logger.Debug("roles file applied", "existing_objects", out.Duplicates)
	for _, se := range out.Errors {
		e.logger.Error("roles file statement failed", "sqlstate", se.SQLState, "error", se.Line)
	}
	return out
}
