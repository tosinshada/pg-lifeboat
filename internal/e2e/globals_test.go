//go:build e2e

package e2e

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// canLogIn reports whether user can log in to s with password.
func canLogIn(t *testing.T, s pgServer, user, password string) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	c, err := pgx.Connect(ctx, s.URL(user, password, "postgres"))
	if err != nil {
		return false
	}
	_ = c.Close(context.Background())
	return true
}

// roleState lists the server's roles with their membership grants, for
// checking that a refused restore changed nothing.
func roleState(t *testing.T, s pgServer) []string {
	t.Helper()
	c := s.connect(t, "postgres")
	rows, err := c.Query(context.Background(), `SELECT r.rolname || ':' || r.rolcanlogin || ':' || coalesce(string_agg(g.rolname, ',' ORDER BY g.rolname), '')
		FROM pg_roles r LEFT JOIN pg_auth_members m ON m.member = r.oid LEFT JOIN pg_roles g ON g.oid = m.roleid
		GROUP BY r.rolname, r.rolcanlogin ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func isMember(t *testing.T, s pgServer, member, group string) bool {
	t.Helper()
	var ok bool
	if err := s.connect(t, "postgres").QueryRow(context.Background(),
		`SELECT pg_has_role($1, $2, 'MEMBER')`, member, group).Scan(&ok); err != nil {
		t.Fatal(err)
	}
	return ok
}

// TestGlobals restores the roles file onto targets whose postgres password,
// and the password of the existing role app, differ from the source's.
func TestGlobals(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	major := sourceMajor(t)
	src := e.startPostgres(major, "source")
	src.exec(t, "postgres",
		`CREATE ROLE app LOGIN PASSWORD 'app-source-pw'`,
		`CREATE ROLE reader NOLOGIN`,
		`CREATE ROLE reporting LOGIN PASSWORD 'reporting-pw'`,
		`GRANT reader TO reporting`,
		`CREATE DATABASE appdb OWNER app`,
	)
	src.exec(t, "appdb", `SET ROLE app`, `CREATE TABLE items (id int PRIMARY KEY)`, `INSERT INTO items SELECT generate_series(1, 50)`)
	b := e.run(e.vars(src), "backup")
	if b.Code != 0 {
		t.Fatalf("backup:\n%s", b)
	}
	id := setID(t, b)

	newTarget := func(alias string) (pgServer, map[string]string) {
		dst := e.startPostgres(major, alias)
		dst.exec(t, "postgres", `CREATE ROLE app LOGIN PASSWORD 'app-target-pw'`)
		vars := e.vars(src)
		vars["PGL_RESTORE_TARGET_URL"] = dst.SuperURL("postgres")
		return dst, vars
	}
	missing, mv := newTarget("missing")
	t.Run("existing role keeps its password", func(t *testing.T) {
		r := e.run(mv, "restore", "--globals")
		if r.Code != 0 {
			t.Fatalf("restore --globals:\n%s", r)
		}
		mustContain(t, "summary", r.Stdout, "Roles file:  applied (missing only): 2 created, 2 unchanged",
			"  Created:         reader, reporting", "  Left unchanged:  app, postgres", "Databases (2 of 2 restored)")
		if !canLogIn(t, missing, "app", "app-target-pw") || canLogIn(t, missing, "app", "app-source-pw") {
			t.Error("app's password on the target changed")
		}
		if !canLogIn(t, missing, "postgres", missing.Password) {
			t.Error("postgres no longer accepts the target's password")
		}
		compareDatabases(t, src, "appdb", missing, "appdb")
	})

	t.Run("missing role is created", func(t *testing.T) {
		if !canLogIn(t, missing, "reporting", "reporting-pw") {
			t.Error("reporting cannot log in with the source's password")
		}
		if !isMember(t, missing, "reporting", "reader") {
			t.Error("reporting is not a member of reader")
		}
	})

	t.Run("roles file altered", func(t *testing.T) {
		key := prefix + "/" + serverName + "/" + id + "/globals.sql.zst"
		original := getObject(t, e, key)
		data := append([]byte(nil), original...)
		data[len(data)/2] ^= 0x01
		putObject(t, e, key, data)
		defer putObject(t, e, key, original)

		dbsBefore, rolesBefore := missing.databases(t), roleState(t, missing)
		r := e.run(mv, "restore", "--globals", "--rename", "appdb:appdb_new", "--databases", "appdb")
		if r.Code != 1 {
			t.Fatalf("want exit 1:\n%s", r)
		}
		mustContain(t, "error", r.Stderr, "checksum mismatch", "globals.sql.zst does not match the manifest", "nothing was applied")
		if r.Stdout != "" {
			t.Errorf("stdout = %q", r.Stdout)
		}
		if after := missing.databases(t); !reflect.DeepEqual(after, dbsBefore) {
			t.Errorf("databases changed: %v -> %v", dbsBefore, after)
		}
		if after := roleState(t, missing); !reflect.DeepEqual(after, rolesBefore) {
			t.Errorf("roles changed: %v -> %v", rolesBefore, after)
		}
	})

	replace, rv := newTarget("replace")
	t.Run("replace mode overwrites existing roles", func(t *testing.T) {
		r := e.run(rv, "restore", "--globals=replace")
		if r.Code != 0 {
			t.Fatalf("restore --globals=replace:\n%s", r)
		}
		mustContain(t, "summary", r.Stdout, "Roles file:  applied (replace): 2 created, 1 replaced, 1 unchanged",
			"  Left unchanged:  postgres", "Databases (2 of 2 restored)")
		if !canLogIn(t, replace, "app", "app-source-pw") {
			t.Error("app does not accept the source's password")
		}

		t.Run("replace mode keeps the connecting role", func(t *testing.T) {
			mustContain(t, "log", r.Stderr, "role postgres is left unchanged: the target connection logs in as postgres")
			if !canLogIn(t, replace, "postgres", replace.Password) || canLogIn(t, replace, "postgres", src.Password) {
				t.Error("postgres's password on the target changed")
			}
			compareDatabases(t, src, "appdb", replace, "appdb")
		})
	})
}
