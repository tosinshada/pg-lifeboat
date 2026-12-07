package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tosinshada/pg-lifeboat/internal/config"
	"github.com/tosinshada/pg-lifeboat/internal/manifest"
	"github.com/tosinshada/pg-lifeboat/internal/pgserver"
	"github.com/tosinshada/pg-lifeboat/internal/pgtool"
	"github.com/tosinshada/pg-lifeboat/internal/restore"
	"github.com/tosinshada/pg-lifeboat/internal/storage"
	"github.com/tosinshada/pg-lifeboat/internal/storage/storagetest"
	"github.com/tosinshada/pg-lifeboat/internal/stream"
)

const targetPassword = "tgt-s3cr3t"

// fakeRestoreTarget is an empty PostgreSQL 17 server.
type fakeRestoreTarget struct {
	mu        sync.Mutex
	connected []string
}

func (f *fakeRestoreTarget) Connect(_ context.Context, conn config.Connection, _ time.Duration) (restore.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.connected = append(f.connected, conn.Host())
	return fakeRestoreSession{}, nil
}

func (f *fakeRestoreTarget) ConnectDatabase(context.Context, config.Connection, string, time.Duration) (restore.DatabaseSession, error) {
	return fakeRestoreSession{}, nil
}

type fakeRestoreSession struct{}

func (fakeRestoreSession) Version(context.Context) (pgserver.Version, error) {
	return pgserver.Version{Major: 17, Num: 170012, Full: "17.12"}, nil
}

func (fakeRestoreSession) Databases(context.Context) ([]pgserver.Database, error) {
	return []pgserver.Database{{Name: "postgres", AllowConn: true}}, nil
}
func (fakeRestoreSession) RoleNames(context.Context) ([]string, error) {
	return []string{"postgres", "o"}, nil
}
func (fakeRestoreSession) CurrentDatabase(context.Context) (string, error) { return "postgres", nil }
func (fakeRestoreSession) SessionUser(context.Context) (string, error)     { return "restorer", nil }
func (fakeRestoreSession) CreateDatabase(context.Context, pgserver.DatabaseSpec, bool) error {
	return nil
}
func (fakeRestoreSession) DropDatabase(context.Context, string) error { return nil }
func (fakeRestoreSession) IsEmpty(context.Context) (bool, error)      { return true, nil }
func (fakeRestoreSession) Close(context.Context) error                { return nil }

// storeRestorableSet writes a complete set holding the named databases.
func storeRestorableSet(t *testing.T, st *storagetest.Memory, names ...string) {
	t.Helper()
	l := storage.Layout{Prefix: "pg", Server: "prod-main"}
	id := "2026-12-07T020000Z"
	put := func(key string, content []byte) (int64, string) {
		var buf bytes.Buffer
		w, err := stream.NewWriter(&buf, 3, stream.Identity{})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(content)
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		st.SetObject(l.Key(id, key), buf.Bytes())
		return w.Digest().Bytes(), w.Digest().SHA256()
	}
	yes := true
	n, sum := put(storage.GlobalsName, []byte("CREATE ROLE o;\nCREATE ROLE newbie;\n"+
		"CREATE ROLE restorer;\nALTER ROLE restorer WITH LOGIN PASSWORD 'source-pw';\n"))
	m := &manifest.Manifest{
		FormatVersion: 1, SetID: id, Status: manifest.StatusComplete,
		Server:  manifest.Server{Name: "prod-main", Version: "17.12", VersionNum: 170012},
		Globals: manifest.Globals{Status: manifest.EntryOK, Key: storage.GlobalsName, Bytes: n, SHA256: sum, RolePasswords: &yes},
	}
	for _, name := range names {
		key := storage.DatabaseKey(name)
		n, sum := put(key, []byte("PGDMP "+name+"\n"))
		m.Databases = append(m.Databases, manifest.Database{Name: name, Status: manifest.EntryOK, Key: key, Bytes: n, SHA256: sum,
			Owner: "o", Encoding: "UTF8", Collate: "C", CType: "C", LocaleProvider: "libc"})
	}
	data, err := manifest.Encode(m)
	if err != nil {
		t.Fatal(err)
	}
	st.SetObject(l.Key(id, storage.ManifestName), data)
}

func restoreHarness(t *testing.T, failing ...string) (*harness, *fakeRestoreTarget) {
	t.Helper()
	h := newHarness(t)
	h.vars[config.EnvDatabaseURL] = "postgres://restorer:" + targetPassword + "@source.example.com:5432/postgres?sslmode=disable"
	target := &fakeRestoreTarget{}
	h.target = target
	storeRestorableSet(t, h.store, "a", "b")
	h.tools = func(_ context.Context, c pgtool.Command) error {
		input, err := io.ReadAll(c.Stdin)
		if err != nil {
			return err
		}
		for _, f := range failing {
			if strings.Contains(string(input), "PGDMP "+f) {
				return &pgtool.ExitError{Tool: "pg_restore", Status: 1, Stderr: []string{"pg_restore: warning: errors ignored on restore: 1"}}
			}
		}
		return nil
	}
	return h, target
}

