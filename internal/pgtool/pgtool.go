// Package pgtool runs a PostgreSQL client tool as a child process with a
// clean environment, captures the tail of its standard error with the
// password removed, and stops it when the run is cancelled.
package pgtool

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Defaults.
const (
	// DefaultKillDelay is how long a tool may take to exit after SIGTERM
	// before it is killed.
	DefaultKillDelay = 10 * time.Second
	// TailLines is the number of standard error lines kept for errors.
	TailLines = 20
	// AppName is the application_name the tools report to the server.
	AppName = "pg-lifeboat"
)

// Command describes one tool run.
type Command struct {
	// Path is the tool's executable.
	Path string
	// Args are the arguments, without the program name. They must not
	// contain secrets.
	Args []string
	// SecretEnv are extra "NAME=value" environment entries carrying the
	// connection's secrets.
	SecretEnv []string
	// Password is removed from captured standard error.
	Password string
	// Stdin and Stdout are the tool's standard streams; nil means none.
	Stdin  io.Reader
	Stdout io.Writer
	// Logger receives each standard error line at debug level.
	Logger *slog.Logger
	// OnStderrLine, when set, receives each standard error line with the
	// password removed, in order.
	OnStderrLine func(line string)
	// KillDelay overrides DefaultKillDelay.
	KillDelay time.Duration
}

// ExitError reports a tool that exited unsuccessfully.
type ExitError struct {
	Tool string
	// Status is the exit status, or -1 when the tool was ended by a signal.
	Status int
	// Stderr holds the last lines of standard error, password removed.
	Stderr []string
}

func (e *ExitError) Error() string {
	msg := fmt.Sprintf("%s exited with status %d", e.Tool, e.Status)
	if len(e.Stderr) > 0 {
		msg += ": " + strings.Join(e.Stderr, "\n")
	}
	return msg
}

// ErrInterrupted is wrapped by the error of a run stopped by cancellation.
var ErrInterrupted = errors.New("interrupted")

// Env returns the environment a tool runs with: PATH, HOME, LC_MESSAGES=C,
// PGAPPNAME and the given secrets, and nothing inherited beyond that.
func Env(secrets []string) []string {
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + homeDir(),
		"LC_MESSAGES=C",
		"PGAPPNAME=" + AppName,
	}
	if runtime.GOOS == "windows" {
		// Windows processes need SystemRoot to start.
		env = append(env, "SystemRoot="+os.Getenv("SystemRoot"))
	}
	return append(env, secrets...)
}

func homeDir() string {
	if h := os.Getenv("HOME"); h != "" {
		return h
	}
	return "/nonexistent"
}

// Run runs the tool and waits for it. On cancellation of ctx the tool gets
// SIGTERM and, after the kill delay, SIGKILL; the returned error then wraps
// ErrInterrupted. A non-zero exit gives an *ExitError.
func Run(ctx context.Context, c Command) error {
	logger := c.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	tool := filepath.Base(c.Path)
	tool = strings.TrimSuffix(tool, ".exe")

	stderr := &tailWriter{password: c.Password, logger: logger, tool: tool, max: TailLines, onLine: c.OnStderrLine}
	cmd := exec.CommandContext(ctx, c.Path, c.Args...) //nolint:gosec // the tool path comes from the located client tools
	cmd.Env = Env(c.SecretEnv)
	cmd.Stdin = c.Stdin
	cmd.Stdout = c.Stdout
	cmd.Stderr = stderr
	cmd.Cancel = func() error {
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
			// Platforms without SIGTERM (Windows) end the process directly.
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = c.KillDelay
	if cmd.WaitDelay <= 0 {
		cmd.WaitDelay = DefaultKillDelay
	}

	logger.Debug("starting client tool", "tool", tool, "args", c.Args)
	err := cmd.Run()
	stderr.flush()
	if ctx.Err() != nil {
		return fmt.Errorf("%s: %w", tool, ErrInterrupted)
	}
	if err == nil {
		return nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return &ExitError{Tool: tool, Status: exitErr.ExitCode(), Stderr: stderr.tail()}
	}
	return scrubErr(fmt.Errorf("%s: %w", tool, err), c.Password)
}

func scrubErr(err error, password string) error {
	if password == "" || !strings.Contains(err.Error(), password) {
		return err
	}
	return errors.New(Scrub(err.Error(), password))
}

// Scrub replaces every occurrence of password in s.
func Scrub(s, password string) string {
	if password == "" {
		return s
	}
	return strings.ReplaceAll(s, password, "[redacted]")
}

// tailWriter splits standard error into lines, logs them and keeps the last
// few.
type tailWriter struct {
	mu       sync.Mutex
	password string
	logger   *slog.Logger
	tool     string
	max      int
	onLine   func(string)
	partial  []byte
	lines    []string
}

func (w *tailWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.partial = append(w.partial, p...)
	for {
		i := bytes.IndexByte(w.partial, '\n')
		if i < 0 {
			break
		}
		w.add(string(w.partial[:i]))
		w.partial = w.partial[i+1:]
	}
	// Bound a line without a newline.
	if len(w.partial) > 64*1024 {
		w.add(string(w.partial))
		w.partial = nil
	}
	return len(p), nil
}

func (w *tailWriter) add(line string) {
	line = Scrub(strings.TrimRight(line, "\r"), w.password)
	w.logger.Debug("client tool output", "tool", w.tool, "line", line)
	if w.onLine != nil {
		w.onLine(line)
	}
	w.lines = append(w.lines, line)
	if len(w.lines) > w.max {
		w.lines = w.lines[len(w.lines)-w.max:]
	}
}

func (w *tailWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.partial) > 0 {
		w.add(string(w.partial))
		w.partial = nil
	}
}

func (w *tailWriter) tail() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.lines...)
}
