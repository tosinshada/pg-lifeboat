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
	"github.com/tosinshada/pg-lifeboat/internal/crypt"
	"github.com/tosinshada/pg-lifeboat/internal/manifest"
	"github.com/tosinshada/pg-lifeboat/internal/storage"
)

func newListCommand(st *state) *cobra.Command {
	var setID string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the backup sets stored for the server",
		Long: "list shows the backup sets stored for the server identifier, newest first.\n" +
			"With --set it shows one set's databases. It connects to no database server\n" +
			"and changes nothing in the bucket.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runList(cmd.Context(), st, cmd.OutOrStdout(), setID)
		},
	}
	cmd.Flags().StringVar(&setID, "set", "", "show the details of this backup set")
	return cmd
}

func runList(ctx context.Context, st *state, stdout io.Writer, setID string) error {
	cfg, err := st.load(config.ProfileList)
	if err != nil {
		return err
	}
	store, err := st.opts.OpenStore(ctx, cfg.Storage)
	if err != nil {
		return err
	}
	layout := storage.Layout{Prefix: cfg.Storage.Prefix, Server: cfg.ServerName}
	where := "s3://" + store.Bucket() + "/" + layout.ServerPath()
	if setID != "" {
		return listSet(ctx, stdout, store, layout, setID)
	}

	st.logger.Debug("listing backup sets", "location", where)
	sets, err := storage.FindSets(ctx, store, layout)
	if err != nil {
		return err
	}
	if len(sets) == 0 {
		_, err := fmt.Fprintf(stdout, "No backup sets were found for server %s in %s\n", cfg.ServerName, where)
		return err
	}
	var b strings.Builder
	_, _ = fmt.Fprintf(&b, "Backup sets for server %s in %s:\n", cfg.ServerName, where)
	tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "  SET\tSTATUS\tDATABASES\tSIZE\tSERVER VERSION\tENCRYPTION")
	for _, s := range sets {
		dbs, size, version, enc := "-", "-", "-", "-"
		if m := s.Manifest; m != nil {
			dbs = fmt.Sprintf("%d/%d", m.StoredCount(), len(m.Databases))
			size = formatBytes(m.TotalBytes())
			version = m.Server.Version
			enc = m.Encryption.Describe()
		}
		_, _ = fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\t%s\n", s.ID, s.Status, dbs, size, version, enc)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, s := range sets {
		if s.Err != nil {
			st.logger.Warn("backup set is unreadable", "set", s.ID, "error", s.Err.Error())
		}
	}
	_, err = io.WriteString(stdout, b.String())
	return err
}

// listSet shows one set's details.
func listSet(ctx context.Context, stdout io.Writer, store storage.Store, layout storage.Layout, setID string) error {
	ids, err := storage.SetIDs(ctx, store, layout)
	if err != nil {
		return err
	}
	if !containsString(ids, setID) {
		return fmt.Errorf("backup set %s does not exist for server %s in s3://%s/%s",
			setID, layout.Server, store.Bucket(), layout.ServerPath())
	}
	set, err := storage.ReadSet(ctx, store, layout, setID)
	if err != nil {
		return err
	}
	switch set.Status {
	case storage.StatusUnreadable:
		return set.Err
	case storage.StatusIncomplete:
		_, err := fmt.Fprintf(stdout, "Backup set:  %s\nStatus:      incomplete (no manifest: the run did not finish; the set cannot be restored)\n", setID)
		return err
	}
	m := set.Manifest
	var b strings.Builder
	tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintf(tw, "Backup set:\t%s\n", m.SetID)
	_, _ = fmt.Fprintf(tw, "Status:\t%s\n", m.Status)
	_, _ = fmt.Fprintf(tw, "Server:\t%s (PostgreSQL %s)\n", m.Server.Name, m.Server.Version)
	_, _ = fmt.Fprintf(tw, "Started:\t%s\n", m.StartedAt.UTC().Format(time.RFC3339))
	_, _ = fmt.Fprintf(tw, "Finished:\t%s\n", m.FinishedAt.UTC().Format(time.RFC3339))
	_, _ = fmt.Fprintf(tw, "Written by:\tpg-lifeboat %s with pg_dump %s\n", m.Tool.Version, m.Tool.PgDumpVersion)
	_, _ = fmt.Fprintf(tw, "Roles file:\t%s\n", globalsState(m.Globals))
	_, _ = fmt.Fprintf(tw, "Encryption:\t%s\n", encryptionState(m.Encryption))
	if err := tw.Flush(); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(&b, "\nDatabases (%d of %d stored, %s):\n", m.StoredCount(), len(m.Databases), formatBytes(m.TotalBytes()))
	if err := writeDatabaseTable(&b, m.Databases); err != nil {
		return err
	}
	if failures := failureLines(m.Databases); failures != "" {
		_, _ = fmt.Fprintf(&b, "\nFailures:\n%s", failures)
	}
	_, err = io.WriteString(stdout, b.String())
	return err
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// encryptionState describes a set's encryption for list --set.
func encryptionState(e manifest.Encryption) string {
	switch {
	case e.IsNone():
		return "none"
	case !e.Known():
		return "unknown; written by a newer or different pg-lifeboat"
	}
	return "age, to " + crypt.ShortRecipients(e.Recipients)
}
