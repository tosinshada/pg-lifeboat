package retention

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tosinshada/pg-lifeboat/internal/config"
	"github.com/tosinshada/pg-lifeboat/internal/manifest"
	"github.com/tosinshada/pg-lifeboat/internal/storage"
	"github.com/tosinshada/pg-lifeboat/internal/storage/storagetest"
)

var now = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

const (
	complete   = manifest.StatusComplete
	partial    = manifest.StatusPartial
	failed     = manifest.StatusFailed
	incomplete = storage.StatusIncomplete
	unreadable = storage.StatusUnreadable
)

// set builds a set at t with status.
func set(t time.Time, status string) storage.Set {
	s := storage.Set{ID: storage.SetID(t), Status: status}
	switch status {
	case complete, partial, failed:
		s.Manifest = &manifest.Manifest{SetID: s.ID, Status: status}
	case unreadable:
		s.Err = errors.New("manifest format_version 2 is newer")
	}
	return s
}

func at(s string) time.Time {
	t, err := time.Parse("2006-01-02 15:04", s)
	if err != nil {
		panic(err)
	}
	return t
}

func ago(d time.Duration) time.Time { return now.Add(-d) }

const day = 24 * time.Hour

// newestFirst sorts sets the way FindSets returns them.
func newestFirst(sets []storage.Set) []storage.Set {
	slices.SortFunc(sets, func(a, b storage.Set) int { return strings.Compare(b.ID, a.ID) })
	return sets
}

func kept(ds []Decision) map[string][]Reason {
	out := map[string][]Reason{}
	for _, d := range ds {
		if d.Keep {
			out[d.Set.ID] = d.Reasons
		}
	}
	return out
}

func idOf(t time.Time) string { return storage.SetID(t) }

func wantKept(t *testing.T, ds []Decision, want ...time.Time) {
	t.Helper()
	k := kept(ds)
	var wantIDs []string
	for _, w := range want {
		wantIDs = append(wantIDs, idOf(w))
		if _, ok := k[idOf(w)]; !ok {
			t.Errorf("set %s deleted, want kept", idOf(w))
		}
	}
	for id, reasons := range k {
		if !slices.Contains(wantIDs, id) {
			t.Errorf("set %s kept (%v), want deleted", id, reasons)
		}
	}
}

func reasonsOf(ds []Decision, t time.Time) []Reason {
	for _, d := range ds {
		if d.Set.ID == idOf(t) {
			return d.Reasons
		}
	}
	return nil
}

func TestCountKeepsNewestComplete(t *testing.T) {
	sets := []storage.Set{
		set(ago(1*day), complete), set(ago(2*day), partial), set(ago(3*day), complete),
		set(ago(4*day), complete), set(ago(5*day), complete),
	}
	ds := Decide(sets, config.Retention{Count: 3}, now)
	wantKept(t, ds, ago(1*day), ago(3*day), ago(4*day))
	if r := reasonsOf(ds, ago(4*day)); !slices.Contains(r, ReasonCount) {
		t.Errorf("reasons = %v", r)
	}
}

func TestRulesCombineAsUnion(t *testing.T) {
	var sets []storage.Set
	for d := at("2026-10-01 02:00"); !d.After(at("2026-12-07 02:00")); d = d.Add(day) {
		sets = append(sets, set(d, complete))
	}
	ds := Decide(newestFirst(sets), config.Retention{Count: 2, Monthly: 3}, at("2026-12-07 12:00"))
	wantKept(t, ds, at("2026-12-07 02:00"), at("2026-12-06 02:00"), at("2026-11-30 02:00"), at("2026-10-31 02:00"))
	if r := reasonsOf(ds, at("2026-12-07 02:00")); !slices.Contains(r, ReasonCount) || !slices.Contains(r, ReasonMonthly) {
		t.Errorf("one set fills several tiers: reasons = %v", r)
	}
}

