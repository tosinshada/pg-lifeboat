//go:build integration

package pgserver_test

import (
	"context"
	"net"
	"reflect"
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
	})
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
			"app":       {Name: "app", Owner: "app_owner", Encoding: "UTF8", Collate: "en_US.utf8", CType: "en_US.utf8", AllowConn: true},
			"legacy":    {Name: "legacy", Owner: "legacy_owner", Encoding: "LATIN1", Collate: "C", CType: "C", AllowConn: true},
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
