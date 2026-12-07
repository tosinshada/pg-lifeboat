package backup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tosinshada/pg-lifeboat/internal/config"
	"github.com/tosinshada/pg-lifeboat/internal/manifest"
	"github.com/tosinshada/pg-lifeboat/internal/pgclient"
	"github.com/tosinshada/pg-lifeboat/internal/pgserver"
	"github.com/tosinshada/pg-lifeboat/internal/pgtool"
	"github.com/tosinshada/pg-lifeboat/internal/storage"
	"github.com/tosinshada/pg-lifeboat/internal/storage/storagetest"
	"github.com/tosinshada/pg-lifeboat/internal/stream"
)

const password = "s3cr3t-pw"

// toolTree creates stand-in client tools for major.
func toolTree(t *testing.T, major int) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, strconv.Itoa(major), "bin")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	suffix := ""
	if runtime.GOOS == "windows" {
		suffix = ".exe"
	}
	for _, n := range pgclient.ToolNames {
		if err := os.WriteFile(filepath.Join(dir, n+suffix), []byte("#!/bin/sh\n"), 0o755); err != nil { //nolint:gosec // test
			t.Fatal(err)
		}
	}
	return root
}

func loadConfig(t *testing.T, root string, extra map[string]string) *config.Config {
	t.Helper()
	vars := map[string]string{
		config.EnvDatabaseURL:  "postgres://backup:" + password + "@db.example.com:5432/postgres?sslmode=disable",
		config.EnvServerName:   "prod-main",
		config.EnvS3Bucket:     "memory",
		config.EnvS3Prefix:     "pg",
		config.EnvPGClientRoot: root,
	}
	for k, v := range extra {
		vars[k] = v
	}
	cfg, err := config.Load(func(k string) (string, bool) { v, ok := vars[k]; return v, ok }, config.ProfileBackup)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

type fakeSession struct {
	version   pgserver.Version
	listing   []pgserver.Database
	passwords bool
	err       error
}

func (f *fakeSession) Version(context.Context) (pgserver.Version, error) { return f.version, f.err }
func (f *fakeSession) Databases(context.Context) ([]pgserver.Database, error) {
	return f.listing, nil
}
func (f *fakeSession) RolePasswordsReadable(context.Context) (bool, error) { return f.passwords, nil }
func (f *fakeSession) Close(context.Context) error                         { return nil }

// behaviour of the fake pg_dump for one database.
type behaviour int

const (
	ok behaviour = iota
	failAfterWrite
	block
)

// fakeTools acts out the client tools.
type fakeTools struct {
	mu       sync.Mutex
	dbs      map[string]behaviour
	globals  error
	commands []pgtool.Command
	started  chan string
}

func dbOf(args []string) string {
	for _, a := range args {
		if rest, ok := strings.CutPrefix(a, "--dbname=dbname='"); ok {
			name, _, _ := strings.Cut(rest, "'")
			return name
		}
	}
	return ""
}

func (f *fakeTools) run(ctx context.Context, c pgtool.Command) error {
	f.mu.Lock()
	f.commands = append(f.commands, c)
	f.mu.Unlock()
	tool := strings.TrimSuffix(filepath.Base(c.Path), ".exe")
	if len(c.Args) == 1 && c.Args[0] == "--version" {
		_, err := fmt.Fprintf(c.Stdout, "%s (PostgreSQL) 17.12 (Debian 17.12-1.pgdg13+1)\n", tool)
		return err
	}
	switch tool {
	case "pg_dumpall":
		if f.globals != nil {
			return f.globals
		}
		_, err := io.WriteString(c.Stdout, "CREATE ROLE app_owner;\n")
		return err
	case "pg_dump":
		db := dbOf(c.Args)
		if f.started != nil {
			f.started <- db
		}
		payload := bytes.Repeat([]byte("dump of "+db+"\n"), 1000)
		switch f.dbs[db] {
		case failAfterWrite:
			_, _ = c.Stdout.Write(payload)
			return &pgtool.ExitError{Tool: "pg_dump", Status: 1, Stderr: []string{`pg_dump: error: query failed: permission denied for table secret`}}
		case block:
			_, _ = c.Stdout.Write(payload)
			<-ctx.Done()
			return fmt.Errorf("pg_dump: %w", pgtool.ErrInterrupted)
		}
		_, err := c.Stdout.Write(payload)
		return err
	}
	return fmt.Errorf("unexpected tool %s", tool)
}

func listing(names ...string) []pgserver.Database {
	var out []pgserver.Database
	for _, n := range names {
		out = append(out, pgserver.Database{Name: n, Owner: n + "_owner", Encoding: "UTF8", Collate: "C", CType: "C", LocaleProvider: "libc", AllowConn: true})
	}
	return out
}

func deps(sess *fakeSession, store storage.Store, tools *fakeTools) Deps {
	return Deps{
		Connect: func(context.Context, config.Connection, time.Duration) (Session, error) {
			if sess.err != nil {
				return nil, sess.err
			}
			return sess, nil
		},
		Store:   store,
		Run:     tools.run,
		Now:     func() time.Time { return time.Date(2026, 12, 7, 2, 0, 0, 0, time.UTC) },
		Version: "test",
	}
}

const setPrefix = "pg/prod-main/2026-12-07T020000Z/"

func TestPipelineSuccessRule(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		b      behaviour
		stored bool
	}{
		{"tool exits 0", ok, true},
		{"tool writes then exits non-zero", failAfterWrite, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := storagetest.NewMemory()
			tools := &fakeTools{dbs: map[string]behaviour{"x": tc.b}}
			cmd := pgtool.Command{Path: "/bin/pg_dump", Args: []string{"--dbname=dbname='x'"}}
			res, err := dumpObject(context.Background(), store, tools.run, "k", 3, stream.Identity{}, cmd)
			_, exists := store.Object("k")
			if exists != tc.stored {
				t.Errorf("object exists = %v, want %v", exists, tc.stored)
			}
			calls := strings.Join(store.Calls(), ",")
			if tc.stored {
				if err != nil || calls != "create k,complete k" {
					t.Errorf("err %v, calls %s", err, calls)
				}
				data, _ := store.Object("k")
				if res.Bytes != int64(len(data)) {
					t.Errorf("recorded %d bytes, stored %d", res.Bytes, len(data))
				}
			} else {
				var exitErr *pgtool.ExitError
				if !errors.As(err, &exitErr) {
					t.Errorf("error = %v, want the tool's exit error", err)
				}
				if calls != "create k,abort k" {
					t.Errorf("calls = %s, want create then abort", calls)
				}
			}
			if store.Pending() != 0 {
				t.Error("an upload is left pending")
			}
		})
	}
}

