package restore

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/tosinshada/pg-lifeboat/internal/manifest"
	"github.com/tosinshada/pg-lifeboat/internal/pgserver"
	"github.com/tosinshada/pg-lifeboat/internal/storage"
	"github.com/tosinshada/pg-lifeboat/internal/storage/storagetest"
)

func stored(name, owner string) manifest.Database {
	return manifest.Database{Name: name, Status: manifest.EntryOK, Key: storage.DatabaseKey(name), Owner: owner}
}

func failedDB(name string) manifest.Database {
	return manifest.Database{Name: name, Status: manifest.EntryFailed, Error: "boom", Owner: "o"}
}

func set(major int, dbs ...manifest.Database) *manifest.Manifest {
	yes := true
	return &manifest.Manifest{
		FormatVersion: 1, SetID: "2026-12-07T020000Z",
		Server:    manifest.Server{Name: "prod", Version: "x", VersionNum: major * 10000},
		Globals:   manifest.Globals{Status: manifest.EntryOK, Key: storage.GlobalsName, RolePasswords: &yes},
		Databases: dbs,
	}
}

func target(major int, dbs ...TargetDatabase) Target {
	t := Target{
		Version:      pgserver.Version{Major: major, Num: major * 10000},
		Databases:    map[string]TargetDatabase{"postgres": {Name: "postgres", Empty: true}},
		Roles:        []string{"postgres", "o"},
		ConnDatabase: "postgres",
		SessionUser:  "postgres",
	}
	for _, d := range dbs {
		t.Databases[d.Name] = d
	}
	return t
}

type planned struct {
	Source, Target string
	Mode           Mode
	Drop           bool
}

func items(p *Plan) []planned {
	var out []planned
	for _, it := range p.Items {
		out = append(out, planned{it.Source.Name, it.Target, it.Mode, it.Drop})
	}
	return out
}

// rolesInput parses a roles file for Build.
func rolesInput(t *testing.T, content string) RolesInput {
	t.Helper()
	f, err := ParseRolesFile([]byte(content))
	return RolesInput{File: f, Err: err}
}

