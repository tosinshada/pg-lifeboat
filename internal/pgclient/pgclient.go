package pgclient

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// The supported range of PostgreSQL major versions.
const (
	MinMajor = 14
	MaxMajor = 19
)

// ToolNames are the client tools that must all be present.
var ToolNames = []string{"pg_dump", "pg_dumpall", "pg_restore", "psql"}

// Tools is the set of client tools selected for one major version.
type Tools struct {
	Major     int
	Dir       string
	PgDump    string
	PgDumpall string
	PgRestore string
	Psql      string
}

// Dir returns the directory searched for the tools of major under root.
func Dir(root string, major int) string {
	return filepath.Join(root, strconv.Itoa(major), "bin")
}

// Locate returns the client tools for major under root, which must hold one
// <major>/bin directory per version, as the PostgreSQL packages install them.
func Locate(root string, major int) (Tools, error) {
	switch {
	case major < MinMajor:
		return Tools{}, fmt.Errorf("PostgreSQL %d is not supported: supported major versions are %d to %d", major, MinMajor, MaxMajor)
	case major > MaxMajor:
		return Tools{}, fmt.Errorf("PostgreSQL %d is newer than the newest bundled client tools (%d): supported major versions are %d to %d", major, MaxMajor, MinMajor, MaxMajor)
	}

	dir := Dir(root, major)
	paths := make([]string, len(ToolNames))
	var missing []string
	for i, name := range ToolNames {
		p := filepath.Join(dir, name+exeSuffix())
		paths[i] = p
		if !isExecutable(p) {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return Tools{}, fmt.Errorf("client tools for PostgreSQL %d not found in %s: missing or not executable: %s",
			major, dir, strings.Join(missing, ", "))
	}
	return Tools{Major: major, Dir: dir, PgDump: paths[0], PgDumpall: paths[1], PgRestore: paths[2], Psql: paths[3]}, nil
}

func exeSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

// isExecutable reports whether p is a regular file the process may execute.
// Windows has no execute bit, so a regular .exe file counts.
func isExecutable(p string) bool {
	info, err := os.Stat(p)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return info.Mode().Perm()&0o111 != 0
}
