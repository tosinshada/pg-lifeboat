package cli

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/tosinshada/pg-lifeboat/internal/config"
	"github.com/tosinshada/pg-lifeboat/internal/cron"
)

// maxWait is the longest the scheduler sleeps before reading the clock
// again, so that wall-clock jumps (NTP corrections, a suspended VM) are
// noticed within a minute.
const maxWait = time.Minute

// maxSkipCount caps the count of skipped fire times; the count is only
// logged.
const maxSkipCount = 100000

func newScheduleCommand(st *state) *cobra.Command {
	return &cobra.Command{
		Use:   "schedule",
		Short: "Run backups on the PGL_SCHEDULE cron schedule until stopped",
		Long: "schedule runs a backup, with retention and the heartbeat, at every time that\n" +
			"matches PGL_SCHEDULE, evaluated in the TZ time zone (UTC by default).\n" +
			"Runs never overlap: a time that passes during a run is skipped. Each run is\n" +
			"reported in the log; nothing is written to standard output.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runSchedule(cmd.Context(), st)
		},
	}
}

// formatRunTime renders a fire time in the schedule's zone.
func formatRunTime(t time.Time, loc *time.Location) string {
	return t.In(loc).Format("2006-01-02 15:04 MST")
}

func runSchedule(ctx context.Context, st *state) error {
	cfg, err := st.load(config.ProfileSchedule)
	if err != nil {
		return err
	}
	st.warnIdentity(cfg)
	sched := cfg.Schedule
	loc := sched.Location()
	next, ok := sched.Next(st.opts.Now())
	if !ok {
		return &UsageError{Err: fmt.Errorf("%s %q: %w", config.EnvSchedule, sched.String(), cron.ErrNeverMatches)}
	}
	st.logger.Info("scheduler started", "schedule", sched.String(), "time_zone", loc.String(),
		"retention", cfg.Retention.String(), "next_run", formatRunTime(next, loc))

	for {
		if err := st.waitUntil(ctx, next); err != nil {
			st.logger.Info("scheduler stopped")
			return nil
		}
		st.logger.Info("scheduled backup starting", "scheduled_for", formatRunTime(next, loc))
		started := st.opts.Now()
		out := st.backupOnce(ctx, cfg)
		ended := st.opts.Now()

		if out.Interrupted {
			st.logger.Warn("scheduler stopped during a run")
			if out.Err != nil {
				return out.Err
			}
			return errors.New("stopped during a scheduled run")
		}

		skipped := 0
		following, ok := sched.Next(next)
		for ok && !following.After(ended) && skipped < maxSkipCount {
			skipped++
			following, ok = sched.Next(following)
		}
		next, ok = sched.Next(ended)
		if !ok {
			return fmt.Errorf("%s %q has no run time after %s", config.EnvSchedule, sched.String(), formatRunTime(ended, loc))
		}
		st.logFinished(cfg, out, ended.Sub(started), formatRunTime(next, loc))
		if skipped > 0 {
			st.logger.Warn("scheduled runs skipped because the previous run was still in progress",
				"skipped", skipped, "next_run", formatRunTime(next, loc))
		}
	}
}

// waitUntil returns once the clock reaches t, reading it at least once a
// minute, or with the context's error when it is cancelled first.
func (st *state) waitUntil(ctx context.Context, t time.Time) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		d := t.Sub(st.opts.Now())
		if d <= 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-st.opts.After(min(d, maxWait)):
		}
	}
}

// logFinished writes the one line that reports a scheduled run.
func (st *state) logFinished(cfg *config.Config, out backupOutcome, took time.Duration, nextRun string) {
	set, status, stored := "-", "failed", "-"
	if out.Result != nil {
		m := out.Result.Manifest
		set, status = m.SetID, m.Status
		stored = fmt.Sprintf("%d/%d", m.StoredCount(), len(m.Databases))
	}
	ret := "off"
	switch {
	case out.Retention != nil:
		ret = retentionState(out.Retention)
	case cfg.Retention.Configured():
		ret = "not run"
	}
	attrs := []any{"set", set, "status", status, "stored", stored,
		"duration", took.Round(100 * time.Millisecond).String(), "retention", ret, "next_run", nextRun}
	if err := out.exitError(); err != nil {
		attrs = append(attrs, "error", err.Error())
	}
	if out.succeeded() {
		st.logger.Info("scheduled run finished", attrs...)
	} else {
		st.logger.Error("scheduled run finished", attrs...)
	}
}