func TestStorageFailureReportedOverBrokenPipe(t *testing.T) {
	t.Parallel()
	store := storagetest.NewMemory()
	boom := errors.New("uploading part 2 of s3://memory/k: connection reset")
	store.OnWrite = func(context.Context, string) error { return boom }
	run := func(_ context.Context, c pgtool.Command) error {
		_, err := c.Stdout.Write(bytes.Repeat([]byte("x"), 4<<20))
		if err != nil {
			return &pgtool.ExitError{Tool: "pg_dump", Status: 1, Stderr: []string{"could not write to output file: Broken pipe"}}
		}
		return nil
	}
	_, err := dumpObject(context.Background(), store, run, "k", 1, stream.Identity{}, pgtool.Command{Path: "pg_dump"})
	if !errors.Is(err, boom) {
		t.Errorf("error = %v, want the storage failure", err)
	}
	if _, exists := store.Object("k"); exists || store.Pending() != 0 {
		t.Error("object stored or upload pending")
	}
}

func TestGlobalsArgs(t *testing.T) {
	t.Parallel()
	cfg := loadConfig(t, toolTree(t, 17), nil)
	with := GlobalsArgs(cfg.Connection, true)
	without := GlobalsArgs(cfg.Connection, false)
	conninfo := "--dbname=dbname='postgres' host='db.example.com' port='5432' sslmode='disable' user='backup'"
	wantWith := []string{"--globals-only", "--no-password", conninfo, "--database=postgres"}
	wantWithout := []string{"--globals-only", "--no-role-passwords", "--no-password", conninfo, "--database=postgres"}
	if !reflect.DeepEqual(with, wantWith) {
		t.Errorf("args with passwords = %q\nwant %q", with, wantWith)
	}
	if !reflect.DeepEqual(without, wantWithout) {
		t.Errorf("args without passwords = %q\nwant %q", without, wantWithout)
	}
	dump := DumpArgs(cfg.Connection, "sales/eu 'x'")
	wantDump := []string{"--format=custom", "--compress=0", "--no-password",
		`--dbname=dbname='sales/eu \'x\'' host='db.example.com' port='5432' sslmode='disable' user='backup'`}
	if !reflect.DeepEqual(dump, wantDump) {
		t.Errorf("dump args = %q\nwant %q", dump, wantDump)
	}
}

