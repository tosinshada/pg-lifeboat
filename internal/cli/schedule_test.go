package cli

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tosinshada/pg-lifeboat/internal/config"
	"github.com/tosinshada/pg-lifeboat/internal/pgserver"
	"github.com/tosinshada/pg-lifeboat/internal/storage"
)

// fakeClock is a clock whose waits pass at once. When the time reaches
// stop, the run's context is cancelled.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	stop   time.Time
	cancel context.CancelFunc
	waits  []time.Duration
	// onWait is called after each wait with the new time.
	onWait func(now time.Time)
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	c.waits = append(c.waits, d)
	c.now = c.now.Add(d)
	now := c.now
	done := !now.Before(c.stop)
	c.mu.Unlock()
	if c.onWait != nil {
		c.onWait(now)
	}
	if done {
		c.cancel()
		return nil
	}
	ch := make(chan time.Time, 1)
	ch <- now
	return ch
}

// newScheduleHarness runs schedule with expr from start until stop.
func newScheduleHarness(t *testing.T, expr string, start, stop time.Time, dbs ...string) (*harness, context.Context) {
	t.Helper()
	h := newHarness(t, dbs...)
	h.vars[config.EnvSchedule] = expr
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.clock = &fakeClock{now: start, stop: stop, cancel: cancel}
	return h, ctx
}

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

// setIDs returns the stored sets, oldest first.
func setIDs(t *testing.T, h *harness) []string {
	t.Helper()
	ids, err := storage.SetIDs(context.Background(), h.store, layoutOf())
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(ids)
	return ids
}

