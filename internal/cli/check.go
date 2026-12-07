package cli

import (
	"context"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/tosinshada/pg-lifeboat/internal/config"
	"github.com/tosinshada/pg-lifeboat/internal/pgclient"
	"github.com/tosinshada/pg-lifeboat/internal/pgserver"
	"github.com/tosinshada/pg-lifeboat/internal/selection"
	"github.com/tosinshada/pg-lifeboat/internal/storage"
)

// Discoverer opens a session with the server. The real implementation uses
// pgserver; tests substitute a fake.
type Discoverer interface {
	Connect(ctx context.Context, conn config.Connection, timeout time.Duration) (Session, error)
}

// Session is what the commands need from an open connection.
type Session interface {
	Version(ctx context.Context) (pgserver.Version, error)
	Databases(ctx context.Context) ([]pgserver.Database, error)
	RolePasswordsReadable(ctx context.Context) (bool, error)
	Close(ctx context.Context) error
}

type serverDiscoverer struct{}

func (serverDiscoverer) Connect(ctx context.Context, conn config.Connection, timeout time.Duration) (Session, error) {
	s, err := pgserver.Connect(ctx, conn, timeout)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// closeTimeout bounds closing the connection, which must happen even after
// the command's context is cancelled.
const closeTimeout = 5 * time.Second

func newCheckCommand(st *state) *cobra.Command {
	return &cobra.Command{
		Use:   "check",
		Short: "Check configuration and report what a backup would act on",
		Long: "check validates the configuration, connects to the server and reports the\n" +
			"server version, the client tools selected for it, the databases a backup\n" +
			"would cover and, when a bucket is configured, the backup sets stored for the\n" +
			"server. It makes no changes to the server or the bucket.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runCheck(cmd.Context(), st, cmd.OutOrStdout())
		},
	}
}

// checkReport is what check found.
type checkReport struct {
	ServerName    string
	Target        string
	Version       pgserver.Version
	Tools         pgclient.Tools
	RolePasswords bool
	Databases     []pgserver.Database
	Storage       *storageReport
	Settings      settingsReport
}

// settingsReport is the backup settings section: what backup and schedule
// will do besides dumping.
type settingsReport struct {
	Schedule   string
	Retention  string
	Heartbeat  string
	Encryption string
}

// backupSettings describes the scheduling, retention, heartbeat and
// encryption settings. Nothing is contacted.
func backupSettings(cfg *config.Config, now time.Time) settingsReport {
	r := settingsReport{
		Schedule:   "not set; the schedule command needs " + config.EnvSchedule,
		Retention:  "off",
		Heartbeat:  "not set",
		Encryption: "off; backups are not encrypted",
	}
	if s := cfg.Schedule; s != nil {
		loc := s.Location()
		r.Schedule = fmt.Sprintf("%s (%s)", s.String(), loc.String())
		if next, ok := s.Next(now); ok {
			r.Schedule += "; next run " + formatRunTime(next, loc)
		}
	}
	if cfg.Retention.Configured() {
		r.Retention = cfg.Retention.String()
	}
	if cfg.Heartbeat.IsSet() {
		r.Heartbeat = cfg.Heartbeat.String()
	}
	if cfg.Encryption.Enabled() {
		r.Encryption = fmt.Sprintf("age, %d recipient(s)", len(cfg.Encryption.Recipients))
	}
	return r
}

// storageReport is the storage section; nil when no bucket is configured.
type storageReport struct {
	Bucket   string
	Endpoint string
	Path     string
	Sets     int
}

func runCheck(ctx context.Context, st *state, stdout io.Writer) (err error) {
	cfg, err := st.load(config.ProfileCheck)
	if err != nil {
		return err
	}
	logger := st.logger

	logger.Info("connecting", "server", cfg.ServerName, "target", cfg.Connection, "timeout", cfg.ConnectTimeout)
	sess, err := st.opts.Discoverer.Connect(ctx, cfg.Connection, cfg.ConnectTimeout)
	if err != nil {
		return err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), closeTimeout)
		defer cancel()
		if cerr := sess.Close(closeCtx); cerr != nil {
			logger.Debug("closing connection failed", "error", cerr.Error())
		}
	}()
	logger.Debug("connected")

	version, err := sess.Version(ctx)
	if err != nil {
		return err
	}
	logger.Debug("server version detected", "version", version.Full, "major", version.Major)

	tools, err := pgclient.Locate(cfg.PGClientRoot, version.Major)
	if err != nil {
		return err
	}
	logger.Debug("client tools selected", "dir", tools.Dir)

	listing, err := sess.Databases(ctx)
	if err != nil {
		return err
	}
	logger.Debug("databases listed", "count", len(listing))

	selected, err := selection.Select(listing, selection.Rules{
		All:     cfg.Databases.All,
		Names:   cfg.Databases.Names,
		Exclude: cfg.ExcludeDatabases,
	})
	if err != nil {
		return err
	}

	passwords, err := sess.RolePasswordsReadable(ctx)
	if err != nil {
		return err
	}

	report := checkReport{
		ServerName:    cfg.ServerName,
		Target:        cfg.Connection.Redacted(),
		Version:       version,
		Tools:         tools,
		RolePasswords: passwords,
		Databases:     selected,
		Settings:      backupSettings(cfg, st.opts.Now()),
	}
	if cfg.Storage.Configured() {
		report.Storage, err = checkStorage(ctx, st, cfg)
		if err != nil {
			return err
		}
	}

	if err := writeReport(stdout, report); err != nil {
		return fmt.Errorf("writing report: %w", err)
	}
	logger.Info("check passed", "server", cfg.ServerName, "databases", len(selected))
	return nil
}

