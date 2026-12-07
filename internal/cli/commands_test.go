package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tosinshada/pg-lifeboat/internal/config"
	"github.com/tosinshada/pg-lifeboat/internal/manifest"
	"github.com/tosinshada/pg-lifeboat/internal/pgserver"
	"github.com/tosinshada/pg-lifeboat/internal/pgtool"
	"github.com/tosinshada/pg-lifeboat/internal/restore"
	"github.com/tosinshada/pg-lifeboat/internal/storage"
	"github.com/tosinshada/pg-lifeboat/internal/storage/storagetest"
)

const cmdPassword = "cmd-s3cr3t"

// harness runs commands against fakes.
type harness struct {
	t     *testing.T
	vars  map[string]string
	disc  *fakeDiscoverer
	store *storagetest.Memory
	// failDB makes pg_dump fail for these databases; blockDB blocks it until
	// cancellation and calls onBlock.
	failDB   map[string]bool
	blockDB  string
	onBlock  func()
	storeErr error
	target   restore.Connector
	// tools overrides runTool when set.
	tools func(ctx context.Context, c pgtool.Command) error
	// onDump is called as pg_dump starts for a database.
	onDump func(db string)
	// clock replaces the fixed time when set.
	clock *fakeClock
}

func newHarness(t *testing.T, dbs ...string) *harness {
	t.Helper()
	var listing []pgserver.Database
	for _, n := range dbs {
		listing = append(listing, pgserver.Database{Name: n, Owner: "o", Encoding: "UTF8", Collate: "C", CType: "C", LocaleProvider: "libc", AllowConn: true})
	}
	return &harness{
		t: t,
		vars: map[string]string{
			config.EnvDatabaseURL:  "postgres://backup:" + cmdPassword + "@db.example.com:5432/postgres?sslmode=disable",
			config.EnvServerName:   "prod-main",
			config.EnvS3Bucket:     "memory",
			config.EnvS3Prefix:     "pg",
			config.EnvPGClientRoot: fakeToolTree(t, 17),
			config.EnvLogLevel:     "debug",
		},
		disc:   &fakeDiscoverer{version: pgserver.Version{Num: 170012, Full: "17.12", Major: 17}, listing: listing, passwords: true},
		store:  storagetest.NewMemory(),
		failDB: map[string]bool{},
	}
}

func (h *harness) runTool(ctx context.Context, c pgtool.Command) error {
	if h.tools != nil {
		return h.tools(ctx, c)
	}
	tool := strings.TrimSuffix(filepath.Base(c.Path), ".exe")
	if len(c.Args) == 1 && c.Args[0] == "--version" {
		_, err := fmt.Fprintf(c.Stdout, "%s (PostgreSQL) 17.12\n", tool)
		return err
	}
	if tool == "pg_dumpall" {
		_, err := io.WriteString(c.Stdout, "CREATE ROLE o;\n")
		return err
	}
	db := ""
	for _, a := range c.Args {
		if rest, ok := strings.CutPrefix(a, "--dbname=dbname='"); ok {
			db, _, _ = strings.Cut(rest, "'")
		}
	}
	if h.onDump != nil {
		h.onDump(db)
	}
	_, _ = c.Stdout.Write(bytes.Repeat([]byte("data "+db), 100))
	if db == h.blockDB {
		h.onBlock()
		<-ctx.Done()
		return fmt.Errorf("pg_dump: %w", pgtool.ErrInterrupted)
	}
	if h.failDB[db] {
		return &pgtool.ExitError{Tool: "pg_dump", Status: 1, Stderr: []string{"pg_dump: error: connection to server failed"}}
	}
	return nil
}