func TestScheduleRunsAtMatchingTimes(t *testing.T) {
	t.Parallel()
	h, ctx := newScheduleHarness(t, "*/5 * * * *", at("2026-12-07T10:01:00Z"), at("2026-12-07T10:13:00Z"), "a")
	r := h.run(ctx, "schedule")
	if r.code != ExitOK {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	if r.stdout != "" {
		t.Errorf("stdout = %q, want nothing", r.stdout)
	}
	if got, want := setIDs(t, h), []string{"2026-12-07T100500Z", "2026-12-07T101000Z"}; !slices.Equal(got, want) {
		t.Errorf("sets = %v, want %v", got, want)
	}
	for _, w := range h.clock.waits {
		if w > time.Minute {
			t.Errorf("slept %s without reading the clock", w)
		}
	}
	if !strings.Contains(r.stderr, "scheduler stopped") {
		t.Errorf("no stop line:\n%s", r.stderr)
	}
}

func TestScheduleLogsNextRun(t *testing.T) {
	t.Parallel()
	h, ctx := newScheduleHarness(t, "0 2 * * *", at("2026-12-07T15:00:00Z"), at("2026-12-07T15:05:00Z"), "a")
	r := h.run(ctx, "schedule")
	if r.code != ExitOK {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	for _, want := range []string{`msg="scheduler started"`, `next_run="2026-12-08 02:00 UTC"`, "time_zone=UTC", `schedule="0 2 * * *"`} {
		if !strings.Contains(r.stderr, want) {
			t.Errorf("log lacks %s:\n%s", want, r.stderr)
		}
	}
	if h.disc.connects != 0 || len(h.store.Calls()) != 0 {
		t.Errorf("connected before the first run: %d connects, calls %v", h.disc.connects, h.store.Calls())
	}
}

func TestScheduleDiscoversEachRun(t *testing.T) {
	t.Parallel()
	h, ctx := newScheduleHarness(t, "0 2 * * *", at("2026-12-07T01:00:00Z"), at("2026-12-08T03:00:00Z"), "a")
	added := false
	h.onDump = func(string) {
		if !added {
			added = true
			h.disc.listing = append(h.disc.listing, pgserver.Database{Name: "created", Owner: "o", Encoding: "UTF8", Collate: "C", CType: "C", LocaleProvider: "libc", AllowConn: true})
		}
	}
	r := h.run(ctx, "schedule")
	if r.code != ExitOK {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	ids := setIDs(t, h)
	if len(ids) != 2 {
		t.Fatalf("sets = %v", ids)
	}
	if n := len(readManifest(t, h, ids[0]).Databases); n != 1 {
		t.Errorf("first set has %d databases", n)
	}
	second := readManifest(t, h, ids[1])
	if len(second.Databases) != 2 || second.Databases[1].Name != "created" || !second.Databases[1].Stored() {
		t.Errorf("second set databases = %+v", second.Databases)
	}
}

func TestScheduleTimeZone(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		expr        string
		start, stop time.Time
		want        []string
		log         string
	}{
		{"winter", "0 2 * * *", at("2026-12-07T00:30:00Z"), at("2026-12-07T02:00:00Z"),
			[]string{"2026-12-07T010000Z"}, `next_run="2026-12-07 02:00 CET"`},
		{"skipped hour", "30 2 * * *", at("2027-03-27T23:00:00Z"), at("2027-03-28T23:00:00Z"),
			nil, `next_run="2027-03-29 02:30 CEST"`},
		{"repeated hour", "30 2 * * *", at("2026-10-24T22:00:00Z"), at("2026-10-25T12:00:00Z"),
			[]string{"2026-10-25T003000Z"}, `next_run="2026-10-26 02:30 CET"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h, ctx := newScheduleHarness(t, tt.expr, tt.start, tt.stop, "a")
			h.vars[config.EnvTZ] = "Europe/Berlin"
			r := h.run(ctx, "schedule")
			if r.code != ExitOK {
				t.Fatalf("exit %d\n%s", r.code, r.stderr)
			}
			if got := setIDs(t, h); !slices.Equal(got, tt.want) {
				t.Errorf("sets = %v, want %v", got, tt.want)
			}
			if !strings.Contains(r.stderr, tt.log) || !strings.Contains(r.stderr, "time_zone=Europe/Berlin") {
				t.Errorf("log lacks %s:\n%s", tt.log, r.stderr)
			}
		})
	}
}

func TestScheduleSkipsOverlappingTimes(t *testing.T) {
	t.Parallel()
	h, ctx := newScheduleHarness(t, "0 * * * *", at("2026-12-07T09:59:00Z"), at("2026-12-07T13:30:00Z"), "a")
	long := true
	h.onDump = func(string) {
		if long {
			long = false
			h.clock.Advance(2*time.Hour + 20*time.Minute)
		}
	}
	r := h.run(ctx, "schedule")
	if r.code != ExitOK {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	if got, want := setIDs(t, h), []string{"2026-12-07T100000Z", "2026-12-07T130000Z"}; !slices.Equal(got, want) {
		t.Errorf("sets = %v, want %v", got, want)
	}
	if strings.Count(r.stderr, "scheduled runs skipped") != 1 || !strings.Contains(r.stderr, `skipped=2 next_run="2026-12-07 13:00 UTC"`) {
		t.Errorf("skip warning:\n%s", r.stderr)
	}
}

func TestScheduleKeepsRunningAfterFailure(t *testing.T) {
	t.Parallel()
	h, ctx := newScheduleHarness(t, "0 2 * * *", at("2026-12-07T01:00:00Z"), at("2026-12-08T03:00:00Z"), "a")
	p := newPings(t)
	h.vars[config.EnvHeartbeatURL] = p.url()
	h.disc.err = errors.New("connection refused")
	h.clock.onWait = func(now time.Time) {
		if now.After(at("2026-12-07T03:00:00Z")) {
			h.disc.err = nil
		}
	}
	r := h.run(ctx, "schedule")
	if r.code != ExitOK {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	if got := setIDs(t, h); !slices.Equal(got, []string{"2026-12-08T020000Z"}) {
		t.Errorf("sets = %v", got)
	}
	if !strings.Contains(r.stderr, `level=ERROR msg="scheduled run finished" set=- status=failed`) || !strings.Contains(r.stderr, "connection refused") {
		t.Errorf("failed run not reported:\n%s", r.stderr)
	}
	if got := p.got(); !slices.Equal(got, []string{"/ping/" + heartbeatToken + "/fail", "/ping/" + heartbeatToken}) {
		t.Errorf("heartbeats = %v", got)
	}
}

func TestScheduleRunOutcomeLogged(t *testing.T) {
	t.Parallel()
	h, ctx := newScheduleHarness(t, "0 2 * * *", at("2026-12-07T01:59:00Z"), at("2026-12-07T02:30:00Z"), "a", "b", "c")
	h.vars[config.EnvRetentionCount] = "5"
	h.onDump = func(string) { h.clock.Advance(10 * time.Second) }
	r := h.run(ctx, "schedule")
	if r.code != ExitOK {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	want := `level=INFO msg="scheduled run finished" set=2026-12-07T020000Z status=complete stored=3/3 duration=30s retention="0 set(s) deleted" next_run="2026-12-08 02:00 UTC"`
	if !strings.Contains(r.stderr, want) {
		t.Errorf("log lacks\n%s\n%s", want, r.stderr)
	}
	if r.stdout != "" {
		t.Errorf("stdout = %q", r.stdout)
	}
}

func TestScheduleStoppedDuringRun(t *testing.T) {
	t.Parallel()
	h, ctx := newScheduleHarness(t, "0 2 * * *", at("2026-12-07T01:59:00Z"), at("2026-12-09T00:00:00Z"), "a", "b")
	p := newPings(t)
	h.vars[config.EnvHeartbeatURL] = p.url()
	h.blockDB = "b"
	h.onBlock = h.clock.cancel
	r := h.run(ctx, "schedule")
	if r.code != ExitFailure {
		t.Errorf("exit %d, want 1\n%s", r.code, r.stderr)
	}
	if _, ok := h.store.Object(layoutOf().Key("2026-12-07T020000Z", storage.ManifestName)); ok {
		t.Error("a manifest was written for the interrupted run")
	}
	p.want(t, false)
}

func TestScheduleRequiresSchedule(t *testing.T) {
	t.Parallel()
	h := newHarness(t, "a")
	r := h.run(context.Background(), "schedule")
	if r.code != ExitUsage || !strings.Contains(r.stderr, config.EnvSchedule) || !strings.Contains(r.stderr, "backup command") {
		t.Errorf("exit %d\n%s", r.code, r.stderr)
	}
}
