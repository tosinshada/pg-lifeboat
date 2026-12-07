package restore

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func sample(t *testing.T, major string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "globals-"+major+".sql"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func join(units []unit) []byte {
	var b bytes.Buffer
	for _, u := range units {
		b.Write(u.text)
	}
	return b.Bytes()
}

func ofKind(units []unit, k unitKind) []string {
	var out []string
	for _, u := range units {
		if u.kind == k {
			out = append(out, string(u.text))
		}
	}
	return out
}

func TestSplitSamplesRoundTrip(t *testing.T) {
	t.Parallel()
	for _, major := range []string{"14", "19"} {
		data := sample(t, major)
		units := splitRolesFile(data)
		if !bytes.Equal(join(units), data) {
			t.Errorf("%s: rejoined units differ from the file", major)
		}
		if got := len(ofKind(units, unitStatement)); got != 12 {
			t.Errorf("%s: %d statements, want 12: %q", major, got, ofKind(units, unitStatement))
		}
		meta := ofKind(units, unitMeta)
		if len(meta) != 2 || !strings.HasPrefix(meta[0], `\restrict `) || !strings.HasPrefix(meta[1], `\unrestrict `) ||
			!strings.HasSuffix(meta[0], "\n") {
			t.Errorf("%s: meta-commands %q", major, meta)
		}
		for _, s := range ofKind(units, unitStatement) {
			if strings.HasPrefix(s, "--") || !strings.HasSuffix(s, ";") {
				t.Errorf("%s: statement %q", major, s)
			}
		}
	}
}

func TestSplitQuoting(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		input string
		want  []string // statements
	}{
		{
			name:  "comment literal with ; and a newline",
			input: "COMMENT ON ROLE app IS 'line one;\nline two; it''s';\nGRANT a TO b;\n",
			want:  []string{"COMMENT ON ROLE app IS 'line one;\nline two; it''s';", "GRANT a TO b;"},
		},
		{
			name:  "quoted identifier with doubled quotes",
			input: `CREATE ROLE "we;""ird";` + "\n" + `ALTER ROLE "we;""ird" WITH LOGIN;`,
			want:  []string{`CREATE ROLE "we;""ird";`, `ALTER ROLE "we;""ird" WITH LOGIN;`},
		},
		{
			name:  "dollar quotes",
			input: "SELECT $$a;b$$;\nSELECT $tag$ $$ ; $tag$;\nSELECT a$b;\n",
			want:  []string{"SELECT $$a;b$$;", "SELECT $tag$ $$ ; $tag$;", "SELECT a$b;"},
		},
		{
			name:  "escape string",
			input: `COMMENT ON ROLE r IS E'it\'s; fine';` + "\nSET x = 1;",
			want:  []string{`COMMENT ON ROLE r IS E'it\'s; fine';`, "SET x = 1;"},
		},
		{
			name:  "comments",
			input: "-- a; comment\nSET a = 1 /* ; */ ; /* outer /* nested ; */ */ SET b = 2; -- it's\n",
			want:  []string{"SET a = 1 /* ; */ ;", "SET b = 2;"},
		},
		{
			name:  "unterminated last statement",
			input: "SET a = 1;\nGRANT a TO b",
			want:  []string{"SET a = 1;", "GRANT a TO b"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			units := splitRolesFile([]byte(tt.input))
			if got := string(join(units)); got != tt.input {
				t.Errorf("rejoined %q", got)
			}
			if got := ofKind(units, unitStatement); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("statements\n got %q\nwant %q", got, tt.want)
			}
		})
	}
}

