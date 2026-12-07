package cli

import (
	"context"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/tosinshada/pg-lifeboat/internal/config"
	"github.com/tosinshada/pg-lifeboat/internal/retention"
	"github.com/tosinshada/pg-lifeboat/internal/storage"
)

func newPruneCommand(st *state) *cobra.Command {
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "prune",
		Short: "Delete the backup sets the retention rules no longer keep",
		Long: "prune applies the PGL_RETENTION_* rules to the server's stored backup sets\n" +
			"without taking a backup, and reports every set with the rules that keep it.\n" +
			"It connects to no database server. With --dry-run it deletes nothing.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runPrune(cmd.Context(), st, cmd.OutOrStdout(), dryRun)
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "report what would be deleted and delete nothing")
	return cmd
}

func runPrune(ctx context.Context, st *state, stdout io.Writer, dryRun bool) error {
	cfg, err := st.load(config.ProfilePrune)
	if err != nil {
		return err
	}
	store, err := st.opts.OpenStore(ctx, cfg.Storage)
	if err != nil {
		return err
	}
	layout := storage.Layout{Prefix: cfg.Storage.Prefix, Server: cfg.ServerName}
	where := "s3://" + store.Bucket() + "/" + layout.ServerPath()
	st.logger.Info("applying retention", "rules", cfg.Retention.String(), "location", where, "dry_run", dryRun)
	rep := retention.Run(ctx, store, layout, cfg.Retention, st.opts.Now().UTC(), dryRun, st.logger)
	if rep.Decisions == nil && rep.Err != nil {
		return rep.Err
	}
	if err := writePruneReport(stdout, cfg, where, rep, dryRun); err != nil {
		return fmt.Errorf("writing report: %w", err)
	}
	if rep.Err != nil {
		return fmt.Errorf("retention failed (%d set(s) deleted): %w", len(rep.Deleted), rep.Err)
	}
	return nil
}

// writePruneReport writes one line per set, newest first.
func writePruneReport(w io.Writer, cfg *config.Config, where string, rep retention.Report, dryRun bool) error {
	var b strings.Builder
	if len(rep.Decisions) == 0 {
		_, err := fmt.Fprintf(w, "No backup sets were found for server %s in %s\n", cfg.ServerName, where)
		return err
	}
	deleted := map[string]bool{}
	for _, d := range rep.Deleted {
		deleted[d.Set.ID] = true
	}
	_, _ = fmt.Fprintf(&b, "Retention (%s) for server %s in %s:\n", cfg.Retention.String(), cfg.ServerName, where)
	if dryRun {
		_, _ = fmt.Fprintln(&b, "Dry run: nothing was deleted; the sets marked deleted would be.")
	}
	tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "  SET\tSTATUS\tACTION\tKEPT BY")
	toDelete := 0
	for _, d := range rep.Decisions {
		action, by := "kept", "-"
		if d.Keep {
			reasons := make([]string, len(d.Reasons))
			for i, r := range d.Reasons {
				reasons[i] = string(r)
			}
			by = strings.Join(reasons, ", ")
		} else {
			toDelete++
			switch {
			case dryRun, deleted[d.Set.ID]:
				action = "deleted"
			default:
				action = "delete failed"
			}
		}
		_, _ = fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", d.Set.ID, d.Set.Status, action, by)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	verb := "deleted"
	n := len(rep.Deleted)
	if dryRun {
		verb, n = "would be deleted", toDelete
	}
	_, _ = fmt.Fprintf(&b, "\n%d of %d set(s) %s.\n", n, len(rep.Decisions), verb)
	_, err := io.WriteString(w, b.String())
	return err
}