// checkStorage lists the server's sets, which proves the bucket can be
// reached and listed. It writes nothing.
func checkStorage(ctx context.Context, st *state, cfg *config.Config) (*storageReport, error) {
	store, err := st.opts.OpenStore(ctx, cfg.Storage)
	if err != nil {
		return nil, err
	}
	layout := storage.Layout{Prefix: cfg.Storage.Prefix, Server: cfg.ServerName}
	ids, err := storage.SetIDs(ctx, store, layout)
	if err != nil {
		return nil, err
	}
	endpoint := cfg.Storage.Endpoint
	if endpoint == "" {
		endpoint = "Amazon S3, region " + cfg.Storage.Region
	}
	return &storageReport{
		Bucket: cfg.Storage.Bucket, Endpoint: endpoint,
		Path: "s3://" + cfg.Storage.Bucket + "/" + layout.ServerPath(), Sets: len(ids),
	}, nil
}

// writeReport renders the check report as plain text.
func writeReport(w io.Writer, r checkReport) error {
	var b strings.Builder
	tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintf(tw, "Server:\t%s\n", r.ServerName)
	_, _ = fmt.Fprintf(tw, "Connection:\t%s\n", r.Target)
	_, _ = fmt.Fprintf(tw, "Server version:\t%s (major %d)\n", r.Version.Full, r.Version.Major)
	_, _ = fmt.Fprintf(tw, "Client tools:\tPostgreSQL %d in %s\n", r.Tools.Major, r.Tools.Dir)
	_, _ = fmt.Fprintf(tw, "  pg_dump\t%s\n", r.Tools.PgDump)
	_, _ = fmt.Fprintf(tw, "  pg_dumpall\t%s\n", r.Tools.PgDumpall)
	_, _ = fmt.Fprintf(tw, "  pg_restore\t%s\n", r.Tools.PgRestore)
	_, _ = fmt.Fprintf(tw, "  psql\t%s\n", r.Tools.Psql)
	if r.RolePasswords {
		_, _ = fmt.Fprintf(tw, "Role passwords:\treadable; the roles file will include them\n")
	} else {
		_, _ = fmt.Fprintf(tw, "Role passwords:\tnot readable; the roles file will not include them\n")
	}
	if err := tw.Flush(); err != nil {
		return err
	}

	_, _ = fmt.Fprintf(&b, "\nDatabases selected (%d):\n", len(r.Databases))
	tw = tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "  NAME\tOWNER\tENCODING\tCOLLATION\tCTYPE")
	for _, d := range r.Databases {
		_, _ = fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\n", d.Name, d.Owner, d.Encoding, d.Collate, d.CType)
	}
	if err := tw.Flush(); err != nil {
		return err
	}

	if r.Storage == nil {
		_, _ = fmt.Fprintf(&b, "\nStorage: not configured (%s is not set)\n", config.EnvS3Bucket)
	} else {
		_, _ = fmt.Fprintf(&b, "\nStorage:\n")
		tw = tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintf(tw, "  Bucket:\t%s\n", r.Storage.Bucket)
		_, _ = fmt.Fprintf(tw, "  Endpoint:\t%s\n", r.Storage.Endpoint)
		_, _ = fmt.Fprintf(tw, "  Path:\t%s\n", r.Storage.Path)
		_, _ = fmt.Fprintf(tw, "  Backup sets:\t%d\n", r.Storage.Sets)
		if err := tw.Flush(); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(&b, "  The bucket can be listed; write permission is not verified.\n")
	}

	_, _ = fmt.Fprintf(&b, "\nBackup settings:\n")
	tw = tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintf(tw, "  Schedule:\t%s\n", r.Settings.Schedule)
	_, _ = fmt.Fprintf(tw, "  Retention:\t%s\n", r.Settings.Retention)
	_, _ = fmt.Fprintf(tw, "  Heartbeat:\t%s\n", r.Settings.Heartbeat)
	_, _ = fmt.Fprintf(tw, "  Encryption:\t%s\n", r.Settings.Encryption)
	if err := tw.Flush(); err != nil {
		return err
	}

	_, err := io.WriteString(w, b.String())
	return err
}