func TestGapsDoNotShrinkHistory(t *testing.T) {
	// Complete sets on 20 of the last 30 days; none in the 5 days before
	// today, and none on days 11 to 15.
	var sets []storage.Set
	var days []time.Time
	for i := 6; i <= 30; i++ {
		if i >= 11 && i <= 15 {
			continue
		}
		d := ago(time.Duration(i) * day)
		days = append(days, d)
		sets = append(sets, set(d, complete))
	}
	ds := Decide(sets, config.Retention{Daily: 7}, now)
	wantKept(t, ds, days[:7]...)
	if r := reasonsOf(ds, days[6]); !slices.Contains(r, ReasonDaily) {
		t.Errorf("7th day reasons = %v", r)
	}
}

func TestSeveralSetsInOneDay(t *testing.T) {
	sets := []storage.Set{
		set(at("2026-12-07 14:00"), complete), set(at("2026-12-07 02:00"), complete),
		set(at("2026-12-06 14:00"), complete), set(at("2026-12-05 14:00"), complete),
	}
	ds := Decide(sets, config.Retention{Daily: 2}, at("2026-12-07 15:00"))
	wantKept(t, ds, at("2026-12-07 14:00"), at("2026-12-06 14:00"))
}

func TestISOWeekAcrossYearBoundary(t *testing.T) {
	sets := []storage.Set{set(at("2027-01-02 02:00"), complete), set(at("2026-12-31 02:00"), complete)}
	ds := Decide(sets, config.Retention{Weekly: 1}, at("2027-01-02 12:00"))
	wantKept(t, ds, at("2027-01-02 02:00"))
}

func TestWeeklyAndMonthlyBuckets(t *testing.T) {
	var sets []storage.Set
	for d := at("2026-09-01 02:00"); !d.After(at("2026-12-07 02:00")); d = d.Add(day) {
		sets = append(sets, set(d, complete))
	}
	ds := Decide(newestFirst(sets), config.Retention{Daily: 7, Weekly: 4, Monthly: 6}, at("2026-12-07 12:00"))
	// Daily: 1-7 Dec. Weekly (ISO weeks end on Sunday): 7 Dec (Mon, W50),
	// 6 Dec (W49), 29 Nov (W48), 22 Nov (W47). Monthly: 7 Dec, 30 Nov,
	// 31 Oct, 30 Sep.
	var want []time.Time
	for d := 1; d <= 7; d++ {
		want = append(want, at(fmt.Sprintf("2026-12-%02d 02:00", d)))
	}
	want = append(want, at("2026-11-29 02:00"), at("2026-11-22 02:00"), at("2026-11-30 02:00"),
		at("2026-10-31 02:00"), at("2026-09-30 02:00"))
	wantKept(t, ds, want...)
}

func TestPartialKeptOnlyByAge(t *testing.T) {
	sets := []storage.Set{set(ago(12*time.Hour), complete), set(ago(1*day), partial), set(ago(3*day), partial)}
	ds := Decide(sets, config.Retention{Count: 1, Days: 2}, now)
	wantKept(t, ds, ago(12*time.Hour), ago(1*day))
}

func TestPartialAndFailedNeverFillSlots(t *testing.T) {
	sets := []storage.Set{set(ago(1*day), complete), set(ago(2*day), partial), set(ago(3*day), failed), set(ago(4*day), complete)}
	ds := Decide(sets, config.Retention{Count: 2, Daily: 2}, now)
	wantKept(t, ds, ago(1*day), ago(4*day))
}

func TestDaysKeepsEveryStatus(t *testing.T) {
	sets := []storage.Set{
		set(ago(1*day), complete), set(ago(2*day), failed), set(ago(3*day), incomplete),
		set(ago(4*day), partial), set(ago(9*day), complete),
	}
	ds := Decide(sets, config.Retention{Days: 7}, now)
	wantKept(t, ds, ago(1*day), ago(2*day), ago(3*day), ago(4*day))
}

