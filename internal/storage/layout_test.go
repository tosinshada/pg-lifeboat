package storage

import (
	"strings"
	"testing"
	"testing/quick"
	"time"
)

func TestLayout(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 7, 2, 0, 0, 0, time.UTC)
	set := SetID(start)
	if set != "2026-12-07T020000Z" {
		t.Fatalf("set id = %q", set)
	}
	if got := SetID(start.In(time.FixedZone("x", 3600))); got != set {
		t.Errorf("set id depends on the time zone: %q", got)
	}

	tests := []struct {
		name   string
		layout Layout
		rel    string
		want   string
	}{
		{"manifest with prefix", Layout{Prefix: "pg", Server: "prod-main"}, ManifestName, "pg/prod-main/2026-12-07T020000Z/manifest.json"},
		{"globals with prefix", Layout{Prefix: "pg", Server: "prod-main"}, GlobalsName, "pg/prod-main/2026-12-07T020000Z/globals.sql.zst"},
		{"dump with prefix", Layout{Prefix: "pg", Server: "prod-main"}, DatabaseKey("app"), "pg/prod-main/2026-12-07T020000Z/databases/app.dump.zst"},
		{"nested prefix", Layout{Prefix: "backups/pg", Server: "a"}, ManifestName, "backups/pg/a/2026-12-07T020000Z/manifest.json"},
		{"no prefix", Layout{Server: "prod-main"}, ManifestName, "prod-main/2026-12-07T020000Z/manifest.json"},
	}
	for _, tt := range tests {
		if got := tt.layout.Key(set, tt.rel); got != tt.want {
			t.Errorf("%s: key = %q, want %q", tt.name, got, tt.want)
		}
	}
	if p := (Layout{Server: "prod-main"}).ServerPath(); p != "prod-main/" {
		t.Errorf("server path without prefix = %q", p)
	}
	// Servers sharing a bucket never share a path, even when one name is a
	// prefix of the other.
	if a, ab := (Layout{Server: "a"}).ServerPath(), (Layout{Server: "ab"}).ServerPath(); strings.HasPrefix(ab, a) {
		t.Errorf("path %q is a prefix of %q", a, ab)
	}
	if !ValidSetID(set) || ValidSetID("latest") || ValidSetID("2026-12-07") {
		t.Error("ValidSetID misclassifies")
	}
}

func TestDatabaseKeyEncoding(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"app_production": "databases/app_production.dump.zst",
		"sales/eu 2026":  "databases/sales%2Feu%202026.dump.zst",
		"App.v2-x":       "databases/App.v2-x.dump.zst",
		"100%":           "databases/100%25.dump.zst",
		"café":           "databases/caf%C3%A9.dump.zst",
		"..":             "databases/...dump.zst",
	}
	for name, want := range tests {
		if got := DatabaseKey(name); got != want {
			t.Errorf("DatabaseKey(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestDistinctNamesGiveDistinctKeys(t *testing.T) {
	t.Parallel()
	f := func(a, b string) bool {
		return a == b || EncodeName(a) != EncodeName(b)
	}
	if err := quick.Check(f, &quick.Config{MaxCount: 20000}); err != nil {
		t.Error(err)
	}
	// Names built to collide under a naive scheme.
	pairs := [][2]string{{"a%2Fb", "a/b"}, {"a b", "a%20b"}, {"x%", "x%25"}}
	for _, p := range pairs {
		if EncodeName(p[0]) == EncodeName(p[1]) {
			t.Errorf("%q and %q collide", p[0], p[1])
		}
	}
}
