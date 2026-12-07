package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/tosinshada/pg-lifeboat/internal/config"
	"github.com/tosinshada/pg-lifeboat/internal/manifest"
	"github.com/tosinshada/pg-lifeboat/internal/storage"
)

// pruneHarness stores ten daily complete sets, 2026-11-28 to 2026-12-07,
// and keeps seven daily sets.
func pruneHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	delete(h.vars, config.EnvDatabaseURL)
	h.vars[config.EnvRetentionDaily] = "7"
	for day := 28; day <= 37; day++ {
		id := fmt.Sprintf("2026-11-%02dT020000Z", day)
		if day > 30 {
			id = fmt.Sprintf("2026-12-%02dT020000Z", day-30)
		}
		putSet(t, h.store, id, manifest.StatusComplete, okDB("a", 10))
		h.store.SetObject(layoutOf().Key(id, storage.DatabaseKey("a")), []byte("dump"))
	}
	return h
}

func manifestCount(h *harness) int {
	n := 0
	for _, k := range h.store.Keys() {
		if strings.HasSuffix(k, "/"+storage.ManifestName) {
			n++
		}
	}
	return n
}

const pruneReportBody = "  SET                 STATUS    ACTION   KEPT BY\n" +
	"  2026-12-07T020000Z  complete  kept     daily, newest complete set\n" +
	"  2026-12-06T020000Z  complete  kept     daily\n" +
	"  2026-12-05T020000Z  complete  kept     daily\n" +
	"  2026-12-04T020000Z  complete  kept     daily\n" +
	"  2026-12-03T020000Z  complete  kept     daily\n" +
	"  2026-12-02T020000Z  complete  kept     daily\n" +
	"  2026-12-01T020000Z  complete  kept     daily\n" +
	"  2026-11-30T020000Z  complete  deleted  -\n" +
	"  2026-11-29T020000Z  complete  deleted  -\n" +
	"  2026-11-28T020000Z  complete  deleted  -\n"

func TestPruneDryRun(t *testing.T) {
	t.Parallel()
	h := pruneHarness(t)
	r := h.run(context.Background(), "prune", "--dry-run")
	if r.code != ExitOK {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	want := "Retention (daily 7) for server prod-main in s3://memory/pg/prod-main/:\n" +
		"Dry run: nothing was deleted; the sets marked deleted would be.\n" +
		pruneReportBody + "\n3 of 10 set(s) would be deleted.\n"
	if r.stdout != want {
		t.Errorf("stdout:\n%s\nwant:\n%s", r.stdout, want)
	}
	if n := manifestCount(h); n != 10 {
		t.Errorf("%d sets stored after a dry run", n)
	}
	for _, c := range h.store.Calls() {
		if strings.HasPrefix(c, "delete") {
			t.Errorf("dry run deleted: %s", c)
		}
	}
	if h.disc.connects != 0 {
		t.Error("prune connected to the server")
	}
}

func TestPrune(t *testing.T) {
	t.Parallel()
	h := pruneHarness(t)
	r := h.run(context.Background(), "prune")
	if r.code != ExitOK {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	want := "Retention (daily 7) for server prod-main in s3://memory/pg/prod-main/:\n" +
		pruneReportBody + "\n3 of 10 set(s) deleted.\n"
	if r.stdout != want {
		t.Errorf("stdout:\n%s\nwant:\n%s", r.stdout, want)
	}
	for _, k := range h.store.Keys() {
		if strings.Contains(k, "2026-11-") {
			t.Errorf("not deleted: %s", k)
		}
	}
	if n := manifestCount(h); n != 7 {
		t.Errorf("%d sets left, want 7", n)
	}
}

func TestPruneNoRule(t *testing.T) {
	t.Parallel()
	h := pruneHarness(t)
	delete(h.vars, config.EnvRetentionDaily)
	r := h.run(context.Background(), "prune")
	if r.code != ExitUsage || !strings.Contains(r.stderr, "no retention rule is configured") {
		t.Errorf("exit %d\n%s", r.code, r.stderr)
	}
	if len(h.store.Calls()) != 0 {
		t.Errorf("touched the bucket: %v", h.store.Calls())
	}
}

func TestPruneDeletionFails(t *testing.T) {
	t.Parallel()
	h := pruneHarness(t)
	h.store.FailDelete = func(key string) error {
		if strings.Contains(key, "2026-11-29") {
			return errors.New("AccessDenied")
		}
		return nil
	}
	r := h.run(context.Background(), "prune")
	if r.code != ExitFailure {
		t.Errorf("exit %d, want 1", r.code)
	}
	if !strings.Contains(r.stdout, "2026-11-29T020000Z  complete  delete failed") || !strings.Contains(r.stdout, "2 of 10 set(s) deleted.") {
		t.Errorf("stdout:\n%s", r.stdout)
	}
	if !strings.Contains(r.stderr, "retention failed (2 set(s) deleted)") || !strings.Contains(r.stderr, "AccessDenied") {
		t.Errorf("stderr:\n%s", r.stderr)
	}
}
