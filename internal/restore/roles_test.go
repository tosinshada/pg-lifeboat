package restore

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The samples were captured from PostgreSQL 14 and 19 with the client tools
// in the image (task 7.4): the roles file applied to the server it came
// from (every CREATE ROLE is a duplicate) and as a role without CREATEROLE
// (every statement is denied).
func classify(t *testing.T, name string) RolesOutcome {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var o RolesOutcome
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		o.collect(sc.Text())
	}
	return o
}

func TestClassifyCapturedOutput(t *testing.T) {
	t.Parallel()
	for _, major := range []string{"14", "19"} {
		dup := classify(t, "psql-dup-"+major+".txt")
		if dup.Duplicates != 4 || len(dup.Errors) != 0 || !dup.OK() {
			t.Errorf("%s duplicate sample: %d duplicates, errors %v", major, dup.Duplicates, dup.Errors)
		}
		priv := classify(t, "psql-priv-"+major+".txt")
		if priv.Duplicates != 0 || len(priv.Errors) != 9 || priv.OK() {
			t.Errorf("%s privilege sample: %d duplicates, %d errors", major, priv.Duplicates, len(priv.Errors))
		}
		for _, e := range priv.Errors {
			if e.SQLState != "42501" || !strings.HasPrefix(e.Line, "ERROR:  42501: ") {
				t.Errorf("%s: %+v", major, e)
			}
		}
	}
}

func TestParsePsqlError(t *testing.T) {
	t.Parallel()
	for line, want := range map[string]string{
		`ERROR:  42710: role "app" already exists`:                            "42710",
		`psql:/tmp/roles.sql:12: ERROR:  42501: permission denied`:            "42501",
		`FATAL:  57P01: terminating connection`:                               "57P01",
		`NOTICE:  00000: role "a" is already a member of role "b"`:            "",
		`DETAIL:  Only roles with the CREATEROLE attribute may create roles.`: "",
		`LOCATION:  CreateRole, user.c:382`:                                   "",
		`ERROR:  role "app" already exists`:                                   "",
	} {
		e, ok := ParsePsqlError(line)
		if ok != (want != "") || e.SQLState != want {
			t.Errorf("%q: %+v %v, want %q", line, e, ok, want)
		}
	}
}

// The captured roles files contain psql meta-commands, which is why they are
// applied with psql rather than over a driver connection (design D13).
func TestCapturedRolesFilesHoldMetaCommands(t *testing.T) {
	t.Parallel()
	for _, major := range []string{"14", "19"} {
		data, err := os.ReadFile(filepath.Join("testdata", "globals-"+major+".sql"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "\n\\restrict ") || !strings.Contains(string(data), "\n\\unrestrict ") {
			t.Errorf("globals-%s.sql has no \\restrict meta-commands", major)
		}
	}
}