func TestClassifySamples(t *testing.T) {
	t.Parallel()
	want := []classified{
		{class: classPass}, {class: classPass}, {class: classPass},
		{classRole, "app_owner", true}, {classRole, "app_owner", false},
		{classRole, "plain", true}, {classRole, "plain", false},
		{classRole, "postgres", true}, {classRole, "postgres", false},
		{classRole, "reader", true}, {classRole, "reader", false},
		{class: classPass},
	}
	for _, major := range []string{"14", "19"} {
		f, err := ParseRolesFile(sample(t, major))
		if err != nil {
			t.Fatal(err)
		}
		var got []classified
		for i, u := range f.units {
			if u.kind == unitStatement {
				got = append(got, f.info[i])
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: classes\n got %+v\nwant %+v", major, got, want)
		}
		if !reflect.DeepEqual(f.Roles, []string{"app_owner", "plain", "postgres", "reader"}) {
			t.Errorf("%s: roles %q", major, f.Roles)
		}
	}
}

func TestClassify(t *testing.T) {
	t.Parallel()
	tests := []struct {
		stmt string
		want classified
	}{
		{`CREATE ROLE "App Owner";`, classified{classRole, "App Owner", true}},
		{`ALTER ROLE "App Owner" WITH LOGIN PASSWORD 'x';`, classified{classRole, "App Owner", false}},
		{`ALTER ROLE "say ""hi""" SET search_path = a;`, classified{classRole, `say "hi"`, false}},
		{"create   role\n\tMixedCase;", classified{classRole, "mixedcase", true}},
		{"CREATE ROLE ÉtéRole;", classified{classRole, "Étérole", true}},
		{"/* c */ CREATE -- x\n ROLE r;", classified{classRole, "r", true}},
		{"CREATE USER u WITH LOGIN;", classified{classRole, "u", true}},
		{"CREATE GROUP g;", classified{classRole, "g", true}},
		{"ALTER USER u WITH NOLOGIN;", classified{classRole, "u", false}},
		{"ALTER GROUP g ADD USER u;", classified{classRole, "g", false}},
		{"ALTER ROLE app IN DATABASE db SET work_mem TO '64MB';", classified{classRole, "app", false}},
		{"ALTER ROLE app RESET ALL;", classified{classRole, "app", false}},
		{"ALTER ROLE app RENAME TO app2;", classified{classRole, "app", false}},
		{"COMMENT ON ROLE app IS 'the app';", classified{classRole, "app", false}},
		{"SECURITY LABEL FOR selinux ON ROLE app IS 'x';", classified{classRole, "app", false}},
		{`SECURITY LABEL FOR "p" ON ROLE "A" IS 'x';`, classified{classRole, "A", false}},
		{"SECURITY LABEL ON ROLE app IS 'x';", classified{classRole, "app", false}},
		{"SECURITY LABEL ON TABLESPACE ts IS 'x';", classified{class: classPass}},
		{"COMMENT ON TABLESPACE ts IS 'x';", classified{class: classPass}},
		{"CREATE TABLESPACE ts OWNER app LOCATION '/x';", classified{class: classPass}},
		{"GRANT reader TO app_owner GRANTED BY postgres;", classified{class: classPass}},
		{"REVOKE reader FROM app_owner;", classified{class: classPass}},
		{"GRANT SET ON PARAMETER work_mem TO app;", classified{class: classPass}},
		{"SET client_encoding = 'UTF8';", classified{class: classPass}},
		{"CREATE USER MAPPING FOR app SERVER s;", classified{class: classPass}},
		{"CREATE USER mapping;", classified{classRole, "mapping", true}},
	}
	for _, tt := range tests {
		got, err := classifyStatement([]byte(tt.stmt), 1)
		if err != nil || got != tt.want {
			t.Errorf("%q: %+v, %v; want %+v", tt.stmt, got, err, tt.want)
		}
	}
}

func TestClassifyRefusals(t *testing.T) {
	t.Parallel()
	for stmt, want := range map[string]string{
		"DROP ROLE app;":                     "DROP ROLE statement",
		"DROP USER IF EXISTS app;":           "DROP USER statement",
		"DROP GROUP g;":                      "DROP GROUP statement",
		"ALTER ROLE ALL SET work_mem = 1;":   "ALTER ROLE statement whose role name cannot be read",
		"ALTER ROLE CURRENT_USER WITH x;":    "ALTER ROLE statement whose role name cannot be read",
		`ALTER ROLE U&"\0061pp" WITH x;`:     "ALTER ROLE statement whose role name cannot be read",
		`CREATE ROLE "";`:                    "CREATE ROLE statement whose role name cannot be read",
		`CREATE ROLE "unterminated`:          "CREATE ROLE statement whose role name cannot be read",
		"CREATE ROLE;":                       "CREATE ROLE statement whose role name cannot be read",
		"COMMENT ON ROLE 'x' IS 'y';":        "COMMENT ON ROLE statement whose role name cannot be read",
		"SECURITY LABEL ON ROLE ;":           "SECURITY LABEL ON ROLE statement whose role name cannot be read",
		"ALTER ROLE ALL WITH PASSWORD 'pw';": "cannot be read",
	} {
		_, err := classifyStatement([]byte(stmt), 7)
		var rfe *RolesFileError
		if !errors.As(err, &rfe) || rfe.Line != 7 || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", stmt, err, want)
		}
		if err != nil && strings.Contains(err.Error(), "pw") {
			t.Errorf("%q: the error quotes the statement: %v", stmt, err)
		}
	}
	_, err := ParseRolesFile([]byte("SET a = 1;\n\nCREATE ROLE a;\nDROP ROLE a;\n"))
	var rfe *RolesFileError
	if !errors.As(err, &rfe) || rfe.Line != 4 {
		t.Errorf("ParseRolesFile: %v, want line 4", err)
	}
}

