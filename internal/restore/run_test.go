package restore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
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

const targetPassword = "target-s3cr3t"

var layout = storage.Layout{Prefix: "pg", Server: "prod"}

// putObject stores content as a compressed object and returns its digest.
func putObject(t *testing.T, st *storagetest.Memory, key string, content []byte) Expected {
	t.Helper()
	return putObjectWith(t, st, key, content, stream.Identity{})
}

// putObjectWith stores content through stage and returns its digest.
func putObjectWith(t *testing.T, st *storagetest.Memory, key string, content []byte, stage stream.Stage) Expected {
	t.Helper()
	var buf bytes.Buffer
	w, err := stream.NewWriter(&buf, 3, stage)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	st.SetObject(key, buf.Bytes())
	return Expected{Bytes: w.Digest().Bytes(), SHA256: w.Digest().SHA256()}
}

func dumpContent(name string) []byte {
	return bytes.Repeat([]byte("PGDMP "+name+"\n"), 5000)
}

// storeSet writes a set with the given databases (each stored with its own
// dump content) and a roles file.
func storeSet(t *testing.T, st *storagetest.Memory, id string, names ...string) *manifest.Manifest {
	t.Helper()
	return storeSetWith(t, st, id, stream.Identity{}, manifest.Encryption{}, names...)
}

// storeSetWith is storeSet with every object written through stage and enc
// recorded in the manifest.
func storeSetWith(t *testing.T, st *storagetest.Memory, id string, stage stream.Stage, enc manifest.Encryption, names ...string) *manifest.Manifest {
	t.Helper()
	yes := true
	m := &manifest.Manifest{
		FormatVersion: 1, SetID: id, Status: manifest.StatusComplete,
		Server:     manifest.Server{Name: "prod", Version: "17.12", VersionNum: 170012},
		Encryption: enc,
	}
	g := putObjectWith(t, st, layout.Key(id, storage.GlobalsName), []byte(testRolesFile), stage)
	m.Globals = manifest.Globals{Status: manifest.EntryOK, Key: storage.GlobalsName, Bytes: g.Bytes, SHA256: g.SHA256, RolePasswords: &yes}
	for _, n := range names {
		key := storage.DatabaseKey(n)
		d := putObjectWith(t, st, layout.Key(id, key), dumpContent(n), stage)
		m.Databases = append(m.Databases, manifest.Database{
			Name: n, Status: manifest.EntryOK, Key: key, Bytes: d.Bytes, SHA256: d.SHA256,
			Owner: "o", Encoding: "UTF8", Collate: "C", CType: "C", LocaleProvider: "libc",
		})
	}
	data, err := manifest.Encode(m)
	if err != nil {
		t.Fatal(err)
	}
	st.SetObject(layout.Key(id, storage.ManifestName), data)
	return m
}

// testRolesFile creates o, which the fake target has, and newbie, which it
// does not.
const testRolesFile = "SET client_encoding = 'UTF8';\n" +
	"CREATE ROLE newbie;\nALTER ROLE newbie WITH LOGIN PASSWORD 'newbie-pw';\n" +
	"CREATE ROLE o;\nALTER ROLE o WITH LOGIN PASSWORD 'o-pw';\n" +
	"CREATE ROLE postgres;\nALTER ROLE postgres WITH SUPERUSER LOGIN PASSWORD 'source-pw';\n" +
	"GRANT o TO newbie;\n"

type fakeTarget struct {
	mu       sync.Mutex
	major    int
	dbs      []string
	nonEmpty map[string]bool
	inUse    map[string]bool
	roles    []string
	calls    []string
}

func (f *fakeTarget) record(c string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, c)
}

func (f *fakeTarget) Version(context.Context) (pgserver.Version, error) {
	return pgserver.Version{Major: f.major, Num: f.major * 10000, Full: fmt.Sprint(f.major)}, nil
}

