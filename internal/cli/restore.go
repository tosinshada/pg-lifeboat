package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/tosinshada/pg-lifeboat/internal/config"
	"github.com/tosinshada/pg-lifeboat/internal/restore"
	"github.com/tosinshada/pg-lifeboat/internal/storage"
)

// restoreFlags are the restore command's flag values.
type restoreFlags struct {
	set       string
	databases string
	targetURL string
	renames   []string
	globals   bool
	clean     bool
	noOwner   bool
	noACL     bool
}

func newRestoreCommand(st *state) *cobra.Command {
	var f restoreFlags
	cmd := &cobra.Command{
		Use:   "restore",
		Short: "Restore databases from a backup set",
		Long: "restore restores databases from a backup set onto the configured server or\n" +
			"the server given by --target-url. Every check runs before anything is\n" +
			"changed, and existing data is never replaced without --clean.\n" +
			"Exit code 3 means some, but not all, of the restore succeeded.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			req, err := f.request()
			if err != nil {
				return usageError(cmd, err)
			}
			return runRestore(cmd.Context(), st, cmd.OutOrStdout(), f.targetURL, req)
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&f.set, "set", restore.Latest, "the set to restore: latest (the latest complete set) or a set identifier")
	fl.StringVar(&f.databases, "databases", "all", "the databases to restore: all, or a comma-separated list")
	fl.StringVar(&f.targetURL, "target-url", "", "the server to restore onto; overrides "+config.EnvRestoreTargetURL)
	fl.StringArrayVar(&f.renames, "rename", nil, "restore database old as new, in the form old:new; repeatable")
	fl.BoolVar(&f.globals, "globals", false, "apply the set's roles file before restoring databases")
	fl.BoolVar(&f.clean, "clean", false, "drop and recreate existing target databases")
	fl.BoolVar(&f.noOwner, "no-owner", false, "do not restore ownership; objects are owned by the connecting role")
	fl.BoolVar(&f.noACL, "no-acl", false, "do not restore access privileges")
	return cmd
}

// request validates the flags.
func (f restoreFlags) request() (restore.Request, error) {
	req := restore.Request{Set: f.set, Options: restore.Options{
		Globals: f.globals, Clean: f.clean, NoOwner: f.noOwner, NoACL: f.noACL,
	}}
	if f.set != restore.Latest && !storage.ValidSetID(f.set) {
		return req, fmt.Errorf("invalid --set %q: use latest or a set identifier such as 2026-12-07T020000Z", f.set)
	}
	names := config.ParseList(f.databases)
	switch {
	case len(names) == 0:
		return req, errors.New("--databases is empty: use all or a comma-separated list of database names")
	case len(names) == 1 && names[0] == "all":
	case containsString(names, "all"):
		return req, errors.New(`invalid --databases: "all" cannot be combined with database names`)
	default:
		req.Options.Databases = names
	}
	for _, r := range f.renames {
		rn, err := restore.ParseRename(r)
		if err != nil {
			return req, fmt.Errorf("--rename: %w", err)
		}
		req.Options.Renames = append(req.Options.Renames, rn)
	}
	return req, nil
}

func runRestore(ctx context.Context, st *state, stdout io.Writer, targetURL string, req restore.Request) error {
	cfg, err := st.load(config.ProfileRestore(targetURL))
	if err != nil {
		return err
	}
	store, err := st.opts.OpenStore(ctx, cfg.Storage)
	if err != nil {
		return err
	}
	res, err := restore.Run(ctx, cfg, req, restore.Deps{
		Connector: st.opts.Target,
		Store:     store,
		Run:       st.opts.RunTool,
		Logger:    st.logger,
	})
	if res == nil {
		return err
	}
	if werr := writeRestoreSummary(stdout, cfg.ServerName, res); werr != nil && err == nil {
		return fmt.Errorf("writing summary: %w", werr)
	}
	switch {
	case err != nil:
		return err
	case res.Complete():
		return nil
	case res.Restored() == 0:
		return fmt.Errorf("restore from set %s failed: no database was restored", res.Plan.Manifest.SetID)
	default:
		return &PartialError{Err: fmt.Errorf("restore from set %s is partial: %s", res.Plan.Manifest.SetID, restorePartialReason(res))}
	}
}

func restorePartialReason(res *restore.Result) string {
	var parts []string
	var failed []string
	for _, d := range res.Databases {
		if d.Status != restore.DBRestored {
			failed = append(failed, d.Item.Target)
		}
	}
	if len(failed) > 0 {
		parts = append(parts, fmt.Sprintf("%d of %d databases failed (%s)", len(failed), len(res.Databases), strings.Join(failed, ", ")))
	}
	if !res.Roles.OK() {
		parts = append(parts, "the roles file was not applied cleanly")
	}
	return strings.Join(parts, "; ")
}

func rolesState(o restore.RolesOutcome) string {
	switch {
	case !o.Requested:
		return "not requested (use --globals to apply it)"
	case o.Err != nil:
		return "failed: " + firstLine(o.Err.Error())
	case len(o.Errors) > 0:
		return fmt.Sprintf("applied with %d failed statements (see the log)", len(o.Errors))
	case o.Duplicates > 0:
		if o.Duplicates == 1 {
			return "applied (1 object already existed)"
		}
		return fmt.Sprintf("applied (%d objects already existed)", o.Duplicates)
	default:
		return "applied"
	}
}

// writeRestoreSummary renders the outcome of a restore.
func writeRestoreSummary(w io.Writer, server string, res *restore.Result) error {
	m := res.Plan.Manifest
	var b strings.Builder
	tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintf(tw, "Backup set:\t%s (%s, server %s, PostgreSQL %s)\n", m.SetID, m.Status, server, m.Server.Version)
	_, _ = fmt.Fprintf(tw, "Target:\t%s\n", res.Target)
	_, _ = fmt.Fprintf(tw, "Roles file:\t%s\n", rolesState(res.Roles))
	if err := tw.Flush(); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(&b, "\nDatabases (%d of %d restored):\n", res.Restored(), len(res.Databases))
	tw = tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "  SOURCE\tTARGET\tRESULT\tDURATION")
	var failures strings.Builder
	for _, d := range res.Databases {
		dur := "-"
		if d.Status != restore.DBNotStarted {
			dur = formatSeconds(d.Duration.Seconds())
		}
		_, _ = fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", d.Item.Source.Name, d.Item.Target, d.Status, dur)
		if d.Error != "" {
			_, _ = fmt.Fprintf(&failures, "  %s: %s\n", d.Item.Target, strings.ReplaceAll(d.Error, "\n", "\n      "))
		}
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if failures.Len() > 0 {
		_, _ = fmt.Fprintf(&b, "\nFailures:\n%s", failures.String())
	}
	_, err := io.WriteString(w, b.String())
	return err
}