func TestRestoreExitCodes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		failing []string
		code    int
		stdout  []string
	}{
		{name: "everything restored", code: ExitOK, stdout: []string{"Databases (2 of 2 restored):", "  a       a       restored"}},
		{name: "some restored", failing: []string{"b"}, code: ExitPartial,
			stdout: []string{"Databases (1 of 2 restored):", "  b       b       failed", "Failures:\n  b: pg_restore reported errors (exit status 1)"}},
		{name: "none restored", failing: []string{"a", "b"}, code: ExitFailure, stdout: []string{"Databases (0 of 2 restored):"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h, _ := restoreHarness(t, tt.failing...)
			r := h.run(context.Background(), "restore")
			if r.code != tt.code {
				t.Errorf("exit %d, want %d\nstderr: %s", r.code, tt.code, r.stderr)
			}
			for _, w := range tt.stdout {
				if !strings.Contains(r.stdout, w) {
					t.Errorf("summary lacks %q:\n%s", w, r.stdout)
				}
			}
			if !strings.HasPrefix(r.stdout, "Backup set:  2026-12-07T020000Z (complete, server prod-main, PostgreSQL 17.12)\n") {
				t.Errorf("summary does not name the set:\n%s", r.stdout)
			}
		})
	}
}

func TestRestoreRefused(t *testing.T) {
	t.Parallel()
	h, _ := restoreHarness(t)
	r := h.run(context.Background(), "restore", "--databases", "ghost")
	if r.code != ExitFailure || !strings.Contains(r.stderr, "ghost") || r.stdout != "" {
		t.Errorf("exit %d, stdout %q, stderr %s", r.code, r.stdout, r.stderr)
	}
}

func TestRestoreFlagValidation(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"--rename", "app"}, "use the form old:new"},
		{[]string{"--set", "yesterday"}, "invalid --set"},
		{[]string{"--databases", ","}, "--databases is empty"},
		{[]string{"--databases", "all,app"}, "cannot be combined"},
		{[]string{"--frobnicate"}, "unknown flag"},
		{[]string{"--globals=all"}, `invalid --globals value "all": use missing`},
		{[]string{"--globals=all"}, "or replace"},
		{[]string{"--globals="}, `invalid --globals value ""`},
		{[]string{"--globals", "replace"}, `unexpected argument "replace": write --globals=replace, with an equals sign`},
		{[]string{"--globals", "missing"}, "write --globals=missing"},
		{[]string{"stray"}, `unknown command "stray"`},
	} {
		h, target := restoreHarness(t)
		r := h.run(context.Background(), append([]string{"restore"}, tt.args...)...)
		if r.code != ExitUsage || !strings.Contains(r.stderr, tt.want) {
			t.Errorf("%v: exit %d, stderr %q", tt.args, r.code, r.stderr)
		}
		if len(target.connected) != 0 {
			t.Errorf("%v: connected to the target", tt.args)
		}
	}
}

func TestRestoreTarget(t *testing.T) {
	t.Parallel()
	flagURL := "postgres://restorer:" + targetPassword + "@flag.example.com:5432/postgres?sslmode=disable"
	envURL := "postgres://restorer:" + targetPassword + "@env.example.com:5432/postgres?sslmode=disable"

	t.Run("target from flag", func(t *testing.T) {
		t.Parallel()
		h, target := restoreHarness(t)
		h.vars[config.EnvRestoreTargetURL] = envURL
		r := h.run(context.Background(), "restore", "--target-url", flagURL)
		if r.code != ExitOK {
			t.Fatalf("exit %d: %s", r.code, r.stderr)
		}
		if fmt.Sprint(target.connected) != "[flag.example.com]" {
			t.Errorf("connected to %v, want flag.example.com", target.connected)
		}
		if !strings.Contains(r.stdout, "Target:      restorer@flag.example.com:5432/postgres") {
			t.Errorf("summary does not name the target:\n%s", r.stdout)
		}
		noTargetPassword(t, r)
	})

	t.Run("target from environment without a source", func(t *testing.T) {
		t.Parallel()
		h, target := restoreHarness(t)
		delete(h.vars, config.EnvDatabaseURL)
		h.vars[config.EnvRestoreTargetURL] = envURL
		r := h.run(context.Background(), "restore")
		if r.code != ExitOK || fmt.Sprint(target.connected) != "[env.example.com]" {
			t.Errorf("exit %d, connected %v: %s", r.code, target.connected, r.stderr)
		}
		noTargetPassword(t, r)
	})

	t.Run("same server", func(t *testing.T) {
		t.Parallel()
		h, target := restoreHarness(t)
		r := h.run(context.Background(), "restore")
		if r.code != ExitOK || fmt.Sprint(target.connected) != "[source.example.com]" {
			t.Errorf("exit %d, connected %v: %s", r.code, target.connected, r.stderr)
		}
		noTargetPassword(t, r)
	})
}

func noTargetPassword(t *testing.T, r result) {
	t.Helper()
	if !strings.Contains(r.stderr, "level=DEBUG") {
		t.Errorf("the test does not run at debug level:\n%s", r.stderr)
	}
	if strings.Contains(r.stdout+r.stderr, targetPassword) {
		t.Errorf("output contains the target password:\n%s\n%s", r.stdout, r.stderr)
	}
}

func TestRestoreInterrupted(t *testing.T) {
	t.Parallel()
	h, _ := restoreHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.tools = func(ctx context.Context, c pgtool.Command) error {
		input, _ := io.ReadAll(c.Stdin)
		if strings.Contains(string(input), "PGDMP b") {
			cancel()
			<-ctx.Done()
			return fmt.Errorf("pg_restore: %w", pgtool.ErrInterrupted)
		}
		return nil
	}
	r := h.run(ctx, "restore")
	if r.code == ExitOK || !strings.Contains(r.stderr, "restoring database b; it is not finished") ||
		!strings.Contains(r.stdout, "  b       b       not finished") {
		t.Errorf("exit %d\nstdout %s\nstderr %s", r.code, r.stdout, r.stderr)
	}
}