func TestNewestCompleteSurvivesLongOutage(t *testing.T) {
	sets := []storage.Set{set(ago(30*day), complete), set(ago(31*day), complete)}
	ds := Decide(sets, config.Retention{Days: 7}, now)
	wantKept(t, ds, ago(30*day))
	if r := reasonsOf(ds, ago(30*day)); !slices.Equal(r, []Reason{ReasonNewestComplete}) {
		t.Errorf("reasons = %v", r)
	}
}

func TestPartialAfterCompleteIsKept(t *testing.T) {
	sets := []storage.Set{set(ago(10*time.Hour), partial), set(ago(34*time.Hour), complete), set(ago(58*time.Hour), complete)}
	ds := Decide(sets, config.Retention{Count: 1}, now)
	wantKept(t, ds, ago(10*time.Hour), ago(34*time.Hour))
	if r := reasonsOf(ds, ago(10*time.Hour)); !slices.Contains(r, ReasonNewerThanComplete) {
		t.Errorf("reasons = %v", r)
	}
}

func TestNoCompleteSetDeletesNothing(t *testing.T) {
	sets := []storage.Set{set(ago(1*day), partial), set(ago(20*day), failed), set(ago(40*day), incomplete)}
	ds := Decide(sets, config.Retention{Count: 1, Daily: 1}, now)
	wantKept(t, ds, ago(1*day), ago(20*day), ago(40*day))
}

func TestIncompleteSets(t *testing.T) {
	sets := []storage.Set{
		set(ago(2*day), complete), set(ago(3*day), incomplete), set(ago(4*day), complete),
	}
	ds := Decide(sets, config.Retention{Count: 1}, now)
	wantKept(t, ds, ago(2*day))

	// Less than 24 hours old: may still be running in another process.
	sets = []storage.Set{set(ago(2*time.Hour), complete), set(ago(3*time.Hour), incomplete)}
	ds = Decide(sets, config.Retention{Count: 1}, now)
	wantKept(t, ds, ago(2*time.Hour), ago(3*time.Hour))
	if r := reasonsOf(ds, ago(3*time.Hour)); !slices.Contains(r, ReasonInProgress) {
		t.Errorf("reasons = %v", r)
	}
}

func TestUnreadableAndForeignSetsAreKept(t *testing.T) {
	sets := []storage.Set{set(ago(1*day), complete), set(ago(90*day), unreadable), {ID: "notes", Status: incomplete}}
	ds := Decide(sets, config.Retention{Count: 1}, now)
	k := kept(ds)
	if _, ok := k[idOf(ago(90*day))]; !ok {
		t.Error("unreadable set deleted")
	}
	if r, ok := k["notes"]; !ok || !slices.Equal(r, []Reason{ReasonNotASet}) {
		t.Errorf("foreign directory: kept=%v reasons=%v", ok, r)
	}
}

func TestDecisionsFollowInputOrder(t *testing.T) {
	sets := []storage.Set{set(ago(1*day), complete), set(ago(2*day), complete)}
	ds := Decide(sets, config.Retention{Count: 1}, now)
	if ds[0].Set.ID != sets[0].ID || ds[1].Set.ID != sets[1].ID || !ds[0].Time.Equal(ago(1*day)) {
		t.Errorf("decisions = %+v", ds)
	}
}

// --- Apply ---

var layout = storage.Layout{Prefix: "pg", Server: "prod"}

func store(t *testing.T, sets ...storage.Set) *storagetest.Memory {
	t.Helper()
	m := storagetest.NewMemory()
	for _, s := range sets {
		if s.Manifest != nil {
			s.Manifest.FormatVersion = manifest.FormatVersion
			s.Manifest.Compression = manifest.Compression
			data, err := manifest.Encode(s.Manifest)
			if err != nil {
				t.Fatal(err)
			}
			m.SetObject(layout.Key(s.ID, storage.ManifestName), data)
		}
		m.SetObject(layout.Key(s.ID, storage.GlobalsName), []byte("roles"))
		m.SetObject(layout.Key(s.ID, storage.DatabaseKey("app")), []byte("dump"))
	}
	return m
}