func (f *fakeTarget) Databases(context.Context) ([]pgserver.Database, error) {
	var out []pgserver.Database
	for _, n := range f.dbs {
		out = append(out, pgserver.Database{Name: n, AllowConn: true})
	}
	return out, nil
}
func (f *fakeTarget) RoleNames(context.Context) ([]string, error)     { return f.roles, nil }
func (f *fakeTarget) CurrentDatabase(context.Context) (string, error) { return "postgres", nil }
func (f *fakeTarget) SessionUser(context.Context) (string, error)     { return "postgres", nil }
func (f *fakeTarget) CreateDatabase(_ context.Context, spec pgserver.DatabaseSpec, noOwner bool) error {
	f.record("create " + pgserver.CreateDatabaseSQL(spec, noOwner))
	return nil
}

func (f *fakeTarget) DropDatabase(_ context.Context, name string) error {
	f.record("drop " + name)
	if f.inUse[name] {
		return fmt.Errorf("dropping database %q: %w", name, pgserver.ErrInUse)
	}
	return nil
}
func (f *fakeTarget) Close(context.Context) error { return nil }

type fakeDB struct {
	empty bool
}

func (d fakeDB) IsEmpty(context.Context) (bool, error) { return d.empty, nil }
func (fakeDB) Close(context.Context) error             { return nil }

func (f *fakeTarget) Connect(context.Context, config.Connection, time.Duration) (Session, error) {
	return f, nil
}

func (f *fakeTarget) ConnectDatabase(_ context.Context, _ config.Connection, db string, _ time.Duration) (DatabaseSession, error) {
	f.record("check " + db)
	return fakeDB{empty: !f.nonEmpty[db]}, nil
}

// fakeTools stands in for pg_restore and psql.
type fakeTools struct {
	mu sync.Mutex
	// runs records each run: tool, args and the input it read.
	runs   []toolRun
	fail   map[string]bool // database name → pg_restore fails
	block  string          // database name → blocks until cancelled
	onRun  func()
	stderr []string // psql standard error lines
}

type toolRun struct {
	Tool  string
	Args  []string
	Input string
}

func dbArg(args []string) string {
	for _, a := range args {
		if rest, ok := strings.CutPrefix(a, "--dbname=dbname='"); ok {
			name, _, _ := strings.Cut(rest, "'")
			return name
		}
	}
	return ""
}

func (f *fakeTools) run(ctx context.Context, c pgtool.Command) error {
	tool := strings.TrimSuffix(filepath.Base(c.Path), ".exe")
	input, err := io.ReadAll(c.Stdin)
	f.mu.Lock()
	f.runs = append(f.runs, toolRun{Tool: tool, Args: c.Args, Input: string(input)})
	f.mu.Unlock()
	if err != nil {
		return &pgtool.ExitError{Tool: tool, Status: 1, Stderr: []string{tool + ": error: input: " + err.Error()}}
	}
	if tool == "psql" {
		for _, l := range f.stderr {
			c.OnStderrLine(l)
		}
		return nil
	}
	db := ""
	if first := strings.SplitN(string(input), "\n", 2)[0]; strings.HasPrefix(first, "PGDMP ") {
		db = strings.TrimPrefix(first, "PGDMP ")
	}
	if db == f.block {
		if f.onRun != nil {
			f.onRun()
		}
		<-ctx.Done()
		return fmt.Errorf("pg_restore: %w", pgtool.ErrInterrupted)
	}
	if f.fail[db] {
		return &pgtool.ExitError{Tool: "pg_restore", Status: 1, Stderr: []string{"pg_restore: error: could not execute query", "pg_restore: warning: errors ignored on restore: 2"}}
	}
	return nil
}

func (f *fakeTools) restored() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.runs {
		if r.Tool == "pg_restore" {
			out = append(out, strings.TrimPrefix(strings.SplitN(r.Input, "\n", 2)[0], "PGDMP "))
		}
	}
	return out
}

func toolTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	suffix := ""
	if runtime.GOOS == "windows" {
		suffix = ".exe"
	}
	for _, major := range []int{17, 19} {
		dir := filepath.Join(root, fmt.Sprint(major), "bin")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, tool := range pgclient.ToolNames {
			if err := os.WriteFile(filepath.Join(dir, tool+suffix), nil, 0o755); err != nil { //nolint:gosec // test executables
				t.Fatal(err)
			}
		}
	}
	return root
}