func (h *harness) run(ctx context.Context, args ...string) result {
	h.t.Helper()
	var stdout, stderr bytes.Buffer
	now := func() time.Time { return time.Date(2026, 12, 7, 2, 0, 0, 0, time.UTC) }
	var after func(time.Duration) <-chan time.Time
	if h.clock != nil {
		now, after = h.clock.Now, h.clock.After
	}
	code := Run(ctx, Options{
		Args:       args,
		Env:        func(k string) (string, bool) { v, ok := h.vars[k]; return v, ok },
		Stdout:     &stdout,
		Stderr:     &stderr,
		Discoverer: h.disc,
		OpenStore: func(context.Context, config.Storage) (storage.Store, error) {
			if h.storeErr != nil {
				return nil, h.storeErr
			}
			return h.store, nil
		},
		RunTool: h.runTool,
		Target:  h.target,
		Now:     now,
		After:   after,
	})
	return result{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

func noPassword(t *testing.T, r result) {
	t.Helper()
	if strings.Contains(r.stdout+r.stderr, cmdPassword) {
		t.Errorf("output contains the password:\n%s\n%s", r.stdout, r.stderr)
	}
}

func TestBackupStorageNotConfigured(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "app")
	delete(h.vars, config.EnvS3Bucket)
	r := h.run(context.Background(), "backup")
	if r.code != ExitUsage || !strings.Contains(r.stderr, "PGL_S3_BUCKET is required") {
		t.Errorf("exit %d, stderr %q", r.code, r.stderr)
	}
	if h.disc.connects != 0 {
		t.Error("connected despite invalid configuration")
	}
}

func TestBackupExitCodes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		fail     []string
		failPut  bool
		code     int
		stdout   []string
		stderr   string
		manifest bool
	}{
		{name: "complete", code: ExitOK, stdout: []string{"Status:      complete", "Databases (3 of 3 stored)"}, manifest: true},
		{name: "partial", fail: []string{"b"}, code: ExitPartial,
			stdout: []string{"Status:      partial", "  b     failed  -", "Failures:\n  b: pg_dump exited with status 1"},
			stderr: "1 of 3 databases failed (b)", manifest: true},
		{name: "failed", fail: []string{"a", "b", "c"}, code: ExitFailure, stdout: []string{"Status:      failed"}, stderr: "no database was stored", manifest: true},
		{name: "manifest write fails", failPut: true, code: ExitFailure, stderr: "s3://memory/pg/prod-main/2026-12-07T020000Z/manifest.json"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, "a", "b", "c")
			for _, d := range tt.fail {
				h.failDB[d] = true
			}
			if tt.failPut {
				h.store.FailPut = func(string) error { return errors.New("access denied") }
			}
			r := h.run(context.Background(), "backup")
			if r.code != tt.code {
				t.Errorf("exit code = %d, want %d\nstderr: %s", r.code, tt.code, r.stderr)
			}
			for _, w := range tt.stdout {
				if !strings.Contains(r.stdout, w) {
					t.Errorf("stdout lacks %q:\n%s", w, r.stdout)
				}
			}
			if tt.stderr != "" && !strings.Contains(r.stderr, tt.stderr) {
				t.Errorf("stderr lacks %q:\n%s", tt.stderr, r.stderr)
			}
			// Standard output holds only the summary; logs go to standard
			// error.
			if strings.Contains(r.stdout, "level=") {
				t.Errorf("stdout contains log lines:\n%s", r.stdout)
			}
			if tt.failPut && r.stdout != "" {
				t.Errorf("stdout = %q, want nothing when the manifest was not written", r.stdout)
			}
			if tt.manifest && !strings.HasPrefix(r.stdout, "Backup set:  2026-12-07T020000Z\n") {
				t.Errorf("summary does not start with the set identifier:\n%s", r.stdout)
			}
			noPassword(t, r)
		})
	}
}

func TestBackupWithoutCredentials(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "a")
	h.storeErr = storage.ErrNoCredentials
	r := h.run(context.Background(), "backup")
	if r.code != ExitFailure || !strings.Contains(r.stderr, "no storage credentials were found") {
		t.Errorf("exit %d, stderr %q", r.code, r.stderr)
	}
}