func TestRolesFile(t *testing.T) {
	t.Parallel()
	for _, passwords := range []bool{true, false} {
		t.Run(fmt.Sprintf("passwords readable %v", passwords), func(t *testing.T) {
			t.Parallel()
			store := storagetest.NewMemory()
			tools := &fakeTools{}
			sess := &fakeSession{version: pgserver.Version{Num: 170012, Full: "17.12", Major: 17}, listing: listing("app"), passwords: passwords}
			res, err := Run(context.Background(), loadConfig(t, toolTree(t, 17), nil), deps(sess, store, tools))
			if err != nil {
				t.Fatal(err)
			}
			g := res.Manifest.Globals
			if !g.Stored() || g.RolePasswords == nil || *g.RolePasswords != passwords {
				t.Errorf("globals = %+v", g)
			}
			if res.Manifest.Status != manifest.StatusComplete {
				t.Errorf("status = %s, want complete", res.Manifest.Status)
			}
			args := strings.Join(tools.commands[1].Args, " ")
			if strings.Contains(args, "--no-role-passwords") == passwords {
				t.Errorf("pg_dumpall args %q with passwords readable %v", args, passwords)
			}
		})
	}

	t.Run("failure recorded without stopping the run", func(t *testing.T) {
		t.Parallel()
		store := storagetest.NewMemory()
		tools := &fakeTools{globals: &pgtool.ExitError{Tool: "pg_dumpall", Status: 1, Stderr: []string{"permission denied for table pg_authid"}}}
		sess := &fakeSession{version: pgserver.Version{Num: 170012, Full: "17.12", Major: 17}, listing: listing("app")}
		res, err := Run(context.Background(), loadConfig(t, toolTree(t, 17), nil), deps(sess, store, tools))
		if err != nil {
			t.Fatal(err)
		}
		m := res.Manifest
		if m.Globals.Status != manifest.EntryFailed || !strings.Contains(m.Globals.Error, "pg_authid") || m.Globals.Key != "" {
			t.Errorf("globals = %+v", m.Globals)
		}
		if m.Status != manifest.StatusPartial || !m.Databases[0].Stored() {
			t.Errorf("status %s, databases %+v", m.Status, m.Databases)
		}
		if _, ok := store.Object(setPrefix + "globals.sql.zst"); ok {
			t.Error("a roles file object exists")
		}
	})
}

func TestMiddleDatabaseFails(t *testing.T) {
	t.Parallel()
	store := storagetest.NewMemory()
	tools := &fakeTools{dbs: map[string]behaviour{"b": failAfterWrite}}
	sess := &fakeSession{version: pgserver.Version{Num: 170012, Full: "17.12", Major: 17}, listing: listing("c", "a", "b"), passwords: true}
	res, err := Run(context.Background(), loadConfig(t, toolTree(t, 17), nil), deps(sess, store, tools))
	if err != nil {
		t.Fatal(err)
	}
	m := res.Manifest
	if m.Status != manifest.StatusPartial {
		t.Errorf("status = %s, want partial", m.Status)
	}
	var order []string
	for _, d := range m.Databases {
		order = append(order, d.Name+"="+d.Status)
	}
	if strings.Join(order, " ") != "a=ok b=failed c=ok" {
		t.Errorf("databases = %v", order)
	}
	if !strings.Contains(m.Databases[1].Error, "permission denied for table secret") || m.Databases[1].Key != "" {
		t.Errorf("failed entry = %+v", m.Databases[1])
	}
	wantKeys := []string{
		setPrefix + "databases/a.dump.zst", setPrefix + "databases/c.dump.zst",
		setPrefix + "globals.sql.zst", setPrefix + "manifest.json",
	}
	if got := store.Keys(); !reflect.DeepEqual(got, wantKeys) {
		t.Errorf("stored keys = %v\nwant %v", got, wantKeys)
	}
	// Stored entries match their objects.
	for _, d := range m.Databases {
		if !d.Stored() {
			continue
		}
		data, _ := store.Object(setPrefix + d.Key)
		if d.Bytes != int64(len(data)) {
			t.Errorf("%s: recorded %d bytes, stored %d", d.Name, d.Bytes, len(data))
		}
	}
	// The manifest is the last store call.
	calls := store.Calls()
	if last := calls[len(calls)-1]; last != "put "+setPrefix+"manifest.json" {
		t.Errorf("last call = %s; calls %v", last, calls)
	}
	data, _ := store.Object(setPrefix + "manifest.json")
	decoded, err := manifest.Decode("x", data)
	if err != nil || decoded.Status != manifest.StatusPartial || decoded.Tool.PgDumpVersion != "17.12" {
		t.Errorf("stored manifest %+v, %v", decoded, err)
	}
	// No tool saw the password in its arguments; it travels in PGPASSWORD.
	for _, c := range tools.commands {
		if strings.Contains(strings.Join(c.Args, " "), password) {
			t.Errorf("arguments %q contain the password", c.Args)
		}
	}
}

