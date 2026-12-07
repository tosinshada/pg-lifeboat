//go:build integration

package pgserver_test

import (
	"context"
	"errors"
	"net"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tosinshada/pg-lifeboat/internal/config"
	"github.com/tosinshada/pg-lifeboat/internal/pgserver"
	"github.com/tosinshada/pg-lifeboat/internal/selection"
	"github.com/tosinshada/pg-lifeboat/internal/testpg"
)

func connection(t *testing.T, url string) config.Connection {
	t.Helper()
	cfg, err := config.Load(func(name string) (string, bool) {
		if name == config.EnvDatabaseURL {
			return url, true
		}
		return "", false
	}, config.ProfileCheck)
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Connection
}

func names(dbs []pgserver.Database) []string {
	var out []string
	for _, d := range dbs {
		out = append(out, d.Name)
	}
	return out
}

func TestDiscovery(t *testing.T) {
	srv := testpg.Start(t, "integration-pw")
	ctx := context.Background()

	sess, err := pgserver.Connect(ctx, connection(t, srv.URL), 30*time.Second)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close(context.Background()) })

	t.Run("version", func(t *testing.T) {
		v, err := sess.Version(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if v.Major != srv.Major {
			t.Errorf("major = %d, want %d", v.Major, srv.Major)
		}
		if !strings.HasPrefix(v.Full, strconv.Itoa(srv.Major)) {
			t.Errorf("full version %q does not start with %d", v.Full, srv.Major)
		}
	})

	listing, err := sess.Databases(ctx)
	if err != nil {
		t.Fatalf("listing: %v", err)
	}

	t.Run("listing metadata", func(t *testing.T) {
		byName := map[string]pgserver.Database{}
		for _, d := range listing {
			byName[d.Name] = d
		}
		want := map[string]pgserver.Database{
			"app":       {Name: "app", Owner: "app_owner", Encoding: "UTF8", Collate: "en_US.utf8", CType: "en_US.utf8", LocaleProvider: "libc", AllowConn: true},
			"legacy":    {Name: "legacy", Owner: "legacy_owner", Encoding: "LATIN1", Collate: "C", CType: "C", LocaleProvider: "libc", AllowConn: true},
			"template0": {IsTemplate: true, AllowConn: false},
			"template1": {IsTemplate: true, AllowConn: true},
			"locked":    {AllowConn: false},
		}
		for name, w := range want {
			got, ok := byName[name]
			if !ok {
				t.Errorf("database %s not listed", name)
				continue
			}
			if got.IsTemplate != w.IsTemplate || got.AllowConn != w.AllowConn {
				t.Errorf("%s: template=%v allowconn=%v, want %v %v", name, got.IsTemplate, got.AllowConn, w.IsTemplate, w.AllowConn)
			}
			if w.Owner != "" && !reflect.DeepEqual(got, w) {
				t.Errorf("%s = %+v, want %+v", name, got, w)
			}
		}
		for i := 1; i < len(listing); i++ {
			if listing[i-1].Name >= listing[i].Name {
				t.Errorf("listing not ordered by name: %v", names(listing))
				break
			}
		}
	})

	t.Run("libc provider everywhere by default", func(t *testing.T) {
		for _, d := range listing {
			if d.LocaleProvider != pgserver.ProviderLibc || d.Locale != "" || d.ICURules != "" {
				t.Errorf("%s: provider %q locale %q rules %q, want libc with no locale", d.Name, d.LocaleProvider, d.Locale, d.ICURules)
			}
		}
	})

	t.Run("all selection", func(t *testing.T) {
		got, err := selection.Select(listing, selection.Rules{All: true})
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"App", "app", "legacy", "postgres"}; !reflect.DeepEqual(names(got), want) {
			t.Errorf("selected %v, want %v", names(got), want)
		}
	})

	t.Run("named selection", func(t *testing.T) {
		got, err := selection.Select(listing, selection.Rules{Names: []string{"legacy", "app"}})
		if err != nil {
			t.Fatal(err)
		}
		if want := []string{"app", "legacy"}; !reflect.DeepEqual(names(got), want) {
			t.Errorf("selected %v, want %v", names(got), want)
		}
	})

	t.Run("missing name", func(t *testing.T) {
		_, err := selection.Select(listing, selection.Rules{Names: []string{"app", "ghost", "locked"}})
		if err == nil || !strings.Contains(err.Error(), "ghost does not exist") || !strings.Contains(err.Error(), "locked does not allow connections") {
			t.Errorf("error = %v", err)
		}
	})

	t.Run("wrong password", func(t *testing.T) {
		url := strings.Replace(srv.URL, ":"+srv.Password+"@", ":wrong-password@", 1)
		_, err := pgserver.Connect(ctx, connection(t, url), 30*time.Second)
		if err == nil {
			t.Fatal("expected an error")
		}
		if !strings.Contains(err.Error(), `authentication failed for user "postgres"`) {
			t.Errorf("error = %v", err)
		}
		if !strings.Contains(err.Error(), net.JoinHostPort(srv.Host, strconv.Itoa(srv.Port))) {
			t.Errorf("error %v does not name host and port", err)
		}
		if strings.Contains(err.Error(), "wrong-password") {
			t.Errorf("error %v contains the password", err)
		}
	})

	t.Run("unreachable port", func(t *testing.T) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := l.Addr().(*net.TCPAddr).Port
		_ = l.Close()
		url := "postgres://postgres:" + srv.Password + "@127.0.0.1:" + strconv.Itoa(port) + "/postgres?sslmode=disable"
		_, err = pgserver.Connect(ctx, connection(t, url), 10*time.Second)
		if err == nil {
			t.Fatal("expected an error")
		}
		if !strings.Contains(err.Error(), "127.0.0.1:"+strconv.Itoa(port)) {
			t.Errorf("error %v does not name host and port", err)
		}
	})
}

