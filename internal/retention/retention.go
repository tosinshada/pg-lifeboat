// Package retention decides which backup sets the PGL_RETENTION_* rules
// keep and deletes the others.
//
// Deciding is a pure function of the sets, the rules and the time. Deleting
// removes a set's manifest first, so a deletion that stops partway leaves an
// incomplete set rather than a manifest pointing at missing objects.
package retention

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"time"

	"github.com/tosinshada/pg-lifeboat/internal/config"
	"github.com/tosinshada/pg-lifeboat/internal/manifest"
	"github.com/tosinshada/pg-lifeboat/internal/storage"
)

// Reason says why a set is kept.
type Reason string

// Rules and safeguards that keep sets.
const (
	ReasonCount   Reason = "count"
	ReasonDays    Reason = "days"
	ReasonDaily   Reason = "daily"
	ReasonWeekly  Reason = "weekly"
	ReasonMonthly Reason = "monthly"

	ReasonNewestComplete    Reason = "newest complete set"
	ReasonNewerThanComplete Reason = "newer than the newest complete set"
	ReasonNoComplete        Reason = "no complete set exists"
	ReasonInProgress        Reason = "may still be in progress"
	ReasonUnreadable        Reason = "manifest cannot be read"
	ReasonNotASet           Reason = "not a set identifier"
)

// InProgressAge is how long a set without a manifest is assumed to be a
// backup still being written.
const InProgressAge = 24 * time.Hour

// Decision is the outcome for one set.
type Decision struct {
	Set storage.Set
	// Time is the set's time from its identifier; zero when it is not one.
	Time    time.Time
	Keep    bool
	Reasons []Reason
}

func (d *Decision) keep(r Reason) {
	for _, have := range d.Reasons {
		if have == r {
			return
		}
	}
	d.Keep = true
	d.Reasons = append(d.Reasons, r)
}

// Decide applies rules to sets at time now. The result is in the order of
// sets. It does not look at whether rules are configured: with no rule set,
// only the safeguards keep sets.
func Decide(sets []storage.Set, rules config.Retention, now time.Time) []Decision {
	out := make([]Decision, len(sets))
	var complete []*Decision
	for i, s := range sets {
		d := &out[i]
		d.Set = s
		t, err := time.Parse(storage.SetIDLayout, s.ID)
		if err != nil {
			d.keep(ReasonNotASet)
			continue
		}
		d.Time = t
		if s.Status == manifest.StatusComplete && s.Manifest != nil {
			complete = append(complete, d)
		}
	}
	sort.SliceStable(complete, func(i, j int) bool { return complete[i].Time.After(complete[j].Time) })

	// Rules.
	for i, d := range complete {
		if i < rules.Count {
			d.keep(ReasonCount)
		}
	}
	if rules.Days > 0 {
		window := time.Duration(rules.Days) * 24 * time.Hour
		for i := range out {
			if d := &out[i]; !d.Time.IsZero() && now.Sub(d.Time) < window {
				d.keep(ReasonDays)
			}
		}
	}
	tier(complete, rules.Daily, ReasonDaily, func(t time.Time) string { return t.Format("2006-01-02") })
	tier(complete, rules.Weekly, ReasonWeekly, func(t time.Time) string {
		y, w := t.ISOWeek()
		return fmt.Sprintf("%d-W%02d", y, w)
	})
	tier(complete, rules.Monthly, ReasonMonthly, func(t time.Time) string { return t.Format("2006-01") })

	// Safeguards.
	var newest time.Time
	if len(complete) > 0 {
		complete[0].keep(ReasonNewestComplete)
		newest = complete[0].Time
	}
	for i := range out {
		d := &out[i]
		if d.Time.IsZero() {
			continue
		}
		switch {
		case len(complete) == 0:
			d.keep(ReasonNoComplete)
		case d.Time.After(newest):
			d.keep(ReasonNewerThanComplete)
		}
		switch d.Set.Status {
		case storage.StatusIncomplete:
			if now.Sub(d.Time) < InProgressAge {
				d.keep(ReasonInProgress)
			}
		case storage.StatusUnreadable:
			d.keep(ReasonUnreadable)
		}
	}
	return out
}

// tier keeps the newest complete set of each of the n most recent buckets
// that have one. complete is newest first.
func tier(complete []*Decision, n int, reason Reason, bucket func(time.Time) string) {
	if n <= 0 {
		return
	}
	seen := map[string]bool{}
	for _, d := range complete {
		key := bucket(d.Time.UTC())
		if seen[key] {
			continue
		}
		if len(seen) == n {
			return
		}
		seen[key] = true
		d.keep(reason)
	}
}

// Report is what a retention pass did.
type Report struct {
	Decisions []Decision
	// Deleted lists the sets removed completely.
	Deleted []Decision
	// Err joins every failure; nil when all deletions succeeded.
	Err error
}

// Apply deletes every set in decisions that is not kept. With dryRun it
// deletes nothing. It continues past failures and reports them all in the
// returned report's Err.
func Apply(ctx context.Context, st storage.Store, l storage.Layout, decisions []Decision, dryRun bool, logger *slog.Logger) Report {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	rep := Report{Decisions: decisions}
	var errs []error
	for _, d := range decisions {
		if d.Set.Status == storage.StatusUnreadable {
			logger.Warn("backup set kept: its manifest cannot be read", "set", d.Set.ID, "error", errString(d.Set.Err))
		}
		if d.Keep || dryRun {
			continue
		}
		if err := deleteSet(ctx, st, l, d.Set.ID); err != nil {
			errs = append(errs, err)
			if ctx.Err() != nil {
				break
			}
			continue
		}
		logger.Info("backup set deleted", "set", d.Set.ID, "status", d.Set.Status)
		rep.Deleted = append(rep.Deleted, d)
	}
	rep.Err = errors.Join(errs...)
	return rep
}

// Run finds the server's sets, decides and applies.
func Run(ctx context.Context, st storage.Store, l storage.Layout, rules config.Retention, now time.Time, dryRun bool, logger *slog.Logger) Report {
	sets, err := storage.FindSets(ctx, st, l)
	if err != nil {
		return Report{Err: err}
	}
	return Apply(ctx, st, l, Decide(sets, rules, now), dryRun, logger)
}

// deleteSet removes the manifest, then every other object of the set.
func deleteSet(ctx context.Context, st storage.Store, l storage.Layout, id string) error {
	if err := st.Delete(ctx, []string{l.Key(id, storage.ManifestName)}); err != nil {
		return fmt.Errorf("deleting backup set %s: %w", id, err)
	}
	keys, err := st.ListKeys(ctx, l.SetPath(id))
	if err != nil {
		return fmt.Errorf("deleting backup set %s: %w", id, err)
	}
	if len(keys) == 0 {
		return nil
	}
	if err := st.Delete(ctx, keys); err != nil {
		return fmt.Errorf("deleting backup set %s (its manifest is already gone, so it now lists as incomplete): %w", id, err)
	}
	return nil
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