func TestNothingWrittenWhenTheRunCannotStart(t *testing.T) {
	t.Parallel()
	version := pgserver.Version{Num: 170012, Full: "17.12", Major: 17}
	tests := []struct {
		name  string
		sess  *fakeSession
		extra map[string]string
		major int
		want  string
	}{
		{"server unreachable", &fakeSession{err: errors.New("connecting to db.example.com:5432: connection refused")}, nil, 17, "connection refused"},
		{"unsupported version", &fakeSession{version: pgserver.Version{Num: 130000, Full: "13.0", Major: 13}, listing: listing("a")}, nil, 17, "not supported"},
		{"tools missing", &fakeSession{version: version, listing: listing("a")}, nil, 16, "not found"},
		{"named database missing", &fakeSession{version: version, listing: listing("a")}, map[string]string{config.EnvDatabases: "a,ghost"}, 17, "ghost does not exist"},
		{"nothing selected", &fakeSession{version: version, listing: listing("a")}, map[string]string{config.EnvExcludeDatabases: "a"}, 17, "no databases"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			store := storagetest.NewMemory()
			_, err := Run(context.Background(), loadConfig(t, toolTree(t, tt.major), tt.extra), deps(tt.sess, store, &fakeTools{}))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want %q", err, tt.want)
			}
			if calls := store.Calls(); len(calls) != 0 {
				t.Errorf("store calls = %v, want none", calls)
			}
		})
	}
}

func TestManifestWriteFailure(t *testing.T) {
	t.Parallel()
	store := storagetest.NewMemory()
	store.FailPut = func(key string) error {
		if strings.HasSuffix(key, "manifest.json") {
			return errors.New("access denied")
		}
		return nil
	}
	sess := &fakeSession{version: pgserver.Version{Num: 170012, Full: "17.12", Major: 17}, listing: listing("a"), passwords: true}
	_, err := Run(context.Background(), loadConfig(t, toolTree(t, 17), nil), deps(sess, store, &fakeTools{}))
	var me *ManifestError
	if !errors.As(err, &me) || !strings.Contains(err.Error(), "s3://memory/"+setPrefix+"manifest.json") {
		t.Errorf("error = %v, want a manifest error naming the key", err)
	}
}

func TestCancellationDuringDump(t *testing.T) {
	t.Parallel()
	store := storagetest.NewMemory()
	tools := &fakeTools{dbs: map[string]behaviour{"b": block}, started: make(chan string, 10)}
	sess := &fakeSession{version: pgserver.Version{Num: 170012, Full: "17.12", Major: 17}, listing: listing("a", "b", "c"), passwords: true}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for db := range tools.started {
			if db == "b" {
				cancel()
				return
			}
		}
	}()
	res, err := Run(ctx, loadConfig(t, toolTree(t, 17), nil), deps(sess, store, tools))
	if err == nil || !errors.Is(err, pgtool.ErrInterrupted) {
		t.Fatalf("result %v, error %v; want an interruption", res, err)
	}
	calls := store.Calls()
	if !contains(calls, "abort "+setPrefix+"databases/b.dump.zst") {
		t.Errorf("no abort for b; calls %v", calls)
	}
	for _, c := range calls {
		if strings.HasSuffix(c, "manifest.json") || strings.Contains(c, "/c.dump.zst") {
			t.Errorf("unexpected call after the interruption: %s", c)
		}
	}
	if store.Pending() != 0 {
		t.Error("an upload is left pending")
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
