package config

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// env returns a LookupFunc backed by a map.
func env(vars map[string]string) LookupFunc {
	return func(name string) (string, bool) {
		v, ok := vars[name]
		return v, ok
	}
}

const testURL = "postgres://backup:s3cr3t@db.internal.example.com:5432/postgres?sslmode=disable"

func mustLoad(t *testing.T, vars map[string]string) *Config {
	t.Helper()
	cfg, err := Load(env(vars), ProfileCheck)
	if err != nil {
		t.Fatalf("Load: unexpected error: %v", err)
	}
	return cfg
}

func mustFail(t *testing.T, vars map[string]string) *Error {
	t.Helper()
	cfg, err := Load(env(vars), ProfileCheck)
	if err == nil {
		t.Fatalf("Load: expected an error, got config %v", cfg)
	}
	var cerr *Error
	if !errors.As(err, &cerr) {
		t.Fatalf("Load: error %T is not *config.Error: %v", err, err)
	}
	return cerr
}

func TestDefaultsApplyWhenOptionalVariablesAreUnset(t *testing.T) {
	t.Parallel()
	cfg := mustLoad(t, map[string]string{EnvDatabaseURL: testURL})

	if !cfg.Databases.All || len(cfg.Databases.Names) != 0 {
		t.Errorf("selection = %+v, want all", cfg.Databases)
	}
	if len(cfg.ExcludeDatabases) != 0 {
		t.Errorf("exclusions = %v, want none", cfg.ExcludeDatabases)
	}
	if cfg.ConnectTimeout != 30*time.Second {
		t.Errorf("connect timeout = %s, want 30s", cfg.ConnectTimeout)
	}
	if cfg.LogLevel != slog.LevelInfo {
		t.Errorf("log level = %s, want info", cfg.LogLevel)
	}
	if cfg.LogFormat != "text" {
		t.Errorf("log format = %q, want text", cfg.LogFormat)
	}
	if cfg.PGClientRoot != "/usr/lib/postgresql" {
		t.Errorf("client root = %q, want /usr/lib/postgresql", cfg.PGClientRoot)
	}
}

func TestListValues(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		vars    map[string]string
		want    DatabaseSelection
		exclude []string
	}{
		{
			name: "whitespace and duplicates tolerated",
			vars: map[string]string{EnvDatabases: " app , analytics,,app "},
			want: DatabaseSelection{Names: []string{"app", "analytics"}},
		},
		{
			name: "all is case-insensitive",
			vars: map[string]string{EnvDatabases: " ALL "},
			want: DatabaseSelection{All: true},
		},
		{
			name:    "exclusions parsed the same way",
			vars:    map[string]string{EnvExcludeDatabases: "scratch, ,scratch,tmp"},
			want:    DatabaseSelection{All: true},
			exclude: []string{"scratch", "tmp"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tt.vars[EnvDatabaseURL] = testURL
			cfg := mustLoad(t, tt.vars)
			if !reflect.DeepEqual(cfg.Databases, tt.want) {
				t.Errorf("selection = %+v, want %+v", cfg.Databases, tt.want)
			}
			if !reflect.DeepEqual(cfg.ExcludeDatabases, tt.exclude) {
				t.Errorf("exclusions = %v, want %v", cfg.ExcludeDatabases, tt.exclude)
			}
		})
	}
}

func TestEmptyDatabaseListIsInvalid(t *testing.T) {
	t.Parallel()
	err := mustFail(t, map[string]string{EnvDatabaseURL: testURL, EnvDatabases: " , ,"})
	if !strings.Contains(err.Error(), EnvDatabases) {
		t.Errorf("error %q does not name %s", err, EnvDatabases)
	}
}

func writeFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSecretsFromFiles(t *testing.T) {
	t.Parallel()

	t.Run("value read from file with trailing newline removed", func(t *testing.T) {
		t.Parallel()
		for _, ending := range []string{"\n", "\r\n", ""} {
			p := writeFile(t, testURL+ending)
			cfg := mustLoad(t, map[string]string{EnvDatabaseURL + "_FILE": p})
			if got := cfg.Connection.Host(); got != "db.internal.example.com" {
				t.Errorf("ending %q: host = %q", ending, got)
			}
			if got := cfg.Connection.Password(); got != "s3cr3t" {
				t.Errorf("ending %q: password not read correctly", ending)
			}
		}
	})

	t.Run("only one trailing line ending removed", func(t *testing.T) {
		t.Parallel()
		// A trailing blank line makes the keyword/value password end in a newline,
		// which shows the second newline was kept.
		p := writeFile(t, "host=h user=u password='pw\n'\n")
		cfg := mustLoad(t, map[string]string{EnvDatabaseURL + "_FILE": p})
		if got := cfg.Connection.Password(); got != "pw\n" {
			t.Errorf("password = %q, want %q", got, "pw\n")
		}
	})

	t.Run("both forms set", func(t *testing.T) {
		t.Parallel()
		p := writeFile(t, testURL)
		err := mustFail(t, map[string]string{EnvDatabaseURL: testURL, EnvDatabaseURL + "_FILE": p})
		msg := err.Error()
		if !strings.Contains(msg, "only one of PGL_DATABASE_URL and PGL_DATABASE_URL_FILE may be set") {
			t.Errorf("error %q does not state that only one may be set", msg)
		}
		if len(err.Problems) != 1 {
			t.Errorf("problems = %q, want exactly one", err.Problems)
		}
	})

	t.Run("file cannot be read", func(t *testing.T) {
		t.Parallel()
		missing := filepath.Join(t.TempDir(), "does-not-exist")
		err := mustFail(t, map[string]string{EnvDatabaseURL + "_FILE": missing})
		msg := err.Error()
		if !strings.Contains(msg, "PGL_DATABASE_URL_FILE") || !strings.Contains(msg, missing) {
			t.Errorf("error %q does not name the variable and path", msg)
		}
		if len(err.Problems) != 1 {
			t.Errorf("problems = %q, want exactly one", err.Problems)
		}
	})
}

func TestStandardPGVariablesFallback(t *testing.T) {
	t.Parallel()

	t.Run("connection from PG variables", func(t *testing.T) {
		t.Parallel()
		cfg := mustLoad(t, map[string]string{
			"PGHOST":     "pg.example.net",
			"PGUSER":     "alice",
			"PGPASSWORD": "it's\\secret",
			"PGPORT":     "6543",
		})
		c := cfg.Connection
		if c.Host() != "pg.example.net" || c.User() != "alice" || c.Port() != 6543 {
			t.Errorf("target = %s@%s:%d", c.User(), c.Host(), c.Port())
		}
		if c.Password() != "it's\\secret" {
			t.Errorf("password not carried over from PGPASSWORD")
		}
		if cfg.ServerName != "pg.example.net" {
			t.Errorf("server name = %q", cfg.ServerName)
		}
	})

	t.Run("PGL_DATABASE_URL takes precedence over PG variables", func(t *testing.T) {
		t.Parallel()
		cfg := mustLoad(t, map[string]string{EnvDatabaseURL: testURL, "PGHOST": "other.example.net"})
		if got := cfg.Connection.Host(); got != "db.internal.example.com" {
			t.Errorf("host = %q", got)
		}
	})

	t.Run("no connection settings at all", func(t *testing.T) {
		t.Parallel()
		err := mustFail(t, map[string]string{"PGUSER": "alice"})
		if !strings.Contains(err.Error(), "PGL_DATABASE_URL is required") {
			t.Errorf("error %q does not name PGL_DATABASE_URL as required", err)
		}
	})
}