func loadConfig(t *testing.T) *config.Config {
	t.Helper()
	vars := map[string]string{
		config.EnvDatabaseURL:  "postgres://restorer:" + targetPassword + "@db.example.com:5432/postgres?sslmode=disable",
		config.EnvServerName:   "prod",
		config.EnvS3Bucket:     "memory",
		config.EnvS3Prefix:     "pg",
		config.EnvPGClientRoot: toolTree(t),
	}
	cfg, err := config.Load(func(k string) (string, bool) { v, ok := vars[k]; return v, ok }, config.ProfileRestore(""))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

type fixture struct {
	cfg    *config.Config
	store  *storagetest.Memory
	target *fakeTarget
	tools  *fakeTools
	m      *manifest.Manifest
	logs   *bytes.Buffer
}

func newFixture(t *testing.T, names ...string) *fixture {
	t.Helper()
	st := storagetest.NewMemory()
	return &fixture{
		cfg:    loadConfig(t),
		store:  st,
		m:      storeSet(t, st, "2026-12-07T020000Z", names...),
		target: &fakeTarget{major: 17, dbs: []string{"postgres", "template0", "template1"}, roles: []string{"postgres", "o"}, nonEmpty: map[string]bool{}, inUse: map[string]bool{}},
		tools:  &fakeTools{fail: map[string]bool{}},
		logs:   &bytes.Buffer{},
	}
}

func (f *fixture) run(ctx context.Context, opts Options) (*Result, error) {
	return Run(ctx, f.cfg, Request{Options: opts}, Deps{
		Connector: f.target, Store: f.store, Run: f.tools.run,
		Logger: newTestLogger(f.logs),
	})
}

func TestPgRestoreArgs(t *testing.T) {
	t.Parallel()
	conn := loadConfig(t).Connection
	base := "host='db.example.com' port='5432' sslmode='disable' user='restorer'"
	tests := []struct {
		it             Item
		noOwner, noACL bool
		want           []string
	}{
		{Item{Target: "app", Mode: FromArchive}, false, false,
			[]string{"--create", "--dbname=dbname='postgres' " + base, "--no-password"}},
		{Item{Target: "app_copy", Mode: FromManifest}, true, false,
			[]string{"--dbname=dbname='app_copy' " + base, "--no-owner", "--no-password"}},
		{Item{Target: "app", Mode: IntoExisting}, false, true,
			[]string{"--dbname=dbname='app' " + base, "--no-acl", "--no-password"}},
		{Item{Target: "app", Mode: FromArchive}, true, true,
			[]string{"--create", "--dbname=dbname='postgres' " + base, "--no-owner", "--no-acl", "--no-password"}},
	}
	for _, tt := range tests {
		got := PgRestoreArgs(conn, tt.it, "postgres", tt.noOwner, tt.noACL)
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s %v owner=%v acl=%v:\n got %q\nwant %q", tt.it.Target, tt.it.Mode, tt.noOwner, tt.noACL, got, tt.want)
		}
		for _, a := range got {
			if strings.Contains(a, targetPassword) {
				t.Errorf("argument %q contains the password", a)
			}
		}
	}
}