func TestBackupInterrupted(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "a", "b", "c")
	ctx, cancel := context.WithCancel(context.Background())
	h.blockDB = "b"
	h.onBlock = cancel
	r := h.run(ctx, "backup")
	if r.code == ExitOK {
		t.Error("exit code 0 after an interruption")
	}
	calls := strings.Join(h.store.Calls(), "\n")
	if !strings.Contains(calls, "abort pg/prod-main/2026-12-07T020000Z/databases/b.dump.zst") {
		t.Errorf("no abort of the upload in progress:\n%s", calls)
	}
	if strings.Contains(calls, "manifest.json") {
		t.Errorf("a manifest was written:\n%s", calls)
	}
	if !strings.Contains(r.stderr, "interrupted") || !strings.Contains(r.stderr, "database=b") {
		t.Errorf("stderr does not name the unfinished database:\n%s", r.stderr)
	}
}

// putSet stores a manifest for a set.
func putSet(t *testing.T, store *storagetest.Memory, id, status string, dbs ...manifest.Database) {
	t.Helper()
	yes := true
	m := &manifest.Manifest{
		FormatVersion: 1, SetID: id, Status: status,
		StartedAt: time.Date(2026, 12, 7, 2, 0, 0, 0, time.UTC), FinishedAt: time.Date(2026, 12, 7, 2, 1, 0, 0, time.UTC),
		Server:    manifest.Server{Name: "prod-main", Version: "17.12", VersionNum: 170012},
		Tool:      manifest.Tool{Version: "test", PgDumpVersion: "17.12"},
		Globals:   manifest.Globals{Status: "ok", Key: storage.GlobalsName, Bytes: 100, RolePasswords: &yes},
		Databases: dbs,
	}
	data, err := manifest.Encode(m)
	if err != nil {
		t.Fatal(err)
	}
	store.SetObject((storage.Layout{Prefix: "pg", Server: "prod-main"}).Key(id, storage.ManifestName), data)
}

func okDB(name string, bytes int64) manifest.Database {
	return manifest.Database{Name: name, Status: "ok", Key: storage.DatabaseKey(name), Bytes: bytes, DurationSeconds: 1.5}
}

func TestListSets(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	// list needs no connection settings.
	delete(h.vars, config.EnvDatabaseURL)
	putSet(t, h.store, "2026-12-06T020000Z", "complete", okDB("a", 2048), okDB("b", 1024))
	putSet(t, h.store, "2026-12-07T020000Z", "partial", okDB("a", 2048), manifest.Database{Name: "b", Status: "failed", Error: "boom"})
	r := h.run(context.Background(), "list")
	if r.code != ExitOK {
		t.Fatalf("exit %d, stderr %s", r.code, r.stderr)
	}
	want := "Backup sets for server prod-main in s3://memory/pg/prod-main/:\n" +
		"  SET                 STATUS    DATABASES  SIZE     SERVER VERSION  ENCRYPTION\n" +
		"  2026-12-07T020000Z  partial   1/2        2.1 KiB  17.12           none\n" +
		"  2026-12-06T020000Z  complete  2/2        3.1 KiB  17.12           none\n"
	if r.stdout != want {
		t.Errorf("stdout:\n%s\nwant:\n%s", r.stdout, want)
	}
	if h.disc.connects != 0 {
		t.Error("list connected to a database server")
	}
	for _, c := range h.store.Calls() {
		if strings.HasPrefix(c, "put") || strings.HasPrefix(c, "create") {
			t.Errorf("list changed the bucket: %s", c)
		}
	}
}

func TestListNothingStored(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	r := h.run(context.Background(), "list")
	if r.code != ExitOK || !strings.Contains(r.stdout, "No backup sets were found for server prod-main") {
		t.Errorf("exit %d, stdout %q", r.code, r.stdout)
	}
}

