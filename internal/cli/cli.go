package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/tosinshada/pg-lifeboat/internal/config"
	"github.com/tosinshada/pg-lifeboat/internal/pgtool"
	"github.com/tosinshada/pg-lifeboat/internal/restore"
	"github.com/tosinshada/pg-lifeboat/internal/storage"
)

// Exit codes.
const (
	ExitOK      = 0
	ExitFailure = 1
	ExitUsage   = 2
	// ExitPartial means a backup or restore ran to the end with some, but
	// not all, of its work failed.
	ExitPartial = 3
)

// PartialError marks a run that finished partially (exit code 3).
type PartialError struct {
	Err error
}

func (e *PartialError) Error() string { return e.Err.Error() }
func (e *PartialError) Unwrap() error { return e.Err }

// UsageError marks an invalid invocation or configuration (exit code 2).
type UsageError struct {
	Err error
	// ShowUsage prints the command's usage after the error.
	ShowUsage bool
	cmd       *cobra.Command
}

func (e *UsageError) Error() string { return e.Err.Error() }
func (e *UsageError) Unwrap() error { return e.Err }

// ExitCode maps an error returned by a command to the process exit code.
func ExitCode(err error) int {
	if err == nil {
		return ExitOK
	}
	var usage *UsageError
	if errors.As(err, &usage) {
		return ExitUsage
	}
	var cfgErr *config.Error
	if errors.As(err, &cfgErr) {
		return ExitUsage
	}
	var partial *PartialError
	if errors.As(err, &partial) {
		return ExitPartial
	}
	return ExitFailure
}

// Options are the process-level inputs to Run. Tests replace them.
type Options struct {
	Args   []string
	Env    config.LookupFunc
	Stdout io.Writer
	Stderr io.Writer
	// Discoverer connects to the server; nil uses the real implementation.
	Discoverer Discoverer
	// OpenStore opens the bucket; nil uses the S3 implementation.
	OpenStore func(ctx context.Context, st config.Storage) (storage.Store, error)
	// RunTool runs client tools; nil uses pgtool.Run.
	RunTool func(ctx context.Context, c pgtool.Command) error
	// Now returns the current time; nil uses time.Now.
	Now func() time.Time
	// After waits for the duration to pass; nil uses time.After. The
	// scheduler sleeps through it.
	After func(d time.Duration) <-chan time.Time
	// Target connects to the restore target; nil uses the real
	// implementation.
	Target restore.Connector
	// HTTPClient sends heartbeats; nil uses http.DefaultClient.
	HTTPClient *http.Client
}

// state is shared between the commands of one run.
type state struct {
	opts Options
	// logger is set once configuration has loaded; errors are then reported
	// through it so that JSON output stays JSON.
	logger *slog.Logger
}

// NotifyContext returns a context cancelled by an interrupt or termination
// signal.
func NotifyContext(parent context.Context) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
}

// Run executes the command line in opts and returns the exit code. It never
// calls os.Exit.
func Run(ctx context.Context, opts Options) int {
	if opts.Env == nil {
		opts.Env = func(string) (string, bool) { return "", false }
	}
	if opts.Stdout == nil {
		opts.Stdout = io.Discard
	}
	if opts.Stderr == nil {
		opts.Stderr = io.Discard
	}
	if opts.Discoverer == nil {
		opts.Discoverer = serverDiscoverer{}
	}
	if opts.OpenStore == nil {
		opts.OpenStore = func(ctx context.Context, st config.Storage) (storage.Store, error) {
			return storage.New(ctx, st)
		}
	}
	if opts.RunTool == nil {
		opts.RunTool = pgtool.Run
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.After == nil {
		opts.After = time.After
	}
	if opts.Target == nil {
		opts.Target = restore.ServerConnector{}
	}

	st := &state{opts: opts}
	root := newRootCommand(st)
	root.SetArgs(opts.Args)
	root.SetOut(opts.Stdout)
	root.SetErr(opts.Stderr)

	cmd, err := root.ExecuteContextC(ctx)
	if err == nil {
		return ExitOK
	}
	report(st, cmd, err)
	return ExitCode(err)
}

// report writes err to standard error: through the logger once one exists,
// otherwise as plain text, followed by usage help where that helps.
func report(st *state, cmd *cobra.Command, err error) {
	var usage *UsageError
	isUsage := errors.As(err, &usage)

	if st.logger != nil {
		st.logger.Error("command failed", "command", cmd.Name(), "error", err.Error())
	} else {
		_, _ = fmt.Fprintf(st.opts.Stderr, "Error: %s\n", err)
	}
	if isUsage && usage.ShowUsage {
		if usage.cmd != nil {
			cmd = usage.cmd
		}
		_, _ = fmt.Fprintf(st.opts.Stderr, "\n%s", cmd.UsageString())
	}
}

func usageError(cmd *cobra.Command, err error) *UsageError {
	return &UsageError{Err: err, ShowUsage: true, cmd: cmd}
}

func newRootCommand(st *state) *cobra.Command {
	root := &cobra.Command{
		Use:   "pg-lifeboat",
		Short: "Back up and restore a PostgreSQL server",
		Long: "pg-lifeboat backs up and restores the databases of a PostgreSQL server.\n" +
			"It is configured through PGL_* environment variables.",
		SilenceUsage:  true,
		SilenceErrors: true,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return usageError(cmd, fmt.Errorf("unknown command %q for %q", args[0], cmd.CommandPath()))
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return usageError(cmd, errors.New("no command given"))
		},
	}
	root.CompletionOptions.DisableDefaultCmd = true
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return usageError(cmd, err)
	})
	root.AddCommand(newVersionCommand(), newCheckCommand(st), newBackupCommand(st), newScheduleCommand(st), newPruneCommand(st),
		newListCommand(st), newRestoreCommand(st))
	return root
}

// noArgs rejects positional arguments as a usage error.
func noArgs(cmd *cobra.Command, args []string) error {
	if err := cobra.NoArgs(cmd, args); err != nil {
		return usageError(cmd, err)
	}
	return nil
}