func TestUnparseableConnectionStringIsNotEchoed(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{
		"postgres://user:hunter2@host:notaport/db",
		"host=h password=hunter2 port=notaport",
		"postgres://user:hunter2@host/db?sslmode=bogus",
	} {
		err := mustFail(t, map[string]string{EnvDatabaseURL: bad})
		msg := err.Error()
		if !strings.Contains(msg, EnvDatabaseURL) {
			t.Errorf("error %q does not name %s", msg, EnvDatabaseURL)
		}
		for _, fragment := range []string{"hunter2", bad, "notaport", "bogus"} {
			if strings.Contains(msg, fragment) {
				t.Errorf("error %q echoes %q", msg, fragment)
			}
		}
	}
}

func TestSeveralProblemsReportedTogether(t *testing.T) {
	t.Parallel()
	err := mustFail(t, map[string]string{
		EnvDatabaseURL:    testURL,
		EnvLogLevel:       "loud",
		EnvConnectTimeout: "soon",
	})
	msg := err.Error()
	for _, name := range []string{EnvLogLevel, EnvConnectTimeout} {
		if !strings.Contains(msg, name) {
			t.Errorf("error %q does not name %s", msg, name)
		}
	}
}

func TestValidation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		vars  map[string]string
		names []string
	}{
		{"bad log format", map[string]string{EnvLogFormat: "xml"}, []string{EnvLogFormat}},
		{"zero timeout", map[string]string{EnvConnectTimeout: "0s"}, []string{EnvConnectTimeout}},
		{"relative client root", map[string]string{EnvPGClientRoot: "lib/postgresql"}, []string{EnvPGClientRoot}},
		{"everything wrong", map[string]string{
			EnvLogFormat: "xml", EnvLogLevel: "trace", EnvConnectTimeout: "-1s",
			EnvPGClientRoot: "rel", EnvServerName: "a/b",
		}, []string{EnvLogFormat, EnvLogLevel, EnvConnectTimeout, EnvPGClientRoot, EnvServerName}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tt.vars[EnvDatabaseURL] = testURL
			err := mustFail(t, tt.vars)
			if len(err.Problems) != len(tt.names) {
				t.Errorf("problems = %q, want %d", err.Problems, len(tt.names))
			}
			for _, name := range tt.names {
				if !strings.Contains(err.Error(), name) {
					t.Errorf("error %q does not name %s", err, name)
				}
			}
		})
	}
}

func TestValidSettingsAccepted(t *testing.T) {
	t.Parallel()
	cfg := mustLoad(t, map[string]string{
		EnvDatabaseURL:    testURL,
		EnvLogLevel:       "DEBUG",
		EnvLogFormat:      "json",
		EnvConnectTimeout: "1m30s",
		EnvPGClientRoot:   "/opt/pg",
	})
	if cfg.LogLevel != slog.LevelDebug || cfg.LogFormat != "json" ||
		cfg.ConnectTimeout != 90*time.Second || cfg.PGClientRoot != "/opt/pg" {
		t.Errorf("config = %v", cfg)
	}
}