func TestApplyDeletesManifestFirst(t *testing.T) {
	old, newer := set(ago(3*day), complete), set(ago(1*day), complete)
	m := store(t, newer, old)
	rep := Run(context.Background(), m, layout, config.Retention{Count: 1}, now, false, nil)
	if rep.Err != nil {
		t.Fatal(rep.Err)
	}
	if len(rep.Deleted) != 1 || rep.Deleted[0].Set.ID != old.ID {
		t.Fatalf("deleted = %+v", rep.Deleted)
	}
	var deletes []string
	for _, c := range m.Calls() {
		if strings.HasPrefix(c, "delete ") {
			deletes = append(deletes, strings.TrimPrefix(c, "delete "))
		}
	}
	if len(deletes) != 3 || deletes[0] != layout.Key(old.ID, storage.ManifestName) {
		t.Errorf("deletes = %v, want the manifest first", deletes)
	}
	for _, k := range m.Keys() {
		if strings.HasPrefix(k, layout.SetPath(old.ID)) {
			t.Errorf("left behind: %s", k)
		}
	}
	if len(m.Keys()) != 3 {
		t.Errorf("keys = %v, want the newer set untouched", m.Keys())
	}
}

func TestApplyFailureAfterManifestLeavesIncompleteSet(t *testing.T) {
	old, mid, newer := set(ago(5*day), complete), set(ago(3*day), complete), set(ago(1*day), complete)
	m := store(t, newer, mid, old)
	dump := layout.Key(old.ID, storage.DatabaseKey("app"))
	m.FailDelete = func(key string) error {
		if key == dump {
			return errors.New("access denied")
		}
		return nil
	}
	rep := Run(context.Background(), m, layout, config.Retention{Count: 1}, now, false, nil)
	if rep.Err == nil || !strings.Contains(rep.Err.Error(), dump) || !strings.Contains(rep.Err.Error(), old.ID) {
		t.Fatalf("err = %v, want it to name the set and the key", rep.Err)
	}
	if len(rep.Deleted) != 1 || rep.Deleted[0].Set.ID != mid.ID {
		t.Errorf("deleted = %v, want the other set to be deleted anyway", rep.Deleted)
	}
	sets, err := storage.FindSets(context.Background(), m, layout)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sets {
		if s.ID == old.ID && s.Status != incomplete {
			t.Errorf("status = %s, want incomplete", s.Status)
		}
	}

	// A day later the leftovers are removed.
	m.FailDelete = nil
	rep = Run(context.Background(), m, layout, config.Retention{Count: 1}, now.Add(day), false, nil)
	if rep.Err != nil {
		t.Fatal(rep.Err)
	}
	for _, k := range m.Keys() {
		if strings.HasPrefix(k, layout.SetPath(old.ID)) {
			t.Errorf("left behind: %s", k)
		}
	}
}

func TestApplyDryRunDeletesNothing(t *testing.T) {
	m := store(t, set(ago(1*day), complete), set(ago(2*day), complete), set(ago(3*day), complete))
	before := m.Keys()
	rep := Run(context.Background(), m, layout, config.Retention{Count: 1}, now, true, nil)
	if rep.Err != nil || len(rep.Deleted) != 0 {
		t.Fatalf("report = %+v", rep)
	}
	if !slices.Equal(m.Keys(), before) {
		t.Error("dry run deleted objects")
	}
	deletes := 0
	for _, d := range rep.Decisions {
		if !d.Keep {
			deletes++
		}
	}
	if deletes != 2 {
		t.Errorf("decisions mark %d sets for deletion, want 2", deletes)
	}
}

func TestRunListingFailure(t *testing.T) {
	m := store(t, set(ago(1*day), complete))
	m.FailList = errors.New("listing s3://memory/pg/prod/: access denied")
	rep := Run(context.Background(), m, layout, config.Retention{Count: 1}, now, false, nil)
	if rep.Err == nil || !strings.Contains(rep.Err.Error(), "access denied") {
		t.Errorf("err = %v", rep.Err)
	}
}
