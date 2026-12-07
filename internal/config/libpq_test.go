package config

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// caFile writes a self-signed CA certificate into a directory whose name
// contains a space and returns its path. pgx reads sslrootcert while
// parsing, so the file must exist.
func caFile(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "a dir")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	p := filepath.ToSlash(filepath.Join(dir, "ca.pem"))
	if err := os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func loadKW(t *testing.T, vars map[string]string) Connection {
	t.Helper()
	cfg, err := Load(env(vars), ProfileCheck)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return cfg.Connection
}

func TestKeywordSet(t *testing.T) {
	t.Parallel()
	ca := caFile(t)
	tests := []struct {
		name string
		conn string
		want keywords
	}{
		{
			name: "single host URL",
			conn: "postgres://backup:pw@db.example.com:5433/app?sslmode=verify-full&sslrootcert=" + queryEscape(ca),
			want: keywords{"user": "backup", "password": "pw", "host": "db.example.com", "port": "5433", "dbname": "app",
				"sslmode": "verify-full", "sslrootcert": ca},
		},
		{
			name: "multi-host URL",
			conn: "postgresql://u:p@db1.example.com:5432,db2.example.com:5433,[2001:db8::1]/app?target_session_attrs=read-write",
			want: keywords{"user": "u", "password": "p", "host": "db1.example.com,db2.example.com,2001:db8::1",
				"port": "5432,5433,", "dbname": "app", "target_session_attrs": "read-write"},
		},
		{
			name: "percent-encoded password",
			conn: "postgres://u:p%40ss%3Aw%2Frd%20x@h/my%20db",
			want: keywords{"user": "u", "password": "p@ss:w/rd x", "host": "h", "dbname": "my db"},
		},
		{
			name: "keyword form with quoting",
			conn: `host=h user='u x' password='it\'s \\ q' dbname = app sslmode=require application_name=a\ b`,
			want: keywords{"host": "h", "user": "u x", "password": `it's \ q`, "dbname": "app", "sslmode": "require", "application_name": "a b"},
		},
		{
			name: "URL without user takes the resolved user",
			conn: "postgres://h:5432/app",
			want: nil, // checked below: user is present
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := loadKW(t, map[string]string{EnvDatabaseURL: tt.conn, EnvServerName: "x"})
			if tt.want == nil {
				if c.kw["user"] == "" {
					t.Errorf("keyword set %v has no user", keys(c.kw))
				}
				return
			}
			if !reflect.DeepEqual(c.kw, tt.want) {
				t.Errorf("keywords = %v, want %v", c.kw, tt.want)
			}
		})
	}
}