func TestICUDatabase(t *testing.T) {
	srv := testpg.Start(t, "integration-pw")
	if srv.Major < 15 {
		t.Skipf("PostgreSQL %d has no locale providers", srv.Major)
	}
	srv.Exec(t, `CREATE DATABASE icu_db LOCALE_PROVIDER icu ICU_LOCALE 'en-US' LOCALE 'en_US.utf8' TEMPLATE template0`)
	ctx := context.Background()
	sess, err := pgserver.Connect(ctx, connection(t, srv.URL), 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sess.Close(context.Background()) })
	listing, err := sess.Databases(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range listing {
		if d.Name != "icu_db" {
			continue
		}
		if d.LocaleProvider != pgserver.ProviderICU || d.Locale != "en-US" {
			t.Errorf("icu_db: provider %q locale %q, want icu en-US", d.LocaleProvider, d.Locale)
		}
		return
	}
	t.Error("icu_db not listed")
}

func TestRolePasswordVisibility(t *testing.T) {
	srv := testpg.Start(t, "integration-pw")
	srv.Exec(t, `CREATE ROLE plain LOGIN PASSWORD 'plain-pw'`)
	ctx := context.Background()
	for _, tc := range []struct {
		url  string
		want bool
	}{
		{srv.URL, true},
		{srv.URLAs("plain", "plain-pw", "postgres"), false},
	} {
		sess, err := pgserver.Connect(ctx, connection(t, tc.url), 30*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		got, err := sess.RolePasswordsReadable(ctx)
		_ = sess.Close(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Errorf("readable = %v, want %v", got, tc.want)
		}
	}
}

func TestSessionUser(t *testing.T) {
	srv := testpg.Start(t, "integration-pw")
	srv.Exec(t, `CREATE ROLE plain LOGIN PASSWORD 'plain-pw'`)
	ctx := context.Background()
	for _, tc := range []struct {
		url  string
		want string
	}{
		{srv.URL, "postgres"},
		{srv.URLAs("plain", "plain-pw", "postgres"), "plain"},
	} {
		sess, err := pgserver.Connect(ctx, connection(t, tc.url), 30*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		got, err := sess.SessionUser(ctx)
		_ = sess.Close(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Errorf("session user = %q, want %q", got, tc.want)
		}
	}
}

func TestTargetState(t *testing.T) {
	srv := testpg.Start(t, "integration-pw")
	srv.Exec(t,
		`CREATE DATABASE fresh`,
		`CREATE DATABASE with_table`,
		`CREATE DATABASE with_extension`,
		`CREATE DATABASE with_schema`,
		`CREATE DATABASE with_function`,
		`CREATE DATABASE with_type`,
	)
	srv.ExecIn(t, "with_table", `CREATE TABLE t (id int)`)
	srv.ExecIn(t, "with_extension", `CREATE EXTENSION citext`, `CREATE EXTENSION hstore`)
	srv.ExecIn(t, "with_schema", `CREATE SCHEMA s`)
	srv.ExecIn(t, "with_function", `CREATE FUNCTION f() RETURNS int LANGUAGE sql AS 'SELECT 1'`)
	srv.ExecIn(t, "with_type", `CREATE TYPE mood AS ENUM ('ok')`)

	ctx := context.Background()
	conn := connection(t, srv.URL)
	for db, want := range map[string]bool{
		"fresh": true, "with_extension": true, "postgres": true,
		"with_table": false, "with_schema": false, "with_function": false, "with_type": false,
	} {
		sess, err := pgserver.ConnectDatabase(ctx, conn, db, 30*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		got, err := sess.IsEmpty(ctx)
		if err != nil {
			t.Fatal(err)
		}
		cur, err := sess.CurrentDatabase(ctx)
		_ = sess.Close(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if cur != db {
			t.Errorf("current database = %q, want %q", cur, db)
		}
		if got != want {
			t.Errorf("%s: empty = %v, want %v", db, got, want)
		}
	}

	sess, err := pgserver.Connect(ctx, conn, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sess.Close(context.Background()) })
	roles, err := sess.RoleNames(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []string{"postgres", "app_owner", "legacy_owner"} {
		if !slices.Contains(roles, r) {
			t.Errorf("roles %v lack %s", roles, r)
		}
	}
}

func TestCreateAndDropDatabase(t *testing.T) {
	srv := testpg.Start(t, "integration-pw")
	ctx := context.Background()
	sess, err := pgserver.Connect(ctx, connection(t, srv.URL), 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sess.Close(context.Background()) })

	specs := []pgserver.DatabaseSpec{
		{Name: `it's "odd"`, Owner: "app_owner", Encoding: "LATIN1", Collate: "C", CType: "C", LocaleProvider: pgserver.ProviderLibc},
	}
	if srv.Major >= 16 {
		specs = append(specs, pgserver.DatabaseSpec{Name: "icu_copy", Owner: "app_owner", Encoding: "UTF8", Collate: "en_US.utf8", CType: "en_US.utf8",
			LocaleProvider: pgserver.ProviderICU, Locale: "en-US", ICURules: "&a < g"})
	}
	if srv.Major >= 17 {
		specs = append(specs, pgserver.DatabaseSpec{Name: "builtin_copy", Owner: "app_owner", Encoding: "UTF8", Collate: "C", CType: "C",
			LocaleProvider: pgserver.ProviderBuiltin, Locale: "C.UTF-8"})
	}
	for _, spec := range specs {
		if err := sess.CreateDatabase(ctx, spec, false); err != nil {
			t.Fatal(err)
		}
	}
	listing, err := sess.Databases(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, spec := range specs {
		found := false
		for _, d := range listing {
			if d.Name != spec.Name {
				continue
			}
			found = true
			got := pgserver.DatabaseSpec{Name: d.Name, Owner: d.Owner, Encoding: d.Encoding, Collate: d.Collate, CType: d.CType,
				LocaleProvider: d.LocaleProvider, Locale: d.Locale, ICURules: d.ICURules}
			if got != spec {
				t.Errorf("created %+v, want %+v", got, spec)
			}
		}
		if !found {
			t.Errorf("%s was not created", spec.Name)
		}
	}

	// A second session holds the database open: dropping it is refused as
	// in use, and the database is unchanged.
	other, err := pgserver.ConnectDatabase(ctx, connection(t, srv.URL), specs[0].Name, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	err = sess.DropDatabase(ctx, specs[0].Name)
	if !errors.Is(err, pgserver.ErrInUse) {
		t.Errorf("drop while in use: %v, want ErrInUse", err)
	}
	_ = other.Close(ctx)
	if err := sess.DropDatabase(ctx, specs[0].Name); err != nil {
		t.Errorf("drop after disconnect: %v", err)
	}
}
