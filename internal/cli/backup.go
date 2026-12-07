package cli

import (
	"context"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/tosinshada/pg-lifeboat/internal/backup"
	"github.com/tosinshada/pg-lifeboat/internal/config"
	"github.com/tosinshada/pg-lifeboat/internal/manifest"
	"github.com/tosinshada/pg-lifeboat/internal/retention"
)

func newBackupCommand(st *state) *cobra.Command {
	return &cobra.Command{
		Use:   "backup",
		Short: "Run one backup of the server to the bucket",
		Long: "backup dumps the selected databases and the server's roles and tablespaces,\n" +
			"streams them compressed into the bucket and writes the set's manifest last.\n" +
			"Exit code 3 means some, but not all, databases were stored.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runBackup(cmd.Context(), st, cmd.OutOrStdout())
		},
	}
}

// load reads the configuration for profile and sets up logging.
func (st *state) load(profile config.Profile) (*config.Config, error) {
	cfg, err := config.Load(st.opts.Env, profile)
	if err != nil {
		return nil, &UsageError{Err: err}
	}
	st.logger = NewLogger(st.opts.Stderr, cfg.LogLevel, cfg.LogFormat)
	st.logger.Debug("configuration loaded", "config", cfg)
	return cfg, nil
}

func runBackup(ctx context.Context, st *state, stdout io.Writer) error {
	cfg, err := st.load(config.ProfileBackup)
	if err != nil {
		return err
	}
	st.warnIdentity(cfg)
	out := st.backupOnce(ctx, cfg)
	if out.Result != nil {
		if err := writeBackupSummary(stdout, out.Result, out.Retention); err != nil {
			return fmt.Errorf("writing summary: %w", err)
		}
	}
	return out.exitError()
}

// connectSource opens a discovery session on the source server.
func (st *state) connectSource(ctx context.Context, conn config.Connection, timeout time.Duration) (backup.Session, error) {
	return st.opts.Discoverer.Connect(ctx, conn, timeout)
}

func partialReason(m *manifest.Manifest) string {
	var failed []string
	for _, d := range m.Databases {
		if !d.Stored() {
			failed = append(failed, d.Name)
		}
	}
	var parts []string
	if len(failed) > 0 {
		parts = append(parts, fmt.Sprintf("%d of %d databases failed (%s)", len(failed), len(m.Databases), strings.Join(failed, ", ")))
	}
	if !m.Globals.Stored() {
		parts = append(parts, "the roles file was not stored")
	}
	return strings.Join(parts, "; ")
}

// writeBackupSummary renders the outcome of a backup.
func writeBackupSummary(w io.Writer, res *backup.Result, ret *retention.Report) error {
	m := res.Manifest
	var b strings.Builder
	tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintf(tw, "Backup set:\t%s\n", m.SetID)
	_, _ = fmt.Fprintf(tw, "Status:\t%s\n", m.Status)
	_, _ = fmt.Fprintf(tw, "Server:\t%s (PostgreSQL %s)\n", m.Server.Name, m.Server.Version)
	_, _ = fmt.Fprintf(tw, "Location:\t%s\n", res.Location)
	_, _ = fmt.Fprintf(tw, "Roles file:\t%s\n", globalsState(m.Globals))
	if !m.Encryption.IsNone() {
		_, _ = fmt.Fprintf(tw, "Encryption:\t%s, %d recipient(s)\n", m.Encryption.Describe(), len(m.Encryption.Recipients))
	}
	if ret != nil {
		_, _ = fmt.Fprintf(tw, "Retention:\t%s\n", retentionState(ret))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(&b, "\nDatabases (%d of %d stored):\n", m.StoredCount(), len(m.Databases))
	if err := writeDatabaseTable(&b, m.Databases); err != nil {
		return err
	}
	if failures := failureLines(m.Databases); failures != "" {
		_, _ = fmt.Fprintf(&b, "\nFailures:\n%s", failures)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// retentionState summarises a retention pass for the summary.
func retentionState(r *retention.Report) string {
	deleted := fmt.Sprintf("%d set(s) deleted", len(r.Deleted))
	if r.Err != nil {
		return "failed (" + deleted + "): " + firstLine(r.Err.Error())
	}
	return deleted
}

func writeDatabaseTable(w io.Writer, dbs []manifest.Database) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "  NAME\tSTATUS\tSIZE\tDURATION")
	for _, d := range dbs {
		size, dur := "-", "-"
		if d.Stored() {
			size = formatBytes(d.Bytes)
			dur = formatSeconds(d.DurationSeconds)
		}
		_, _ = fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", d.Name, d.Status, size, dur)
	}
	return tw.Flush()
}

func failureLines(dbs []manifest.Database) string {
	var b strings.Builder
	for _, d := range dbs {
		if d.Stored() {
			continue
		}
		msg := strings.ReplaceAll(d.Error, "\n", "\n      ")
		_, _ = fmt.Fprintf(&b, "  %s: %s\n", d.Name, msg)
	}
	return b.String()
}

func globalsState(g manifest.Globals) string {
	if !g.Stored() {
		if g.Error != "" {
			return "failed: " + firstLine(g.Error)
		}
		return "not stored"
	}
	pw := "role passwords included"
	if g.RolePasswords != nil && !*g.RolePasswords {
		pw = "without role passwords"
	}
	return fmt.Sprintf("stored, %s, %s", formatBytes(g.Bytes), pw)
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

// formatBytes renders a size with binary units.
func formatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit && exp < 4; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTP"[exp])
}

func formatSeconds(s float64) string {
	d := time.Duration(s * float64(time.Second))
	if d < time.Second {
		return d.Round(time.Millisecond).String()
	}
	return d.Round(100 * time.Millisecond).String()
}