func keys(kw keywords) []string {
	var out []string
	for k := range kw {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func TestURLAndKeywordFormsAgree(t *testing.T) {
	t.Parallel()
	ca := caFile(t)
	pairs := [][2]string{
		{
			"postgres://backup:s%27cr%5Cet@db.example.com:5433/app?sslmode=verify-full&sslrootcert=" + queryEscape(ca),
			`user=backup password='s\'cr\\et' host=db.example.com port=5433 dbname=app sslmode=verify-full sslrootcert='` + ca + `'`,
		},
		{
			"postgres://u:p@a.example.com:5432,b.example.com:5433/db",
			"user=u password=p host=a.example.com,b.example.com port=5432,5433 dbname=db",
		},
	}
	for _, p := range pairs {
		a := loadKW(t, map[string]string{EnvDatabaseURL: p[0], EnvServerName: "x"})
		b := loadKW(t, map[string]string{EnvDatabaseURL: p[1], EnvServerName: "x"})
		if !reflect.DeepEqual(a.kw, b.kw) {
			t.Errorf("URL form %v != keyword form %v", a.kw, b.kw)
		}
		if a.ToolConnInfo("") != b.ToolConnInfo("") {
			t.Errorf("rendered forms differ:\n%s\n%s", a.ToolConnInfo(""), b.ToolConnInfo(""))
		}
	}
}

func TestPGVariablesFallbackKeywords(t *testing.T) {
	t.Parallel()
	ca := caFile(t)
	c := loadKW(t, map[string]string{
		"PGHOST": "pg.example.net", "PGUSER": "alice", "PGPASSWORD": `it's\secret`,
		"PGPORT": "6543", "PGSSLMODE": "require", "PGSSLROOTCERT": ca,
	})
	want := keywords{"host": "pg.example.net", "user": "alice", "password": `it's\secret`, "port": "6543",
		"sslmode": "require", "sslrootcert": ca}
	if !reflect.DeepEqual(c.kw, want) {
		t.Errorf("keywords = %v, want %v", c.kw, want)
	}
}

func TestPGVariablesFillUnsetKeywords(t *testing.T) {
	t.Parallel()
	c := loadKW(t, map[string]string{
		EnvDatabaseURL: "postgres://u:p@h/db?sslmode=disable",
		"PGSSLMODE":    "require", "PGAPPNAME": "fromenv",
	})
	if c.kw["sslmode"] != "disable" || c.kw["application_name"] != "fromenv" {
		t.Errorf("keywords = %v", c.kw)
	}
}

func TestToolConnInfo(t *testing.T) {
	t.Parallel()
	const password = "pw with 'quote' and \\ slash"
	ca := caFile(t)
	c := loadKW(t, map[string]string{
		EnvDatabaseURL: "host=db.example.com user='back up' password='pw with \\'quote\\' and \\\\ slash' " +
			"dbname=postgres sslmode=verify-full sslrootcert='" + ca + "' sslpassword=keypw",
		EnvServerName: "x",
	})
	if c.Password() != password {
		t.Fatalf("password = %q", c.Password())
	}
	info := c.ToolConnInfo("sales/eu 'x'")
	want := `dbname='sales/eu \'x\'' host='db.example.com' sslmode='verify-full' sslrootcert='` + ca + `' user='back up'`
	if info != want {
		t.Errorf("conninfo:\n got %s\nwant %s", info, want)
	}
	for _, secret := range []string{"pw with", "keypw", "password", "sslpassword"} {
		if strings.Contains(info, secret) {
			t.Errorf("conninfo %q contains %q", info, secret)
		}
	}
	// The rendered form parses back to the same values.
	back, err := tokenizeKeywords(info)
	if err != nil {
		t.Fatal(err)
	}
	if back["dbname"] != "sales/eu 'x'" || back["user"] != "back up" || back["sslrootcert"] != ca {
		t.Errorf("round trip = %v", back)
	}
	if got := c.ToolConnInfo(""); !strings.HasPrefix(got, "dbname='postgres' ") {
		t.Errorf("default dbname not kept: %s", got)
	}

	env := c.ToolSecretEnv()
	wantEnv := []string{"PGPASSWORD=" + password, "PGSSLPASSWORD=keypw"}
	if !reflect.DeepEqual(env, wantEnv) {
		t.Errorf("secret env = %q, want %q", env, wantEnv)
	}
}

func TestToolSecretEnvWithoutPassword(t *testing.T) {
	t.Parallel()
	c := loadKW(t, map[string]string{EnvDatabaseURL: "postgres://u@h/db", EnvServerName: "x"})
	if env := c.ToolSecretEnv(); len(env) != 0 {
		t.Errorf("secret env = %q, want none", env)
	}
}

func TestTokenizerRejectsMalformed(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"host", "host=", "=x", "host='unterminated", "a=b c"} {
		if _, err := tokenizeKeywords(bad); err == nil && bad != "host=" {
			t.Errorf("tokenizeKeywords(%q): expected an error", bad)
		}
	}
}

// queryEscape percent-encodes a query value the way libpq decodes it, with
// spaces as %20 rather than '+'.
func queryEscape(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}