func TestFilterSamples(t *testing.T) {
	t.Parallel()
	existing := []string{"postgres", "plain"}
	for _, major := range []string{"14", "19"} {
		f, err := ParseRolesFile(sample(t, major))
		if err != nil {
			t.Fatal(err)
		}
		statements := func(script []byte) []string { return ofKind(splitRolesFile(script), unitStatement) }

		missing := f.Filter(GlobalsMissing, existing, "postgres")
		got := statements(missing.Script)
		if len(got) != 8 {
			t.Errorf("%s missing: kept %q", major, got)
		}
		for _, s := range got {
			if strings.Contains(s, "ROLE postgres") || strings.Contains(s, "plain") {
				t.Errorf("%s missing: kept %q", major, s)
			}
		}
		for _, want := range []string{"CREATE ROLE app_owner;", "CREATE ROLE reader;", "GRANT reader TO app_owner", "SET client_encoding", `\restrict `, `\unrestrict `} {
			if !bytes.Contains(missing.Script, []byte(want)) {
				t.Errorf("%s missing: script lacks %q", major, want)
			}
		}
		if bytes.Count(missing.Script, []byte("PASSWORD")) != 1 {
			t.Errorf("%s missing: passwords other than app_owner's kept:\n%s", major, missing.Script)
		}
		if !reflect.DeepEqual(missing.Created, []string{"app_owner", "reader"}) ||
			!reflect.DeepEqual(missing.Unchanged, []string{"plain", "postgres"}) || missing.Replaced != nil {
			t.Errorf("%s missing: %+v", major, missing)
		}

		replace := f.Filter(GlobalsReplace, existing, "postgres")
		got = statements(replace.Script)
		if len(got) != 10 {
			t.Errorf("%s replace: kept %q", major, got)
		}
		if bytes.Contains(replace.Script, []byte("ROLE postgres")) || !bytes.Contains(replace.Script, []byte("ALTER ROLE plain WITH")) {
			t.Errorf("%s replace: script\n%s", major, replace.Script)
		}
		if bytes.Count(replace.Script, []byte("PASSWORD")) != 2 {
			t.Errorf("%s replace: %d passwords", major, bytes.Count(replace.Script, []byte("PASSWORD")))
		}
		if !reflect.DeepEqual(replace.Created, []string{"app_owner", "reader"}) ||
			!reflect.DeepEqual(replace.Replaced, []string{"plain"}) ||
			!reflect.DeepEqual(replace.Unchanged, []string{"postgres"}) {
			t.Errorf("%s replace: %+v", major, replace)
		}

		// With nothing to skip, the script is the file.
		if all := f.Filter(GlobalsReplace, nil, "someone_else"); !bytes.Equal(all.Script, sample(t, major)) {
			t.Errorf("%s: unfiltered script differs from the file", major)
		}
	}
}

func TestParseGlobalsMode(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]GlobalsMode{"missing": GlobalsMissing, "replace": GlobalsReplace} {
		if got, err := ParseGlobalsMode(in); err != nil || got != want {
			t.Errorf("%q: %v, %v", in, got, err)
		}
	}
	if _, err := ParseGlobalsMode(""); err == nil {
		t.Error("an empty value was accepted")
	}
	if _, err := ParseGlobalsMode("all"); err == nil || !strings.Contains(err.Error(), "missing") || !strings.Contains(err.Error(), "replace") {
		t.Errorf("all: %v", err)
	}
}