func TestRestoreModes(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "a", "b", "c")
	f.target.dbs = append(f.target.dbs, "b", "c_new")
	res, err := f.run(context.Background(), Options{Clean: true, Renames: []Rename{{"c", "c_new"}}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Complete() || res.Restored() != 3 {
		t.Errorf("result: %+v", res.Databases)
	}
	wantCalls := []string{"check b", "check c_new", "drop b", "drop c_new",
		`create CREATE DATABASE "c_new" OWNER "o" TEMPLATE template0 ENCODING 'UTF8' LC_COLLATE 'C' LC_CTYPE 'C'`}
	if got := f.target.calls; !reflect.DeepEqual(got, wantCalls) {
		t.Errorf("target calls:\n got %q\nwant %q", got, wantCalls)
	}
	if r := f.tools.restored(); !reflect.DeepEqual(r, []string{"a", "b", "c"}) {
		t.Errorf("restored %v, want a, b, c in name order", r)
	}
	// The whole dump reached the tool.
	for _, run := range f.tools.runs {
		if run.Tool == "pg_restore" && len(run.Input) != len(dumpContent("a")) {
			t.Errorf("tool read %d bytes", len(run.Input))
		}
	}
	if !strings.Contains(f.logs.String(), "c is restored as c_new: settings and privileges attached to the database itself") {
		t.Errorf("no renamed-database warning:\n%s", f.logs.String())
	}
}

func TestMiddleDatabaseFails(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "a", "b", "c")
	f.tools.fail["b"] = true
	res, err := f.run(context.Background(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	var statuses []string
	for _, d := range res.Databases {
		statuses = append(statuses, d.Item.Target+"="+d.Status)
	}
	if want := []string{"a=restored", "b=failed", "c=restored"}; !reflect.DeepEqual(statuses, want) {
		t.Errorf("statuses %v, want %v", statuses, want)
	}
	if res.Complete() {
		t.Error("result is complete")
	}
	if !strings.Contains(res.Databases[1].Error, "errors ignored on restore: 2") {
		t.Errorf("error lacks the tool's error count: %s", res.Databases[1].Error)
	}
}

func TestNoDatabaseRestored(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "a", "b")
	f.tools.fail["a"], f.tools.fail["b"] = true, true
	res, err := f.run(context.Background(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Restored() != 0 || res.Complete() {
		t.Errorf("result %+v", res.Databases)
	}
}

func TestDatabaseInUse(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "a", "app")
	f.target.dbs = append(f.target.dbs, "app")
	f.target.nonEmpty["app"] = true
	f.target.inUse["app"] = true
	res, err := f.run(context.Background(), Options{Clean: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Databases[0].Status != DBRestored || res.Databases[1].Status != DBFailed ||
		!strings.Contains(res.Databases[1].Error, "in use by other sessions") {
		t.Errorf("result %+v", res.Databases)
	}
	if r := f.tools.restored(); !reflect.DeepEqual(r, []string{"a"}) {
		t.Errorf("restored %v", r)
	}
}

func TestRefusalChangesNothing(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "a", "b", "c")
	f.target.dbs = append(f.target.dbs, "b")
	f.target.nonEmpty["b"] = true
	_, err := f.run(context.Background(), Options{})
	if !IsRefusal(err) || !strings.Contains(err.Error(), "not empty: b") {
		t.Fatalf("err = %v", err)
	}
	for _, c := range f.target.calls {
		if !strings.HasPrefix(c, "check ") {
			t.Errorf("target changed: %s", c)
		}
	}
	if len(f.tools.runs) != 0 {
		t.Errorf("tools ran: %+v", f.tools.runs)
	}
}

func TestCorruptedDump(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"bit flip", "truncated", "appended"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, "a", "b")
			key := layout.Key(f.m.SetID, storage.DatabaseKey("a"))
			stored, _ := f.store.Object(key)
			data := append([]byte(nil), stored...)
			switch how {
			case "bit flip":
				data[len(data)/2] ^= 0x40
			case "truncated":
				data = data[:len(data)-10]
			case "appended":
				data = append(data, []byte("trailing")...)
			}
			f.store.SetObject(key, data)
			res, err := f.run(context.Background(), Options{})
			if err != nil {
				t.Fatal(err)
			}
			a := res.Databases[0]
			if a.Status != DBFailed || !strings.Contains(a.Error, "checksum mismatch") || !strings.Contains(a.Error, "must not be trusted") {
				t.Errorf("a: %+v", a)
			}
			if res.Databases[1].Status != DBRestored {
				t.Errorf("b: %+v", res.Databases[1])
			}
		})
	}
}

func TestCleanStream(t *testing.T) {
	t.Parallel()
	st := storagetest.NewMemory()
	content := dumpContent("x")
	want := putObject(t, st, "k", content)
	var got []byte
	run := func(_ context.Context, c pgtool.Command) error {
		var err error
		got, err = io.ReadAll(c.Stdin)
		return err
	}
	if err := feedObject(context.Background(), st, run, "k", want, stream.Identity{}, pgtool.Command{Path: "pg_restore"}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, content) {
		t.Error("the tool did not receive the original dump")
	}
	// A tool that stops reading early still gets the object verified.
	early := func(_ context.Context, c pgtool.Command) error {
		_, err := c.Stdin.Read(make([]byte, 10))
		return err
	}
	if err := feedObject(context.Background(), st, early, "k", want, stream.Identity{}, pgtool.Command{Path: "pg_restore"}); err != nil {
		t.Errorf("early stop: %v", err)
	}
	wrong := Expected{Bytes: want.Bytes, SHA256: strings.Repeat("0", 64)}
	err := feedObject(context.Background(), st, early, "k", wrong, stream.Identity{}, pgtool.Command{Path: "pg_restore"})
	var ce *ChecksumError
	if !errors.As(err, &ce) || !strings.Contains(err.Error(), "s3://memory/k") {
		t.Errorf("wrong digest: %v", err)
	}
}

