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
)

// Discoverer opens a session with the server. The real implementation uses
// pgserver; tests substitute a fake.
type Discoverer interface {
	Connect(ctx context.Context, conn config.Connection, timeout time.Duration) (Session, error)
}

// Session is what check needs from an open connection.
type Session interface {
	Version(ctx context.Context) (pgserver.Version, error)
	Databases(ctx context.Context) ([]pgserver.Database, error)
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
			"server version, the client tools selected for it and the databases a backup\n" +
			"would cover. It makes no changes to the server.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runCheck(cmd.Context(), st, cmd.OutOrStdout())
		},
	}
}

// checkReport is what check found.
type checkReport struct {
	ServerName string
	Target     string
	Version    pgserver.Version
	Tools      pgclient.Tools
	Databases  []pgserver.Database
}

func runCheck(ctx context.Context, st *state, stdout io.Writer) (err error) {
	cfg, err := config.Load(st.opts.Env)
	if err != nil {
		return &UsageError{Err: err}
	}
	logger := NewLogger(st.opts.Stderr, cfg.LogLevel, cfg.LogFormat)
	st.logger = logger
	logger.Debug("configuration loaded", "config", cfg)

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

	if err := writeReport(stdout, checkReport{
		ServerName: cfg.ServerName,
		Target:     cfg.Connection.Redacted(),
		Version:    version,
		Tools:      tools,
		Databases:  selected,
	}); err != nil {
		return fmt.Errorf("writing report: %w", err)
	}
	logger.Info("check passed", "server", cfg.ServerName, "databases", len(selected))
	return nil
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

	_, err := io.WriteString(w, b.String())
	return err
}