func TestBuildRefusals(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		m      *manifest.Manifest
		opts   Options
		target Target
		roles  string
		want   []string
	}{
		{
			name: "database not in the set", m: set(17, stored("app", "o")), target: target(17),
			opts: Options{Databases: []string{"app", "ghost", "phantom"}},
			want: []string{"not in set 2026-12-07T020000Z: ghost, phantom"},
		},
		{
			name: "named database failed at backup", m: set(17, stored("a", "o"), failedDB("b")), target: target(17),
			opts: Options{Databases: []string{"b"}},
			want: []string{"failed at backup and not available in set 2026-12-07T020000Z: b"},
		},
		{
			name: "downgrade refused", m: set(17, stored("app", "o")), target: target(15),
			want: []string{"taken from PostgreSQL 17 and the target server runs PostgreSQL 15"},
		},
		{
			name: "target outside the supported range", m: set(14, stored("app", "o")), target: target(13),
			want: []string{"PostgreSQL 13, outside the supported range 14 to 19"},
		},
		{
			name: "rename of an unselected database", m: set(17, stored("app", "o"), stored("analytics", "o")), target: target(17),
			opts: Options{Databases: []string{"app"}, Renames: []Rename{{"analytics", "analytics_copy"}}},
			want: []string{"names database analytics, which is not being restored"},
		},
		{
			name: "colliding target names", m: set(17, stored("a", "o"), stored("b", "o")), target: target(17),
			opts: Options{Renames: []Rename{{"a", "b"}}},
			want: []string{"two databases would be restored as b (a, b)"},
		},
		{
			name: "one of three databases blocked", m: set(17, stored("a", "o"), stored("b", "o"), stored("c", "o")),
			target: target(17, TargetDatabase{Name: "b"}),
			want:   []string{"target databases are not empty: b; use --clean"},
		},
		{
			name: "cleaning the connection's database", m: set(17, stored("postgres", "postgres"), stored("app", "o")),
			target: target(17, TargetDatabase{Name: "postgres", Empty: false}),
			opts:   Options{Clean: true},
			want:   []string{"--clean cannot replace database postgres, which the target connection uses; connect the target through another database"},
		},
		{
			name: "owner role missing", m: set(17, stored("app", "app_owner"), stored("b", "b_owner"), stored("c", "app_owner")), target: target(17),
			want: []string{"owner roles missing on the target: app_owner, b_owner; restore them with --globals or restore without ownership with --no-owner"},
		},
		{
			name: "globals without a roles file",
			m: func() *manifest.Manifest {
				m := set(17, stored("app", "o"))
				m.Globals = manifest.Globals{Status: manifest.EntryFailed, Error: "x"}
				return m
			}(),
			target: target(17), opts: Options{Globals: GlobalsMissing},
			want: []string{"--globals was given but set 2026-12-07T020000Z has no stored roles file"},
		},
		{
			name: "owner role absent from the roles file", m: set(17, stored("app", "app_owner"), stored("b", "o")), target: target(17),
			opts: Options{Globals: GlobalsMissing}, roles: "CREATE ROLE reader;\nALTER ROLE app_owner WITH LOGIN;\n",
			want: []string{"owner roles missing on the target and not created by the roles file: app_owner; restore without ownership with --no-owner"},
		},
		{
			name: "owner role absent from the roles file in replace mode", m: set(17, stored("app", "app_owner")), target: target(17),
			opts: Options{Globals: GlobalsReplace}, roles: "CREATE ROLE reader;\n",
			want: []string{"owner roles missing on the target and not created by the roles file: app_owner"},
		},
		{
			name: "roles file that drops a role", m: set(17, stored("app", "app_owner")), target: target(17),
			opts: Options{Globals: GlobalsMissing}, roles: "CREATE ROLE app_owner;\nDROP ROLE x;\n",
			want: []string{"the roles file cannot be applied: line 2: DROP ROLE statement"},
		},
		{
			name: "every problem reported together", m: set(17, stored("a", "x_owner"), stored("b", "o")),
			target: target(15, TargetDatabase{Name: "b"}),
			opts:   Options{Databases: []string{"a", "b", "ghost"}},
			want:   []string{"PostgreSQL 15", "not in set", "not empty: b", "owner roles missing on the target: x_owner"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			plan, err := Build(tt.m, tt.opts, tt.target, rolesInput(t, tt.roles))
			var r *Refusal
			if !errors.As(err, &r) {
				t.Fatalf("Build = %v, %v; want a refusal", plan, err)
			}
			if len(r.Problems) != len(tt.want) {
				t.Errorf("problems = %q, want %d", r.Problems, len(tt.want))
			}
			for _, w := range tt.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("refusal lacks %q:\n%v", w, err)
				}
			}
			// --globals is suggested only to those who did not give it.
			if tt.opts.Globals.Requested() && strings.Contains(err.Error(), "with --globals") {
				t.Errorf("refusal suggests --globals, which was given:\n%v", err)
			}
		})
	}
}

func TestBuildRolesFileUnreadable(t *testing.T) {
	t.Parallel()
	ce := &ChecksumError{Location: "s3://b/k", Unused: true}
	_, err := Build(set(17, stored("app", "app_owner")), Options{Globals: GlobalsMissing}, target(17), RolesInput{Err: ce})
	var r *Refusal
	var got *ChecksumError
	if !errors.As(err, &r) || len(r.Problems) != 1 || !errors.As(err, &got) || got != ce {
		t.Fatalf("Build = %v; want only the checksum refusal", err)
	}
	if !strings.Contains(err.Error(), "checksum mismatch: s3://b/k") {
		t.Errorf("refusal: %v", err)
	}
}