func TestListRequiresServerNameWithoutConnection(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	delete(h.vars, config.EnvDatabaseURL)
	delete(h.vars, config.EnvServerName)
	r := h.run(context.Background(), "list")
	if r.code != ExitUsage || !strings.Contains(r.stderr, "PGL_SERVER_NAME") {
		t.Errorf("exit %d, stderr %q", r.code, r.stderr)
	}
}

func TestListSetDetails(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	putSet(t, h.store, "2026-12-07T020000Z", "partial", okDB("app", 1536), manifest.Database{Name: "b", Status: "failed", Error: "pg_dump exited with status 1"})
	h.store.SetObject("pg/prod-main/2026-12-08T020000Z/manifest.json", []byte(`{"format_version": 2}`))

	r := h.run(context.Background(), "list", "--set", "2026-12-07T020000Z")
	if r.code != ExitOK {
		t.Fatalf("exit %d, stderr %s", r.code, r.stderr)
	}
	for _, w := range []string{
		"Backup set:  2026-12-07T020000Z", "Status:      partial", "Roles file:  stored, 100 B, role passwords included",
		"Databases (1 of 2 stored, 1.6 KiB):", "  app   ok      1.5 KiB  1.5s", "  b     failed  -        -",
		"b: pg_dump exited with status 1",
	} {
		if !strings.Contains(r.stdout, w) {
			t.Errorf("details lack %q:\n%s", w, r.stdout)
		}
	}

	r = h.run(context.Background(), "list", "--set", "2026-01-01T000000Z")
	if r.code != ExitFailure || !strings.Contains(r.stderr, "backup set 2026-01-01T000000Z does not exist") {
		t.Errorf("unknown set: exit %d, stderr %q", r.code, r.stderr)
	}

	r = h.run(context.Background(), "list", "--set", "2026-12-08T020000Z")
	if r.code != ExitFailure || !strings.Contains(r.stderr, "format_version 2 is newer than the supported version 1") {
		t.Errorf("newer format: exit %d, stderr %q", r.code, r.stderr)
	}
}

func TestCheckStorage(t *testing.T) {
	t.Parallel()

	t.Run("reachable", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, "app")
		h.vars[config.EnvS3Endpoint] = "http://s3.example.com:8333"
		putSet(t, h.store, "2026-12-07T020000Z", "complete", okDB("app", 1))
		r := h.run(context.Background(), "check")
		if r.code != ExitOK {
			t.Fatalf("exit %d, stderr %s", r.code, r.stderr)
		}
		for _, w := range []string{
			"Storage:\n", "  Bucket:       memory\n", "  Endpoint:     http://s3.example.com:8333\n",
			"  Path:         s3://memory/pg/prod-main/\n", "  Backup sets:  1\n", "write permission is not verified",
			"Role passwords:  readable",
		} {
			if !strings.Contains(r.stdout, w) {
				t.Errorf("report lacks %q:\n%s", w, r.stdout)
			}
		}
		for _, c := range h.store.Calls() {
			if !strings.HasPrefix(c, "list ") {
				t.Errorf("check made a store call other than list: %s", c)
			}
		}
	})

	t.Run("unreachable", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, "app")
		h.store.FailList = errors.New(`listing s3://missing/pg/prod-main/: bucket "missing" does not exist`)
		r := h.run(context.Background(), "check")
		if r.code != ExitFailure || !strings.Contains(r.stderr, `bucket \"missing\" does not exist`) {
			t.Errorf("exit %d, stderr %q", r.code, r.stderr)
		}
		if r.stdout != "" {
			t.Errorf("stdout = %q", r.stdout)
		}
	})

	t.Run("not configured", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, "app")
		delete(h.vars, config.EnvS3Bucket)
		r := h.run(context.Background(), "check")
		if r.code != ExitOK || !strings.Contains(r.stdout, "Storage: not configured (PGL_S3_BUCKET is not set)") {
			t.Errorf("exit %d, stdout %q", r.code, r.stdout)
		}
		if len(h.store.Calls()) != 0 {
			t.Error("the store was used")
		}
	})
}
