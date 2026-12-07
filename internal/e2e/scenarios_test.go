//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"io"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/tosinshada/pg-lifeboat/internal/storage"
	"github.com/tosinshada/pg-lifeboat/internal/stream"
	"github.com/tosinshada/pg-lifeboat/internal/tests3"
)

// seedApp creates app (owned by app_owner, with data) and other.
func seedApp(t *testing.T, s pgServer) {
	t.Helper()
	s.exec(t, "postgres",
		`CREATE ROLE app_owner`,
		`CREATE DATABASE app OWNER app_owner`,
		`CREATE DATABASE other`,
	)
	// Database owners may create in public on every supported major.
	s.exec(t, "app",
		`SET ROLE app_owner`,
		`CREATE TABLE items (id int PRIMARY KEY, label text)`,
		`INSERT INTO items SELECT g, 'item ' || g FROM generate_series(1, 500) AS g`,
	)
	s.exec(t, "other", `CREATE TABLE notes (id int, body text)`, `INSERT INTO notes VALUES (1, 'hello')`)
}

func objectKey(id, db string) string {
	return prefix + "/" + serverName + "/" + id + "/" + storage.DatabaseKey(db)
}

func getObject(t *testing.T, e *env, key string) []byte {
	t.Helper()
	out, err := e.s3.Client(t, tests3.AdminKey, tests3.AdminSecret).GetObject(context.Background(),
		&s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	if err != nil {
		t.Fatalf("getting %s: %v", key, err)
	}
	defer func() { _ = out.Body.Close() }()
	data, err := io.ReadAll(out.Body)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func putObject(t *testing.T, e *env, key string, data []byte) {
	t.Helper()
	_, err := e.s3.Client(t, tests3.AdminKey, tests3.AdminSecret).PutObject(context.Background(),
		&s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String(key), Body: bytes.NewReader(data)})
	if err != nil {
		t.Fatalf("putting %s: %v", key, err)
	}
}

func TestPartialBackupAndDefaultSet(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	src := e.startPostgres(sourceMajor(t), "source")
	src.exec(t, "postgres",
		`CREATE ROLE dumper LOGIN PASSWORD 'dumper-pw'`,
		`CREATE DATABASE a`, `CREATE DATABASE b`, `CREATE DATABASE c`,
	)
	for _, db := range []string{"a", "c"} {
		src.exec(t, db, `CREATE TABLE t (id int)`, `INSERT INTO t VALUES (1)`, `GRANT SELECT ON t TO dumper`)
	}
	// dumper cannot read b's table, so dumping b fails.
	src.exec(t, "b", `CREATE TABLE secret (id int)`)

	// A complete set first, as the superuser.
	full := e.run(e.vars(src), "backup")
	if full.Code != 0 {
		t.Fatalf("superuser backup:\n%s", full)
	}
	completeID := setID(t, full)
	waitForNextSecond()

	vars := e.vars(src)
	vars["PGL_DATABASE_URL"] = src.NetURL("dumper", "dumper-pw", "postgres")
	vars["PGL_DATABASES"] = "a,b,c"
	r := e.run(vars, "backup")
	if r.Code != 3 {
		t.Fatalf("backup with an unreadable database: want exit 3\n%s", r)
	}
	partialID := setID(t, r)
	mustContain(t, "summary", r.Stdout, "Status:      partial", "Databases (2 of 3 stored)", "b: pg_dump exited with status 1",
		"Roles file:  stored", "without role passwords")
	mustContain(t, "log", r.Stderr, "1 of 3 databases failed (b)")

	// The default restore takes the older, complete set.
	dst := e.startPostgres(sourceMajor(t), "target")
	rv := e.vars(src)
	rv["PGL_RESTORE_TARGET_URL"] = dst.SuperURL("postgres")
	// The dump grants to dumper, which the target lacks.
	rr := e.run(rv, "restore", "--databases", "a", "--no-acl")
	if rr.Code != 0 {
		t.Fatalf("restore:\n%s", rr)
	}
	mustContain(t, "restore summary", rr.Stdout, "Backup set:  "+completeID+" (complete")
	if strings.Contains(rr.Stdout, partialID) {
		t.Errorf("the partial set was used:\n%s", rr.Stdout)
	}

	// Naming the partial set restores what it holds and warns about b.
	rp := e.run(rv, "restore", "--set", partialID, "--rename", "a:a2", "--rename", "c:c2", "--no-acl")
	if rp.Code != 0 {
		t.Fatalf("restore of the partial set:\n%s", rp)
	}
	mustContain(t, "restore of the partial set", rp.Stdout, "Databases (2 of 2 restored)")
	mustContain(t, "log", rp.Stderr, "not available in set "+partialID+" (failed at backup): b")
}

func TestRestoreScenarios(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	major := sourceMajor(t)
	src := e.startPostgres(major, "source")
	seedApp(t, src)
	b := e.run(e.vars(src), "backup")
	if b.Code != 0 {
		t.Fatalf("backup:\n%s", b)
	}
	id := setID(t, b)
	appBefore := takeFingerprint(t, src, "app")

	t.Run("rename beside the original", func(t *testing.T) {
		r := e.run(e.vars(src), "restore", "--databases", "app", "--rename", "app:app_copy")
		if r.Code != 0 {
			t.Fatalf("restore:\n%s", r)
		}
		mustContain(t, "log", r.Stderr, "app is restored as app_copy: settings and privileges attached to the database itself")
		if got := takeFingerprint(t, src, "app_copy"); !reflect.DeepEqual(got, appBefore) {
			t.Errorf("app_copy = %+v\nwant %+v", got, appBefore)
		}
		if got := takeFingerprint(t, src, "app"); !reflect.DeepEqual(got, appBefore) {
			t.Error("app changed")
		}
	})

	dst := e.startPostgres(major, "target")
	dst.exec(t, "postgres", `CREATE ROLE app_owner`, `CREATE DATABASE app OWNER app_owner`)
	dst.exec(t, "app", `CREATE TABLE stray (id int)`)
	tv := e.vars(src)
	tv["PGL_RESTORE_TARGET_URL"] = dst.SuperURL("postgres")

	t.Run("refusal on a non-empty target changes nothing", func(t *testing.T) {
		before := dst.databases(t)
		r := e.run(tv, "restore", "--databases", "app,other")
		if r.Code != 1 {
			t.Fatalf("want exit 1:\n%s", r)
		}
		mustContain(t, "error", r.Stderr, "not empty: app", "--clean")
		if after := dst.databases(t); !reflect.DeepEqual(after, before) {
			t.Errorf("databases changed: %v -> %v", before, after)
		}
		if r.Stdout != "" {
			t.Errorf("stdout = %q", r.Stdout)
		}
	})

	t.Run("--clean replaces", func(t *testing.T) {
		r := e.run(tv, "restore", "--databases", "app", "--clean")
		if r.Code != 0 {
			t.Fatalf("restore --clean:\n%s", r)
		}
		compareDatabases(t, src, "app", dst, "app")
	})

	t.Run("--no-owner onto a target without the owner role", func(t *testing.T) {
		bare := e.startPostgres(major, "bare")
		bv := e.vars(src)
		bv["PGL_RESTORE_TARGET_URL"] = bare.SuperURL("postgres")
		r := e.run(bv, "restore", "--databases", "app")
		if r.Code != 1 {
			t.Fatalf("want a refusal:\n%s", r)
		}
		mustContain(t, "error", r.Stderr, "app_owner", "--globals", "--no-owner")
		if bare.hasDatabase(t, "app") {
			t.Error("app was created despite the refusal")
		}
		r = e.run(bv, "restore", "--databases", "app", "--no-owner")
		if r.Code != 0 {
			t.Fatalf("restore --no-owner:\n%s", r)
		}
		f := takeFingerprint(t, bare, "app")
		if f.Owner != "postgres" || !reflect.DeepEqual(f.Tables, appBefore.Tables) {
			t.Errorf("app on bare: owner %s, tables %v", f.Owner, f.Tables)
		}
		for _, o := range f.Objects {
			if !strings.HasSuffix(o, ":postgres") {
				t.Errorf("object %s is not owned by the connecting role", o)
			}
		}
	})

	t.Run("pg_restore --list accepts a downloaded dump", func(t *testing.T) {
		dec, err := stream.NewDecoder(bytes.NewReader(getObject(t, e, objectKey(id, "app"))))
		if err != nil {
			t.Fatal(err)
		}
		dump, err := io.ReadAll(dec)
		dec.Close()
		if err != nil {
			t.Fatal(err)
		}
		r := e.runWith(nil, runOpts{Stdin: dump, Entrypoint: "/usr/lib/postgresql/" + strconv.Itoa(major) + "/bin/pg_restore"}, "--list")
		if r.Code != 0 {
			t.Fatalf("pg_restore --list:\n%s", r)
		}
		mustContain(t, "pg_restore --list", r.Stdout, "TABLE public items app_owner", "TABLE DATA public items")
	})

	t.Run("an altered object fails with the checksum error", func(t *testing.T) {
		key := objectKey(id, "app")
		data := getObject(t, e, key)
		data[len(data)/2] ^= 0x01
		putObject(t, e, key, data)
		r := e.run(e.vars(src), "restore", "--databases", "app", "--rename", "app:app_bad")
		if r.Code != 1 {
			t.Fatalf("want exit 1:\n%s", r)
		}
		mustContain(t, "summary", r.Stdout, "app_bad  failed", "checksum mismatch", "must not be trusted")
	})
}
