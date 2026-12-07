//go:build e2e

package e2e

import (
	"strconv"
	"testing"
)

// TestCrossVersion backs up a PGL_TEST_PG_MAJOR server and restores it onto
// a PGL_TEST_PG_TARGET_MAJOR server, then checks that the reverse, a
// downgrade, is refused.
func TestCrossVersion(t *testing.T) {
	t.Parallel()
	srcMajor := sourceMajor(t)
	dstMajor := majorFrom(t, targetMajorEnv, 0)
	if dstMajor == 0 {
		t.Skipf("%s is not set", targetMajorEnv)
	}
	if dstMajor <= srcMajor {
		t.Fatalf("%s=%d must be newer than the source major %d", targetMajorEnv, dstMajor, srcMajor)
	}
	e := newEnv(t)
	older := e.startPostgres(srcMajor, "older")
	newer := e.startPostgres(dstMajor, "newer")
	seedRoundTrip(t, older)

	b := e.run(e.vars(older), "backup")
	if b.Code != 0 {
		t.Fatalf("backup of PostgreSQL %d:\n%s", srcMajor, b)
	}
	up := e.vars(older)
	up["PGL_RESTORE_TARGET_URL"] = newer.SuperURL("postgres")
	r := e.run(up, "restore", "--globals", "--databases", "shop,legacy")
	if r.Code != 0 {
		t.Fatalf("restore onto PostgreSQL %d:\n%s", dstMajor, r)
	}
	compareDatabases(t, older, "shop", newer, "shop")
	compareDatabases(t, older, "legacy", newer, "legacy")

	// A backup of the newer server cannot go onto the older one.
	down := e.vars(newer)
	down["PGL_SERVER_NAME"] = "newer"
	if b := e.run(down, "backup"); b.Code != 0 {
		t.Fatalf("backup of PostgreSQL %d:\n%s", dstMajor, b)
	}
	down["PGL_RESTORE_TARGET_URL"] = older.SuperURL("postgres")
	before := older.databases(t)
	r = e.run(down, "restore", "--databases", "shop", "--rename", "shop:shop_down")
	if r.Code != 1 {
		t.Fatalf("downgrade restore: want exit 1\n%s", r)
	}
	mustContain(t, "error", r.Stderr, "PostgreSQL "+strconv.Itoa(dstMajor), "PostgreSQL "+strconv.Itoa(srcMajor), "older major version")
	if after := older.databases(t); len(after) != len(before) {
		t.Errorf("databases changed: %v -> %v", before, after)
	}
}