func TestRoles(t *testing.T) {
	t.Parallel()

	t.Run("not requested", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, "a")
		res, err := f.run(context.Background(), Options{})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range f.tools.runs {
			if r.Tool == "psql" {
				t.Error("psql ran without --globals")
			}
		}
		if res.Roles.Requested {
			t.Error("roles step recorded")
		}
		if slices.Contains(f.store.Calls(), "get "+layout.Key(f.m.SetID, storage.GlobalsName)) {
			t.Error("the roles file was read without --globals")
		}
	})

	t.Run("missing mode", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, "a")
		f.tools.stderr = []string{`ERROR:  42710: tablespace "ts" already exists`, "LOCATION:  CreateTableSpace, tablespace.c:300"}
		res, err := f.run(context.Background(), Options{Globals: GlobalsMissing})
		if err != nil {
			t.Fatal(err)
		}
		if !res.Complete() || res.Roles.Duplicates != 1 {
			t.Errorf("roles %+v, complete %v", res.Roles, res.Complete())
		}
		want := "SET client_encoding = 'UTF8';\nCREATE ROLE newbie;\nALTER ROLE newbie WITH LOGIN PASSWORD 'newbie-pw';\nGRANT o TO newbie;\n"
		input := f.tools.runs[0].Input
		if f.tools.runs[0].Tool != "psql" || input != string(res.Plan.Roles.Script) || nonBlank(input) != want {
			t.Errorf("first run %s with input\n%s\nwant psql with\n%s", f.tools.runs[0].Tool, input, want)
		}
		wantArgs := []string{"--no-psqlrc", "--no-password", "--set=ON_ERROR_STOP=0", "--set=VERBOSITY=verbose",
			"--dbname=dbname='postgres' host='db.example.com' port='5432' sslmode='disable' user='restorer'"}
		if !reflect.DeepEqual(f.tools.runs[0].Args, wantArgs) {
			t.Errorf("psql args %q", f.tools.runs[0].Args)
		}
		r := res.Roles
		if r.Mode != GlobalsMissing || !reflect.DeepEqual(r.Created, []string{"newbie"}) ||
			!reflect.DeepEqual(r.Unchanged, []string{"o", "postgres"}) || r.Replaced != nil {
			t.Errorf("roles outcome %+v", r)
		}
	})

	t.Run("replace mode", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, "a")
		res, err := f.run(context.Background(), Options{Globals: GlobalsReplace})
		if err != nil {
			t.Fatal(err)
		}
		want := strings.Replace(testRolesFile, "CREATE ROLE postgres;\nALTER ROLE postgres WITH SUPERUSER LOGIN PASSWORD 'source-pw';\n", "", 1)
		if input := f.tools.runs[0].Input; input != string(res.Plan.Roles.Script) || nonBlank(input) != want {
			t.Errorf("psql input\n%s\nwant\n%s", input, want)
		}
		r := res.Roles
		if r.Mode != GlobalsReplace || !reflect.DeepEqual(r.Created, []string{"newbie"}) ||
			!reflect.DeepEqual(r.Replaced, []string{"o"}) || !reflect.DeepEqual(r.Unchanged, []string{"postgres"}) {
			t.Errorf("roles outcome %+v", r)
		}
		if !strings.Contains(f.logs.String(), "role postgres is left unchanged: the target connection logs in as postgres") {
			t.Errorf("no connecting-role warning:\n%s", f.logs.String())
		}
	})

	t.Run("other failure", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t, "a")
		f.tools.stderr = []string{"ERROR:  42501: permission denied to create role"}
		res, err := f.run(context.Background(), Options{Globals: GlobalsMissing})
		if err != nil {
			t.Fatal(err)
		}
		if res.Complete() || res.Restored() != 1 || len(res.Roles.Errors) != 1 {
			t.Errorf("roles %+v, restored %d", res.Roles, res.Restored())
		}
		if !strings.Contains(f.logs.String(), "level=ERROR") || !strings.Contains(f.logs.String(), "42501") {
			t.Errorf("the failure was not logged as an error:\n%s", f.logs.String())
		}
	})
}

