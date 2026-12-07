//go:build e2e

package e2e

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/tosinshada/pg-lifeboat/internal/crypt"
	"github.com/tosinshada/pg-lifeboat/internal/storage"
)

// identityFile writes an age identity file, as age-keygen does, readable by
// the image's user.
func identityFile(t *testing.T, ids ...*age.HybridIdentity) string {
	t.Helper()
	var b strings.Builder
	for _, id := range ids {
		b.WriteString("# created: 2026-12-07T00:00:00Z\n# public key: " + id.Recipient().String() + "\n" + id.String() + "\n")
	}
	path := filepath.Join(t.TempDir(), "identity.txt")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil { //nolint:gosec // read by the container's user
		t.Fatal(err)
	}
	return path
}

func newIdentity(t *testing.T) *age.HybridIdentity {
	t.Helper()
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// manifests counts the stored sets that have a manifest.
func manifests(t *testing.T, e *env) []string {
	t.Helper()
	var out []string
	for _, k := range e.s3.Keys(t, prefix+"/"+serverName+"/") {
		if strings.HasSuffix(k, "/"+storage.ManifestName) {
			out = append(out, k)
		}
	}
	return out
}

func TestEncryptedRoundTrip(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	major := sourceMajor(t)
	src := e.startPostgres(major, "source")
	dst := e.startPostgres(major, "target")
	seedRoundTrip(t, src)
	owner, other := newIdentity(t), newIdentity(t)

	vars := e.vars(src)
	vars["PGL_ENCRYPTION_RECIPIENTS"] = owner.Recipient().String()
	r := e.run(vars, "backup")
	if r.Code != 0 {
		t.Fatalf("backup failed:\n%s", r)
	}
	id := setID(t, r)
	mustContain(t, "backup summary", r.Stdout, "Status:      complete", "Encryption:  age, 1 recipient(s)")
	if data := getObject(t, e, objectKey(id, "shop")); !bytes.HasPrefix(data, []byte("age-encryption.org/v1\n")) {
		t.Errorf("the stored dump is not an age file: %q", data[:min(len(data), 40)])
	}

	// list needs no identity.
	l := e.run(e.vars(src), "list")
	if l.Code != 0 || !strings.Contains(l.Stdout, "age") {
		t.Errorf("list:\n%s", l)
	}

	restoreVars := e.vars(src)
	restoreVars["PGL_RESTORE_TARGET_URL"] = dst.SuperURL("postgres")
	args := []string{"restore", "--globals", "--databases", "shop,legacy"}

	// Refused without an identity and with the wrong one; nothing changes.
	for name, o := range map[string]runOpts{
		"no identity":    {},
		"wrong identity": {Files: map[string]string{"/run/secrets/age": identityFile(t, other)}},
	} {
		v := map[string]string{}
		for k, val := range restoreVars {
			v[k] = val
		}
		if o.Files != nil {
			v["PGL_ENCRYPTION_IDENTITY_FILE"] = "/run/secrets/age"
		}
		rr := e.runWith(v, o, args...)
		if rr.Code != 1 || !strings.Contains(rr.Stderr, crypt.ShortRecipient(owner.Recipient().String())) {
			t.Errorf("%s: want a refusal naming the recipient:\n%s", name, rr)
		}
		if dst.hasDatabase(t, "shop") {
			t.Fatalf("%s: the refused restore created shop", name)
		}
	}

	// Restored with a file holding the wrong identity, then the right one.
	restoreVars["PGL_ENCRYPTION_IDENTITY_FILE"] = "/run/secrets/age"
	rr := e.runWith(restoreVars, runOpts{Files: map[string]string{"/run/secrets/age": identityFile(t, other, owner)}}, args...)
	if rr.Code != 0 {
		t.Fatalf("restore failed:\n%s", rr)
	}
	mustContain(t, "restore summary", rr.Stdout, "Roles file:  applied", "Databases (2 of 2 restored)")
	compareDatabases(t, src, "shop", dst, "shop")
	compareDatabases(t, src, "legacy", dst, "legacy")
	if strings.Contains(rr.Stdout+rr.Stderr, "AGE-SECRET-KEY") {
		t.Error("restore output contains an identity")
	}
}

func TestScheduleInImage(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	src := e.startPostgres(sourceMajor(t), "source")
	seedApp(t, src)
	vars := e.vars(src)
	vars["PGL_SCHEDULE"] = "* * * * *"
	name := "pgl-e2e-schedule-" + time.Now().Format("150405.000")
	name = strings.ReplaceAll(name, ".", "")
	// No command: the image runs schedule by default.
	wait := e.start(vars, runOpts{Name: name})

	deadline := time.Now().Add(4 * time.Minute)
	for len(manifests(t, e)) < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("fewer than two sets after four minutes: %v", manifests(t, e))
		}
		time.Sleep(2 * time.Second)
	}
	// Stop mid-minute, while the scheduler is idle.
	for s := time.Now().Second(); s < 20 || s > 40; s = time.Now().Second() {
		time.Sleep(500 * time.Millisecond)
	}
	stopped := time.Now()
	docker(t, "stop", "--time", "30", name)
	r := wait()
	if r.Code != 0 {
		t.Errorf("schedule stopped while idle:\n%s", r)
	}
	if took := time.Since(stopped); took > 10*time.Second {
		t.Errorf("stopping took %s", took)
	}
	if r.Stdout != "" {
		t.Errorf("schedule wrote to stdout:\n%s", r.Stdout)
	}
	mustContain(t, "schedule log", r.Stderr, "scheduler started", "next_run=", `msg="scheduled run finished"`, "status=complete", "scheduler stopped")
}

func TestRetentionAndPrune(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	src := e.startPostgres(sourceMajor(t), "source")
	seedApp(t, src)

	keep := e.vars(src)
	keep["PGL_RETENTION_COUNT"] = "1"
	var last string
	for i := range 3 {
		if i > 0 {
			waitForNextSecond()
		}
		r := e.run(keep, "backup")
		if r.Code != 0 {
			t.Fatalf("backup %d:\n%s", i+1, r)
		}
		last = setID(t, r)
	}
	if got := manifests(t, e); len(got) != 1 || !strings.Contains(got[0], last) {
		t.Fatalf("sets after three backups with a count of 1: %v", got)
	}
	for _, k := range e.s3.Keys(t, prefix+"/"+serverName+"/") {
		if !strings.Contains(k, "/"+last+"/") {
			t.Errorf("object of a deleted set left behind: %s", k)
		}
	}

	// Two more sets without retention, then a dry run deletes nothing.
	for range 2 {
		waitForNextSecond()
		if r := e.run(e.vars(src), "backup"); r.Code != 0 {
			t.Fatalf("backup:\n%s", r)
		}
	}
	before := e.s3.Keys(t, prefix+"/")
	pv := e.vars(src)
	delete(pv, "PGL_DATABASE_URL")
	pv["PGL_RETENTION_COUNT"] = "1"
	r := e.run(pv, "prune", "--dry-run")
	if r.Code != 0 || !strings.Contains(r.Stdout, "2 of 3 set(s) would be deleted.") {
		t.Errorf("prune --dry-run:\n%s", r)
	}
	if after := e.s3.Keys(t, prefix+"/"); strings.Join(after, "\n") != strings.Join(before, "\n") {
		t.Errorf("the dry run changed the bucket:\nbefore %v\nafter  %v", before, after)
	}
	r = e.run(pv, "prune")
	if r.Code != 0 || len(manifests(t, e)) != 1 {
		t.Errorf("prune:\n%s\nsets %v", r, manifests(t, e))
	}
}