func TestBuildPlans(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		m        *manifest.Manifest
		opts     Options
		target   Target
		roles    string
		want     []planned
		warnings []string
	}{
		{
			name: "fresh server: from archive in name order", m: set(17, stored("c", "o"), stored("a", "o")), target: target(17),
			want: []planned{{"a", "a", FromArchive, false}, {"c", "c", FromArchive, false}},
		},
		{
			name: "renamed: from manifest, with a warning", m: set(17, stored("app", "o")), target: target(17, TargetDatabase{Name: "app"}),
			opts:     Options{Renames: []Rename{{"app", "app_copy"}}},
			want:     []planned{{"app", "app_copy", FromManifest, false}},
			warnings: []string{"app is restored as app_copy: settings and privileges attached to the database itself"},
		},
		{
			name: "empty target: into existing", m: set(17, stored("app", "o")), target: target(17, TargetDatabase{Name: "app", Empty: true}),
			want: []planned{{"app", "app", IntoExisting, false}},
		},
		{
			name: "--clean drops then creates", m: set(17, stored("app", "o"), stored("b", "o")),
			target:   target(17, TargetDatabase{Name: "app"}, TargetDatabase{Name: "b_new", Empty: true}),
			opts:     Options{Clean: true, Renames: []Rename{{"b", "b_new"}}},
			want:     []planned{{"app", "app", FromArchive, true}, {"b", "b_new", FromManifest, true}},
			warnings: []string{"b is restored as b_new"},
		},
		{
			name: "--clean leaves an empty connection database in place", m: set(17, stored("postgres", "postgres")), target: target(17),
			opts: Options{Clean: true},
			want: []planned{{"postgres", "postgres", IntoExisting, false}},
		},
		{
			name: "subset", m: set(17, stored("app", "o"), stored("analytics", "o"), stored("postgres", "postgres")),
			target: target(17, TargetDatabase{Name: "analytics"}),
			opts:   Options{Databases: []string{"app"}},
			want:   []planned{{"app", "app", FromArchive, false}},
		},
		{
			name: "all from a partial set", m: set(17, stored("a", "o"), failedDB("b")), target: target(17),
			want:     []planned{{"a", "a", FromArchive, false}},
			warnings: []string{"not available in set 2026-12-07T020000Z (failed at backup): b"},
		},
		{
			name: "upgrade restore", m: set(14, stored("a", "o")), target: target(19),
			want: []planned{{"a", "a", FromArchive, false}},
		},
		{
			name: "missing owner with --no-owner", m: set(17, stored("app", "app_owner")), target: target(17),
			opts: Options{NoOwner: true},
			want: []planned{{"app", "app", FromArchive, false}},
		},
		{
			name: "missing owner with --globals and no passwords",
			m: func() *manifest.Manifest {
				m := set(17, stored("app", "app_owner"))
				no := false
				m.Globals.RolePasswords = &no
				return m
			}(),
			target: target(17), opts: Options{Globals: GlobalsMissing}, roles: "CREATE ROLE app_owner;\n",
			want:     []planned{{"app", "app", FromArchive, false}},
			warnings: []string{"the roles file has no passwords: the roles it creates have none"},
		},
		{
			name: "owner created by the roles file, with passwords: no warning", m: set(17, stored("app", "app_owner")), target: target(17),
			opts: Options{Globals: GlobalsMissing}, roles: "CREATE ROLE app_owner;\nCREATE ROLE postgres;\nALTER ROLE postgres WITH PASSWORD 'x';\n",
			want: []planned{{"app", "app", FromArchive, false}},
		},
		{
			name: "replace mode warns about the connecting role", m: set(17, stored("app", "o")), target: target(17),
			opts: Options{Globals: GlobalsReplace}, roles: "CREATE ROLE postgres;\nALTER ROLE postgres WITH PASSWORD 'x';\nCREATE ROLE o;\n",
			want:     []planned{{"app", "app", FromArchive, false}},
			warnings: []string{"role postgres is left unchanged: the target connection logs in as postgres"},
		},
		{
			name: "replace mode without the connecting role in the file: no warning", m: set(17, stored("app", "o")), target: target(17),
			opts: Options{Globals: GlobalsReplace}, roles: "CREATE ROLE o;\n",
			want: []planned{{"app", "app", FromArchive, false}},
		},
		{
			name: "--no-owner with --globals skips the owner check", m: set(17, stored("app", "app_owner")), target: target(17),
			opts: Options{Globals: GlobalsMissing, NoOwner: true}, roles: "CREATE ROLE reader;\n",
			want: []planned{{"app", "app", FromArchive, false}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			plan, err := Build(tt.m, tt.opts, tt.target, rolesInput(t, tt.roles))
			if err != nil {
				t.Fatal(err)
			}
			if got := items(plan); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("items = %+v\nwant    %+v", got, tt.want)
			}
			if len(plan.Warnings) != len(tt.warnings) {
				t.Errorf("warnings = %q", plan.Warnings)
			}
			for i, w := range tt.warnings {
				if i < len(plan.Warnings) && !strings.Contains(plan.Warnings[i], w) {
					t.Errorf("warning %q lacks %q", plan.Warnings[i], w)
				}
			}
		})
	}
}

