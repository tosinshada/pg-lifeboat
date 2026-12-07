package pgclient

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// makeTools creates fake executables for major under root.
func makeTools(t *testing.T, root string, major int, names ...string) {
	t.Helper()
	dir := filepath.Join(root, strconv.Itoa(major), "bin")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n+exeSuffix()), []byte("#!/bin/sh\n"), 0o755); err != nil { //nolint:gosec // test executables
			t.Fatal(err)
		}
	}
}

func TestLocate(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for major := MinMajor; major <= MaxMajor; major++ {
		if major == 15 {
			continue
		}
		makeTools(t, root, major, ToolNames...)
	}
	makeTools(t, root, 13, ToolNames...)
	makeTools(t, root, 20, ToolNames...)

	t.Run("matching tools selected", func(t *testing.T) {
		t.Parallel()
		for _, major := range []int{14, 16, 17, 18, 19} {
			tools, err := Locate(root, major)
			if err != nil {
				t.Fatalf("major %d: %v", major, err)
			}
			wantDir := filepath.Join(root, strconv.Itoa(major), "bin")
			if tools.Major != major || tools.Dir != wantDir {
				t.Errorf("major %d: got %+v", major, tools)
			}
			if tools.PgDump != filepath.Join(wantDir, "pg_dump"+exeSuffix()) ||
				tools.PgDumpall != filepath.Join(wantDir, "pg_dumpall"+exeSuffix()) ||
				tools.PgRestore != filepath.Join(wantDir, "pg_restore"+exeSuffix()) ||
				tools.Psql != filepath.Join(wantDir, "psql"+exeSuffix()) {
				t.Errorf("major %d: unexpected tool paths %+v", major, tools)
			}
		}
	})

	t.Run("server older than supported", func(t *testing.T) {
		t.Parallel()
		_, err := Locate(root, 13)
		if err == nil || !strings.Contains(err.Error(), "PostgreSQL 13 is not supported") || !strings.Contains(err.Error(), "14 to 19") {
			t.Errorf("error = %v", err)
		}
	})

	t.Run("server newer than supported", func(t *testing.T) {
		t.Parallel()
		_, err := Locate(root, 20)
		if err == nil || !strings.Contains(err.Error(), "PostgreSQL 20 is newer than the newest bundled client tools") {
			t.Errorf("error = %v", err)
		}
	})

	t.Run("tools missing for a supported version", func(t *testing.T) {
		t.Parallel()
		_, err := Locate(root, 15)
		if err == nil || !strings.Contains(err.Error(), filepath.Join(root, "15", "bin")) {
			t.Errorf("error = %v, want it to name the directory", err)
		}
	})
}

func TestLocateRequiresAllTools(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	makeTools(t, root, 17, "pg_dump", "pg_restore", "psql")
	_, err := Locate(root, 17)
	if err == nil || !strings.Contains(err.Error(), "pg_dumpall") {
		t.Errorf("error = %v, want it to name pg_dumpall", err)
	}
}

func TestLocateOneToolMissing(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	makeTools(t, root, 15, "pg_dump", "pg_dumpall", "pg_restore")
	_, err := Locate(root, 15)
	if err == nil || !strings.Contains(err.Error(), "missing or not executable: psql") {
		t.Errorf("error = %v, want it to name psql", err)
	}
}

func TestLocateRequiresExecutable(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no execute permission bit")
	}
	root := t.TempDir()
	makeTools(t, root, 17, ToolNames...)
	if err := os.Chmod(filepath.Join(root, "17", "bin", "pg_restore"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Locate(root, 17)
	if err == nil || !strings.Contains(err.Error(), "pg_restore") {
		t.Errorf("error = %v, want it to name pg_restore", err)
	}
}

func TestLocateRejectsDirectory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	makeTools(t, root, 17, "pg_dump", "pg_restore", "psql")
	if err := os.MkdirAll(filepath.Join(root, "17", "bin", "pg_dumpall"+exeSuffix()), 0o750); err != nil {
		t.Fatal(err)
	}
	if _, err := Locate(root, 17); err == nil {
		t.Error("expected an error for a directory in place of a tool")
	}
}