// nonBlank drops the blank lines that skipped statements leave behind.
func nonBlank(s string) string {
	var b strings.Builder
	for l := range strings.Lines(s) {
		if strings.TrimSpace(l) != "" {
			b.WriteString(l)
		}
	}
	return b.String()
}

// A roles file that cannot be used is a refusal: nothing on the target
// changes and no tool runs.
func TestRolesFileRefusals(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		alter func(t *testing.T, f *fixture, key string)
		want  string
	}{
		{"corrupted", func(_ *testing.T, f *fixture, key string) {
			stored, _ := f.store.Object(key)
			data := append([]byte(nil), stored...)
			data[len(data)/2] ^= 0x40
			f.store.SetObject(key, data)
		}, "checksum mismatch: s3://memory/" + layout.Key("2026-12-07T020000Z", storage.GlobalsName) + " does not match the manifest"},
		{"missing", func(_ *testing.T, f *fixture, key string) {
			f.store.FailGet = func(k string) error {
				if k == key {
					return fmt.Errorf("reading memory/%s: %w", k, storage.ErrNotFound)
				}
				return nil
			}
		}, "the roles file cannot be read: reading memory/pg/prod/2026-12-07T020000Z/globals.sql.zst: object not found"},
		{"oversized", func(_ *testing.T, f *fixture, key string) {
			f.store.SetObject(key, make([]byte, rolesFileLimit+1))
		}, "larger than the 67108864-byte limit"},
		{"unattributable", func(t *testing.T, f *fixture, key string) {
			g := putObject(t, f.store, key, []byte("CREATE ROLE a;\nDROP ROLE a;\n"))
			f.m.Globals.Bytes, f.m.Globals.SHA256 = g.Bytes, g.SHA256
			putManifest(t, f.store, layout, f.m)
		}, "line 2: DROP ROLE statement"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, "a")
			tt.alter(t, f, layout.Key(f.m.SetID, storage.GlobalsName))
			_, err := f.run(context.Background(), Options{Globals: GlobalsMissing})
			if !IsRefusal(err) || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want a refusal containing %q", err, tt.want)
			}
			if tt.name == "corrupted" {
				var ce *ChecksumError
				if !errors.As(err, &ce) || !strings.Contains(err.Error(), "nothing was applied") {
					t.Errorf("not a checksum error: %v", err)
				}
			}
			for _, c := range f.target.calls {
				if !strings.HasPrefix(c, "check ") {
					t.Errorf("target changed: %s", c)
				}
			}
			if len(f.tools.runs) != 0 {
				t.Errorf("tools ran: %+v", f.tools.runs)
			}
		})
	}
}

func TestReadRolesFileLimitDecompressed(t *testing.T) {
	t.Parallel()
	st := storagetest.NewMemory()
	want := putObject(t, st, "k", bytes.Repeat([]byte("SET a = 1;\n"), 1000))
	_, err := readRolesFile(context.Background(), st, "k", want, stream.Identity{}, 5000)
	if err == nil || !strings.Contains(err.Error(), "limit for roles files (decompressed)") {
		t.Errorf("err = %v", err)
	}
	if f, err := readRolesFile(context.Background(), st, "k", want, stream.Identity{}, 1<<20); err != nil || len(f.units) == 0 {
		t.Errorf("within the limit: %v", err)
	}
}

func TestCancellationDuringRestore(t *testing.T) {
	t.Parallel()
	f := newFixture(t, "a", "app", "c")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.tools.block = "app"
	f.tools.onRun = cancel
	res, err := f.run(ctx, Options{})
	if err == nil || !strings.Contains(err.Error(), "restoring database app; it is not finished") {
		t.Fatalf("err = %v", err)
	}
	if !res.Interrupted || res.Databases[1].Status != DBInterrupted || res.Databases[2].Status != DBNotStarted {
		t.Errorf("result %+v", res.Databases)
	}
	if slices.Contains(f.tools.restored(), "c") {
		t.Error("c was restored after the interruption")
	}
}

func newTestLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug}))
}