func TestParseRename(t *testing.T) {
	t.Parallel()
	if r, err := ParseRename("app:app_copy"); err != nil || r != (Rename{"app", "app_copy"}) {
		t.Errorf("ParseRename = %v, %v", r, err)
	}
	for _, bad := range []string{"app", ":x", "x:", "a:b:c", ""} {
		if _, err := ParseRename(bad); err == nil || !strings.Contains(err.Error(), "old:new") {
			t.Errorf("ParseRename(%q) = %v", bad, err)
		}
	}
}

func putManifest(t *testing.T, st *storagetest.Memory, l storage.Layout, m *manifest.Manifest) {
	t.Helper()
	data, err := manifest.Encode(m)
	if err != nil {
		t.Fatal(err)
	}
	st.SetObject(l.Key(m.SetID, storage.ManifestName), data)
}

func TestChooseSet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	l := storage.Layout{Prefix: "pg", Server: "prod"}
	st := storagetest.NewMemory()
	older := set(17, stored("a", "o"))
	older.SetID, older.Status = "2026-12-06T020000Z", manifest.StatusComplete
	newer := set(17, stored("a", "o"), failedDB("b"))
	newer.SetID, newer.Status = "2026-12-07T020000Z", manifest.StatusPartial
	failedSet := set(17, failedDB("a"))
	failedSet.SetID, failedSet.Status = "2026-12-05T020000Z", manifest.StatusFailed
	for _, m := range []*manifest.Manifest{older, newer, failedSet} {
		putManifest(t, st, l, m)
	}
	st.SetObject(l.Key("2026-12-08T020000Z", storage.DatabaseKey("a")), []byte("x"))

	if s, err := ChooseSet(ctx, st, l, ""); err != nil || s.ID != older.SetID {
		t.Errorf("default set = %v, %v; want %s", s.ID, err, older.SetID)
	}
	if s, err := ChooseSet(ctx, st, l, newer.SetID); err != nil || s.ID != newer.SetID {
		t.Errorf("named partial set = %v, %v", s.ID, err)
	}
	if _, err := ChooseSet(ctx, st, l, "2026-01-01T000000Z"); err == nil || !strings.Contains(err.Error(), "2026-01-01T000000Z does not exist") {
		t.Errorf("unknown set: %v", err)
	}
	if _, err := ChooseSet(ctx, st, l, failedSet.SetID); err == nil || !strings.Contains(err.Error(), "is failed and cannot be restored") {
		t.Errorf("failed set: %v", err)
	}
	if _, err := ChooseSet(ctx, st, l, "2026-12-08T020000Z"); err == nil || !strings.Contains(err.Error(), "is incomplete") {
		t.Errorf("incomplete set: %v", err)
	}

	empty := storagetest.NewMemory()
	putManifest(t, empty, l, newer)
	if _, err := ChooseSet(ctx, empty, l, Latest); err == nil || !strings.Contains(err.Error(), "no complete backup set") || !strings.Contains(err.Error(), "--set") {
		t.Errorf("no complete set: %v", err)
	}
}
