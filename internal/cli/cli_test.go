package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tosinshada/pg-lifeboat/internal/config"
	"github.com/tosinshada/pg-lifeboat/internal/pgclient"
	"github.com/tosinshada/pg-lifeboat/internal/pgserver"
)

type result struct {
	code   int
	stdout string
	stderr string
}

func run(ctx context.Context, t *testing.T, vars map[string]string, d Discoverer, args ...string) result {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Run(ctx, Options{
		Args: args,
		Env: func(name string) (string, bool) {
			v, ok := vars[name]
			return v, ok
		},
		Stdout:     &stdout,
		Stderr:     &stderr,
		Discoverer: d,
	})
	return result{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

func TestUsageErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"no arguments", nil, "no command given"},
		{"unknown command", []string{"frobnicate"}, `unknown command "frobnicate"`},
		{"unknown flag", []string{"--bogus"}, "unknown flag: --bogus"},
		{"unknown subcommand flag", []string{"check", "--bogus"}, "unknown flag: --bogus"},
		{"extra argument", []string{"version", "extra"}, `unknown command "extra"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := run(context.Background(), t, nil, nil, tt.args...)
			if r.code != ExitUsage {
				t.Errorf("exit code = %d, want %d", r.code, ExitUsage)
			}
			if !strings.Contains(r.stderr, tt.want) {
				t.Errorf("stderr %q does not contain %q", r.stderr, tt.want)
			}
			if !strings.Contains(r.stderr, "Usage:") {
				t.Errorf("stderr does not contain usage help: %q", r.stderr)
			}
			if r.stdout != "" {
				t.Errorf("stdout = %q, want empty", r.stdout)
			}
		})
	}
}

func TestNoArgumentsListsCommands(t *testing.T) {
	t.Parallel()
	r := run(context.Background(), t, nil, nil)
	for _, cmd := range []string{"backup", "check", "list", "prune", "restore", "schedule", "version"} {
		if !strings.Contains(r.stderr, cmd) {
			t.Errorf("usage %q does not list %s", r.stderr, cmd)
		}
	}
}

func TestVersionWithoutConfiguration(t *testing.T) {
	t.Parallel()
	r := run(context.Background(), t, map[string]string{}, nil, "version")
	if r.code != ExitOK {
		t.Fatalf("exit code = %d, stderr %q", r.code, r.stderr)
	}
	if r.stdout != "pg-lifeboat dev\n" {
		t.Errorf("stdout = %q", r.stdout)
	}
	if r.stderr != "" {
		t.Errorf("stderr = %q, want empty", r.stderr)
	}
}

func TestInvalidConfigurationExitsWithUsageCode(t *testing.T) {
	t.Parallel()
	d := &fakeDiscoverer{}
	r := run(context.Background(), t, map[string]string{}, d, "check")
	if r.code != ExitUsage {
		t.Errorf("exit code = %d, want %d", r.code, ExitUsage)
	}
	if !strings.Contains(r.stderr, "PGL_DATABASE_URL") {
		t.Errorf("stderr %q does not name PGL_DATABASE_URL", r.stderr)
	}
	if d.connects != 0 {
		t.Error("a connection was attempted despite invalid configuration")
	}

	r = run(context.Background(), t, map[string]string{
		config.EnvDatabaseURL:    "postgres://u@h/db",
		config.EnvLogLevel:       "loud",
		config.EnvConnectTimeout: "soon",
	}, d, "check")
	if r.code != ExitUsage || !strings.Contains(r.stderr, "PGL_LOG_LEVEL") || !strings.Contains(r.stderr, "PGL_CONNECT_TIMEOUT") {
		t.Errorf("exit %d, stderr %q", r.code, r.stderr)
	}
	if d.connects != 0 {
		t.Error("a connection was attempted despite invalid configuration")
	}
}

func TestLogging(t *testing.T) {
	t.Parallel()

	t.Run("JSON lines carry time, level and message", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		logger := NewLogger(&buf, -4, config.LogFormatJSON)
		logger.Debug("one", "k", "v")
		logger.Info("two")
		logger.Error("three", "error", "boom")
		lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
		if len(lines) != 3 {
			t.Fatalf("got %d lines: %q", len(lines), buf.String())
		}
		for _, line := range lines {
			var obj map[string]any
			if err := json.Unmarshal([]byte(line), &obj); err != nil {
				t.Fatalf("line %q is not JSON: %v", line, err)
			}
			for _, key := range []string{"time", "level", "msg"} {
				if _, ok := obj[key]; !ok {
					t.Errorf("line %q lacks %q", line, key)
				}
			}
		}
	})

	t.Run("text lines carry time, level and message", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		NewLogger(&buf, 0, config.LogFormatText).Info("hello")
		line := buf.String()
		for _, key := range []string{"time=", "level=INFO", "msg=hello"} {
			if !strings.Contains(line, key) {
				t.Errorf("line %q lacks %q", line, key)
			}
		}
	})

	t.Run("error level suppresses info lines", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		logger := NewLogger(&buf, 8, config.LogFormatText)
		logger.Info("hidden")
		logger.Warn("hidden too")
		if buf.Len() != 0 {
			t.Errorf("got output %q", buf.String())
		}
	})
}

// fakeDiscoverer serves a fixed version and listing.
type fakeDiscoverer struct {
	version   pgserver.Version
	listing   []pgserver.Database
	passwords bool
	err       error
	connects  int
	closed    bool
}

func (f *fakeDiscoverer) Connect(context.Context, config.Connection, time.Duration) (Session, error) {
	f.connects++
	if f.err != nil {
		return nil, f.err
	}
	return f, nil
}

func (f *fakeDiscoverer) Version(context.Context) (pgserver.Version, error) { return f.version, nil }
func (f *fakeDiscoverer) Databases(context.Context) ([]pgserver.Database, error) {
	return f.listing, nil
}
func (f *fakeDiscoverer) RolePasswordsReadable(context.Context) (bool, error) {
	return f.passwords, nil
}
func (f *fakeDiscoverer) Close(context.Context) error { f.closed = true; return nil }

// fakeToolTree creates executable stand-ins for every supported major.
func fakeToolTree(t *testing.T, majors ...int) string {
	t.Helper()
	root := t.TempDir()
	suffix := ""
	if runtime.GOOS == "windows" {
		suffix = ".exe"
	}
	for _, major := range majors {
		dir := filepath.Join(root, strconv.Itoa(major), "bin")
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
		for _, name := range pgclient.ToolNames {
			if err := os.WriteFile(filepath.Join(dir, name+suffix), []byte("#!/bin/sh\n"), 0o755); err != nil { //nolint:gosec // test executables
				t.Fatal(err)
			}
		}
	}
	return root
}

func TestCheckReport(t *testing.T) {
	t.Parallel()
	root := fakeToolTree(t, 16, 17)
	d := &fakeDiscoverer{
		version: pgserver.Version{Num: 170012, Full: "17.12", Major: 17},
		listing: []pgserver.Database{
			{Name: "app", Owner: "app_owner", Encoding: "UTF8", Collate: "en_US.UTF-8", CType: "en_US.UTF-8", AllowConn: true},
			{Name: "postgres", Owner: "postgres", Encoding: "UTF8", Collate: "C", CType: "C", AllowConn: true},
			{Name: "template0", Owner: "postgres", Encoding: "UTF8", Collate: "C", CType: "C", IsTemplate: true},
			{Name: "template1", Owner: "postgres", Encoding: "UTF8", Collate: "C", CType: "C", IsTemplate: true, AllowConn: true},
		},
	}
	const password = "s3cr3t-marker"
	r := run(context.Background(), t, map[string]string{
		config.EnvDatabaseURL:    "postgres://backup:" + password + "@db.example.com:5432/postgres?sslmode=disable",
		config.EnvPGClientRoot:   root,
		config.EnvLogLevel:       "debug",
		config.EnvServerName:     "prod-main",
		config.EnvLogFormat:      "json",
		config.EnvConnectTimeout: "5s",
	}, d, "check")
	if r.code != ExitOK {
		t.Fatalf("exit code = %d, stderr %q", r.code, r.stderr)
	}
	if !d.closed {
		t.Error("session was not closed")
	}

	dir := filepath.Join(root, "17", "bin")
	suffix := ""
	if runtime.GOOS == "windows" {
		suffix = ".exe"
	}
	want := "" +
		"Server:          prod-main\n" +
		"Connection:      backup@db.example.com:5432/postgres?sslmode=disable\n" +
		"Server version:  17.12 (major 17)\n" +
		"Client tools:    PostgreSQL 17 in " + dir + "\n" +
		"  pg_dump        " + filepath.Join(dir, "pg_dump"+suffix) + "\n" +
		"  pg_dumpall     " + filepath.Join(dir, "pg_dumpall"+suffix) + "\n" +
		"  pg_restore     " + filepath.Join(dir, "pg_restore"+suffix) + "\n" +
		"  psql           " + filepath.Join(dir, "psql"+suffix) + "\n" +
		"Role passwords:  not readable; the roles file will not include them\n" +
		"\n" +
		"Databases selected (2):\n" +
		"  NAME      OWNER      ENCODING  COLLATION    CTYPE\n" +
		"  app       app_owner  UTF8      en_US.UTF-8  en_US.UTF-8\n" +
		"  postgres  postgres   UTF8      C            C\n" +
		"\n" +
		"Storage: not configured (PGL_S3_BUCKET is not set)\n" +
		"\n" +
		"Backup settings:\n" +
		"  Schedule:    not set; the schedule command needs PGL_SCHEDULE\n" +
		"  Retention:   off\n" +
		"  Heartbeat:   not set\n" +
		"  Encryption:  off; backups are not encrypted\n"
	if r.stdout != want {
		t.Errorf("stdout:\n%s\nwant:\n%s", r.stdout, want)
	}

	// Logs go to stderr only, as JSON, and never carry the password.
	for _, line := range strings.Split(strings.TrimSpace(r.stderr), "\n") {
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Errorf("stderr line %q is not JSON", line)
		}
	}
	if strings.Contains(r.stdout+r.stderr, password) {
		t.Error("output contains the password")
	}
	if !strings.Contains(r.stderr, "check passed") {
		t.Errorf("stderr %q lacks the completion log line", r.stderr)
	}
}

func TestCheckLevelFiltering(t *testing.T) {
	t.Parallel()
	d := &fakeDiscoverer{
		version: pgserver.Version{Num: 160004, Full: "16.4", Major: 16},
		listing: []pgserver.Database{{Name: "app", AllowConn: true}},
	}
	r := run(context.Background(), t, map[string]string{
		config.EnvDatabaseURL:  "postgres://u:p@h/db",
		config.EnvPGClientRoot: fakeToolTree(t, 16),
		config.EnvLogLevel:     "error",
	}, d, "check")
	if r.code != ExitOK {
		t.Fatalf("exit code = %d, stderr %q", r.code, r.stderr)
	}
	if r.stderr != "" {
		t.Errorf("stderr = %q, want no log lines", r.stderr)
	}
}

func TestCheckRuntimeFailures(t *testing.T) {
	t.Parallel()
	listing := []pgserver.Database{{Name: "app", AllowConn: true}}
	tests := []struct {
		name string
		d    *fakeDiscoverer
		vars map[string]string
		want string
	}{
		{
			name: "unsupported server version",
			d:    &fakeDiscoverer{version: pgserver.Version{Num: 130022, Full: "13.22", Major: 13}, listing: listing},
			want: "PostgreSQL 13 is not supported",
		},
		{
			name: "missing named database",
			d:    &fakeDiscoverer{version: pgserver.Version{Num: 170000, Full: "17.0", Major: 17}, listing: listing},
			vars: map[string]string{config.EnvDatabases: "app,ghost"},
			want: "ghost does not exist",
		},
		{
			name: "connection failure",
			d:    &fakeDiscoverer{err: errors.New("connecting to h:5432 as user \"u\": connection refused")},
			want: "connection refused",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			vars := map[string]string{
				config.EnvDatabaseURL:  "postgres://u:p@h/db",
				config.EnvPGClientRoot: fakeToolTree(t, 17),
			}
			for k, v := range tt.vars {
				vars[k] = v
			}
			r := run(context.Background(), t, vars, tt.d, "check")
			if r.code != ExitFailure {
				t.Errorf("exit code = %d, want %d", r.code, ExitFailure)
			}
			if !strings.Contains(r.stderr, tt.want) {
				t.Errorf("stderr %q does not contain %q", r.stderr, tt.want)
			}
			if r.stdout != "" {
				t.Errorf("stdout = %q, want empty", r.stdout)
			}
		})
	}
}

// listen returns a port whose listener accepts connections and never
// answers, so a connection attempt blocks in the handshake.
func blackhole(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = c.Close() })
		}
	}()
	return l.Addr().(*net.TCPAddr).Port
}

func TestCancellationDuringConnect(t *testing.T) {
	t.Parallel()
	port := blackhole(t)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)

	start := time.Now()
	r := run(ctx, t, map[string]string{
		config.EnvDatabaseURL:    "postgres://u:s3cr3t@127.0.0.1:" + strconv.Itoa(port) + "/db?sslmode=disable",
		config.EnvConnectTimeout: "30s",
		config.EnvPGClientRoot:   "/nonexistent",
	}, nil, "check")
	elapsed := time.Since(start)

	if elapsed > 10*time.Second {
		t.Errorf("returned after %s; cancellation did not stop the connect", elapsed)
	}
	if r.code == ExitOK {
		t.Error("exit code = 0, want non-zero")
	}
	if !strings.Contains(r.stderr, "interrupted") {
		t.Errorf("stderr %q does not report the interruption", r.stderr)
	}
	if strings.Contains(r.stderr, "s3cr3t") {
		t.Error("stderr contains the password")
	}
}

func TestConnectionFailureDoesNotLeakPassword(t *testing.T) {
	t.Parallel()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()

	r := run(context.Background(), t, map[string]string{
		config.EnvDatabaseURL: "postgres://backup:s3cr3t@127.0.0.1:" + strconv.Itoa(port) + "/db?sslmode=disable",
		config.EnvLogLevel:    "debug",
	}, nil, "check")
	if r.code != ExitFailure {
		t.Errorf("exit code = %d, want %d; stderr %q", r.code, ExitFailure, r.stderr)
	}
	if !strings.Contains(r.stderr, "127.0.0.1:"+strconv.Itoa(port)) {
		t.Errorf("stderr %q does not name the host and port", r.stderr)
	}
	if strings.Contains(r.stdout+r.stderr, "s3cr3t") {
		t.Errorf("output contains the password: %q", r.stderr)
	}
}