func TestServerName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		vars    map[string]string
		want    string
		wantErr string
	}{
		{
			name: "explicit name",
			vars: map[string]string{EnvDatabaseURL: testURL, EnvServerName: "prod-main"},
			want: "prod-main",
		},
		{
			name: "derived name",
			vars: map[string]string{EnvDatabaseURL: testURL},
			want: "db.internal.example.com",
		},
		{
			name: "derived name replaces disallowed characters",
			vars: map[string]string{EnvDatabaseURL: "postgres://u@[::1]:5432/db"},
			want: "--1",
		},
		{
			name:    "invalid explicit name",
			vars:    map[string]string{EnvDatabaseURL: testURL, EnvServerName: "prod/main"},
			wantErr: "PGL_SERVER_NAME: \"prod/main\" is invalid; use 1 to 63 letters, digits, '.', '_' or '-'",
		},
		{
			name:    "dot-dot rejected",
			vars:    map[string]string{EnvDatabaseURL: testURL, EnvServerName: ".."},
			wantErr: EnvServerName,
		},
		{
			name:    "too long rejected",
			vars:    map[string]string{EnvDatabaseURL: testURL, EnvServerName: strings.Repeat("a", 64)},
			wantErr: EnvServerName,
		},
		{
			name:    "multiple hosts without a name",
			vars:    map[string]string{EnvDatabaseURL: "postgres://u:p@db1.example.com,db2.example.com/db?sslmode=disable"},
			wantErr: "PGL_SERVER_NAME is required when the connection lists several hosts",
		},
		{
			name: "multiple hosts with a name",
			vars: map[string]string{
				EnvDatabaseURL: "postgres://u:p@db1.example.com,db2.example.com/db?sslmode=disable",
				EnvServerName:  "cluster-a",
			},
			want: "cluster-a",
		},
		{
			name:    "unix socket without a name",
			vars:    map[string]string{EnvDatabaseURL: "host=/var/run/postgresql user=u"},
			wantErr: "PGL_SERVER_NAME is required when connecting through a Unix socket",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg, err := Load(env(tt.vars), ProfileCheck)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if cfg.ServerName != tt.want {
				t.Errorf("server name = %q, want %q", cfg.ServerName, tt.want)
			}
		})
	}
}

func TestRedaction(t *testing.T) {
	t.Parallel()
	const password = "s3cr3t-marker"
	cfg := mustLoad(t, map[string]string{
		EnvDatabaseURL: "postgres://backup:" + password + "@db.example.com:5433/app?sslmode=require",
	})

	want := "backup@db.example.com:5433/app?sslmode=require"
	if got := cfg.Connection.Redacted(); got != want {
		t.Errorf("Redacted() = %q, want %q", got, want)
	}

	outputs := map[string]string{
		"%v config":      fmt.Sprintf("%v", cfg),
		"%+v config":     fmt.Sprintf("%+v", cfg),
		"%#v config":     fmt.Sprintf("%#v", cfg),
		"%v *config":     fmt.Sprintf("%v", *cfg),
		"%+v *config":    fmt.Sprintf("%+v", *cfg),
		"%#v *config":    fmt.Sprintf("%#v", *cfg),
		"%s connection":  fmt.Sprintf("%s", cfg.Connection), //nolint:staticcheck // exercises the %s verb on purpose
		"%+v connection": fmt.Sprintf("%+v", cfg.Connection),
		"%#v connection": fmt.Sprintf("%#v", cfg.Connection),
		"error wrapping": fmt.Errorf("context: %v", cfg.Connection).Error(),
	}
	for _, format := range []string{"text", "json"} {
		var buf bytes.Buffer
		var h slog.Handler = slog.NewTextHandler(&buf, nil)
		if format == "json" {
			h = slog.NewJSONHandler(&buf, nil)
		}
		logger := slog.New(h)
		logger.Info("config", "config", cfg, "deref", *cfg, "conn", cfg.Connection)
		logger.Info("group", slog.Any("c", cfg.Connection))
		outputs["slog "+format] = buf.String()
	}

	for name, out := range outputs {
		if strings.Contains(out, password) {
			t.Errorf("%s output contains the password: %s", name, out)
		}
	}
	if !strings.Contains(outputs["%v config"], want) {
		t.Errorf("%%v output %q does not show the redacted target", outputs["%v config"])
	}
}

func TestKeywordFormSSLModeDisplayed(t *testing.T) {
	t.Parallel()
	cfg := mustLoad(t, map[string]string{EnvDatabaseURL: "host=db.example.com user=u password=p sslmode='verify-full' dbname=x"})
	if got, want := cfg.Connection.Redacted(), "u@db.example.com:5432/x?sslmode=verify-full"; got != want {
		t.Errorf("Redacted() = %q, want %q", got, want)
	}
}
