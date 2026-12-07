package pgtool

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"
)

// The test binary doubles as the helper program: invoked with
// -test.run=TestHelperProcess -- <mode>, it acts out the mode and exits.
func helper(mode string, args ...string) Command {
	return Command{
		Path: os.Args[0],
		Args: append([]string{"-test.run=^TestHelperProcess$", "--", mode}, args...),
	}
}

func TestHelperProcess(_ *testing.T) {
	i := 0
	for i < len(os.Args) && os.Args[i] != "--" {
		i++
	}
	if i >= len(os.Args)-1 {
		return // not invoked as the helper
	}
	args := os.Args[i+1:]
	switch args[0] {
	case "env":
		for _, e := range os.Environ() {
			fmt.Println(e)
		}
	case "fail":
		for n := 1; n <= 30; n++ {
			fmt.Fprintf(os.Stderr, "line %d password=%s\n", n, os.Getenv("PGPASSWORD"))
		}
		fmt.Fprint(os.Stderr, "last line without newline")
		os.Exit(3)
	case "cat":
		_, _ = io.Copy(os.Stdout, os.Stdin)
	case "sleep":
		fmt.Fprintln(os.Stderr, "sleeping")
		time.Sleep(time.Hour)
	}
	os.Exit(0)
}

func TestEnvironmentIsBuiltFromScratch(t *testing.T) {
	t.Setenv("PGL_DATABASE_URL", "postgres://u:leak@h/db")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "aws-leak")
	t.Setenv("PGHOST", "stray-host")
	var out bytes.Buffer
	c := helper("env")
	c.Stdout = &out
	c.SecretEnv = []string{"PGPASSWORD=pw-marker"}
	if err := Run(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	env := strings.Split(strings.TrimSpace(strings.ReplaceAll(out.String(), "\r", "")), "\n")
	got := map[string]string{}
	for _, e := range env {
		k, v, _ := strings.Cut(e, "=")
		got[strings.ToUpper(k)] = v
		if strings.HasPrefix(strings.ToUpper(k), "PGL_") || strings.HasPrefix(strings.ToUpper(k), "AWS_") {
			t.Errorf("child environment contains %s", k)
		}
	}
	if _, ok := got["PGHOST"]; ok {
		t.Error("child environment inherits PGHOST")
	}
	for k, want := range map[string]string{"PGPASSWORD": "pw-marker", "LC_MESSAGES": "C", "PGAPPNAME": "pg-lifeboat"} {
		if got[k] != want {
			t.Errorf("%s = %q, want %q", k, got[k], want)
		}
	}
	for _, k := range []string{"PATH", "HOME"} {
		if _, ok := got[k]; !ok {
			t.Errorf("%s missing from the child environment", k)
		}
	}
}

func TestExitErrorCarriesStatusAndScrubbedTail(t *testing.T) {
	t.Parallel()
	const password = "pw-s3cr3t"
	var logs bytes.Buffer
	c := helper("fail")
	c.Password = password
	c.SecretEnv = []string{"PGPASSWORD=" + password}
	c.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	var seen []string
	c.OnStderrLine = func(line string) { seen = append(seen, line) }
	err := Run(context.Background(), c)
	if len(seen) != 31 || seen[0] != "line 1 password=[redacted]" || seen[30] != "last line without newline" {
		t.Errorf("OnStderrLine saw %d lines: %q", len(seen), seen)
	}
	var exitErr *ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("error %v (%T) is not an *ExitError", err, err)
	}
	if exitErr.Status != 3 {
		t.Errorf("status = %d, want 3", exitErr.Status)
	}
	if len(exitErr.Stderr) != TailLines {
		t.Fatalf("tail has %d lines, want %d: %q", len(exitErr.Stderr), TailLines, exitErr.Stderr)
	}
	if exitErr.Stderr[0] != "line 12 password=[redacted]" || exitErr.Stderr[TailLines-1] != "last line without newline" {
		t.Errorf("tail = %q", exitErr.Stderr)
	}
	if !strings.Contains(err.Error(), "exited with status 3") {
		t.Errorf("error %q lacks the status", err)
	}
	if strings.Contains(err.Error(), password) || strings.Contains(logs.String(), password) {
		t.Error("the password was not scrubbed")
	}
	if !strings.Contains(logs.String(), "line 1 password=[redacted]") {
		t.Errorf("stderr lines not logged at debug: %s", logs.String())
	}
}

func TestStreams(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	c := helper("cat")
	c.Stdin = strings.NewReader("hello through the tool")
	c.Stdout = &out
	if err := Run(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if out.String() != "hello through the tool" {
		t.Errorf("stdout = %q", out.String())
	}
}

func TestCancellationEndsTheChild(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	c := helper("sleep")
	c.KillDelay = 2 * time.Second
	start := time.Now()
	err := Run(ctx, c)
	if !errors.Is(err, ErrInterrupted) {
		t.Errorf("error = %v, want interrupted", err)
	}
	// Run returns only after the child has been waited for, so the child
	// has ended by now; it must not have taken the hour it sleeps for.
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("cancellation took %s", elapsed)
	}
}

func TestMissingExecutable(t *testing.T) {
	t.Parallel()
	err := Run(context.Background(), Command{Path: "/does/not/exist/pg_dump", Password: "x"})
	if err == nil || !strings.Contains(err.Error(), "pg_dump") {
		t.Errorf("error = %v", err)
	}
}
