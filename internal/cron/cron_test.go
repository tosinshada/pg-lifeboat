package cron

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func utc(s string) time.Time {
	t, err := time.Parse("2006-01-02 15:04", s)
	if err != nil {
		panic(err)
	}
	return t
}

func mustLoad(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatalf("load %s: %v", name, err)
	}
	return loc
}

// nexts returns the first n times after from.
func nexts(t *testing.T, s *Schedule, from time.Time, n int) []time.Time {
	t.Helper()
	var out []time.Time
	for range n {
		next, ok := s.Next(from)
		if !ok {
			t.Fatalf("%q: no time after %s", s, from)
		}
		out = append(out, next)
		from = next
	}
	return out
}

func TestNext(t *testing.T) {
	tests := []struct {
		expr string
		from string
		want []string
	}{
		{"*/5 * * * *", "2026-12-07 10:01", []string{"2026-12-07 10:05", "2026-12-07 10:10", "2026-12-07 10:15"}},
		{"0 2 * * *", "2026-12-07 15:00", []string{"2026-12-08 02:00", "2026-12-09 02:00"}},
		{"0 2 * * *", "2026-12-07 02:00", []string{"2026-12-08 02:00"}},
		// 2026-12-07 is a Monday.
		{"30 1 * * mon-fri", "2026-12-11 02:00", []string{"2026-12-14 01:30", "2026-12-15 01:30"}},
		{"30 1 * * MON-FRI", "2026-12-12 00:00", []string{"2026-12-14 01:30"}},
		// Day of month OR day of week: the 1st and every Sunday.
		{"0 3 1 * sun", "2026-11-28 00:00", []string{"2026-11-29 03:00", "2026-12-01 03:00", "2026-12-06 03:00"}},
		// A day field starting with * makes the rule an AND.
		{"0 0 */2 * mon", "2026-12-01 00:00", []string{"2026-12-07 00:00", "2026-12-21 00:00"}},
		{"0 0 * * 7", "2026-12-07 00:00", []string{"2026-12-13 00:00"}},
		{"0 0 * * 0", "2026-12-07 00:00", []string{"2026-12-13 00:00"}},
		{"0 0 * * 5-7", "2026-12-07 00:00", []string{"2026-12-11 00:00", "2026-12-12 00:00", "2026-12-13 00:00"}},
		{"15,45 9-10 * * *", "2026-12-07 09:20", []string{"2026-12-07 09:45", "2026-12-07 10:15", "2026-12-07 10:45", "2026-12-08 09:15"}},
		{"0 8-18/4 * * *", "2026-12-07 00:00", []string{"2026-12-07 08:00", "2026-12-07 12:00", "2026-12-07 16:00", "2026-12-08 08:00"}},
		{"10/20 * * * *", "2026-12-07 00:00", []string{"2026-12-07 00:10", "2026-12-07 00:30", "2026-12-07 00:50"}},
		{"0 0 1 jan,jul *", "2026-02-01 00:00", []string{"2026-07-01 00:00", "2027-01-01 00:00"}},
		{"0 0 29 feb *", "2026-01-01 00:00", []string{"2028-02-29 00:00"}},
		{"0 0 31 * *", "2026-01-31 00:00", []string{"2026-03-31 00:00", "2026-05-31 00:00"}},
		{"@daily", "2026-12-07 15:00", []string{"2026-12-08 00:00"}},
		{"@midnight", "2026-12-07 15:00", []string{"2026-12-08 00:00"}},
		{"@hourly", "2026-12-07 15:59", []string{"2026-12-07 16:00"}},
		{"@weekly", "2026-12-07 15:00", []string{"2026-12-13 00:00"}},
		{"@monthly", "2026-12-07 15:00", []string{"2027-01-01 00:00"}},
		{"@yearly", "2026-12-07 15:00", []string{"2027-01-01 00:00"}},
		{"@ANNUALLY", "2026-12-07 15:00", []string{"2027-01-01 00:00"}},
	}
	for _, tt := range tests {
		t.Run(tt.expr+" from "+tt.from, func(t *testing.T) {
			s, err := Parse(tt.expr, nil)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			got := nexts(t, s, utc(tt.from), len(tt.want))
			for i, w := range tt.want {
				if !got[i].Equal(utc(w)) {
					t.Errorf("next #%d = %s, want %s", i+1, got[i].UTC().Format("2006-01-02 15:04"), w)
				}
			}
		})
	}
}

func TestNextIgnoresSecondsOfAfter(t *testing.T) {
	s, err := Parse("* * * * *", nil)
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 12, 7, 10, 0, 59, 999, time.UTC)
	got, _ := s.Next(from)
	if want := utc("2026-12-07 10:01"); !got.Equal(want) {
		t.Errorf("Next = %s, want %s", got, want)
	}
}

func TestParseErrors(t *testing.T) {
	tests := []struct {
		expr string
		want string
	}{
		{"", "empty"},
		{"0 0 2 * * *", "expected 5 fields"},
		{"0 2 * *", "expected 5 fields"},
		{"60 * * * *", "minute field: 60 is out of range 0-59"},
		{"0 24 * * *", "hour field: 24 is out of range 0-23"},
		{"0 0 0 * *", "day-of-month field: 0 is out of range 1-31"},
		{"0 0 * 13 *", "month field: 13 is out of range 1-12"},
		{"0 0 * * 8", "day-of-week field: 8 is out of range 0-7"},
		{"*/0 * * * *", "minute field: step \"0\" must be a positive integer"},
		{"*/x * * * *", "minute field: step \"x\""},
		{"0 0 * foo *", "month field: \"foo\" is not a number or a three-letter name"},
		{"0 0 * * funday", "day-of-week field"},
		{"a * * * *", "minute field: \"a\" is not a number"},
		{"5-1 * * * *", "minute field: range \"5-1\" runs backwards"},
		{"1,,2 * * * *", "minute field: empty list entry"},
		{"@reboot", "unknown descriptor"},
	}
	for _, tt := range tests {
		t.Run(tt.expr, func(t *testing.T) {
			_, err := Parse(tt.expr, nil)
			if err == nil {
				t.Fatalf("Parse(%q) succeeded", tt.expr)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q does not contain %q", err, tt.want)
			}
		})
	}
}

func TestNeverMatches(t *testing.T) {
	for _, expr := range []string{"0 0 30 feb *", "0 0 31 apr *", "0 0 31 2,4,6,9,11 *"} {
		_, err := Parse(expr, nil)
		if !errors.Is(err, ErrNeverMatches) {
			t.Errorf("Parse(%q) = %v, want ErrNeverMatches", expr, err)
		}
	}
	// 30 February never exists, but the OR rule makes Mondays match.
	if _, err := Parse("0 0 30 feb mon", nil); err != nil {
		t.Errorf("Parse with day-of-week alternative: %v", err)
	}
}

func TestLocalTimeZone(t *testing.T) {
	berlin := mustLoad(t, "Europe/Berlin")
	s, err := Parse("0 2 * * *", berlin)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := s.Next(utc("2026-12-07 15:00"))
	if want := utc("2026-12-08 01:00"); !got.Equal(want) {
		t.Errorf("Next = %s, want %s (02:00 Berlin in winter)", got.UTC(), want)
	}
	if s.Location() != berlin || s.String() != "0 2 * * *" {
		t.Errorf("Location/String = %v/%q", s.Location(), s.String())
	}
}

func TestDaylightSaving(t *testing.T) {
	berlin := mustLoad(t, "Europe/Berlin")
	newYork := mustLoad(t, "America/New_York")

	t.Run("skipped hour is skipped", func(t *testing.T) {
		// Berlin springs forward 2026-03-29 02:00 -> 03:00.
		s, _ := Parse("30 2 * * *", berlin)
		got := nexts(t, s, time.Date(2026, 3, 28, 12, 0, 0, 0, berlin), 2)
		want := []time.Time{
			time.Date(2026, 3, 30, 2, 30, 0, 0, berlin),
			time.Date(2026, 3, 31, 2, 30, 0, 0, berlin),
		}
		for i := range want {
			if !got[i].Equal(want[i]) {
				t.Errorf("next #%d = %s, want %s", i+1, got[i].In(berlin), want[i])
			}
		}
	})

	t.Run("repeated hour fires once", func(t *testing.T) {
		// Berlin falls back 2026-10-25 03:00 -> 02:00.
		s, _ := Parse("30 2 * * *", berlin)
		got := nexts(t, s, time.Date(2026, 10, 24, 12, 0, 0, 0, berlin), 2)
		first := time.Date(2026, 10, 25, 0, 30, 0, 0, time.UTC) // 02:30 CEST
		if !got[0].Equal(first) {
			t.Errorf("first = %s, want %s", got[0].UTC(), first)
		}
		if want := time.Date(2026, 10, 26, 2, 30, 0, 0, berlin); !got[1].Equal(want) {
			t.Errorf("second = %s, want %s", got[1].In(berlin), want)
		}
	})

	for _, tc := range []struct {
		name string
		loc  *time.Location
		from time.Time
	}{
		{"Berlin spring", berlin, time.Date(2026, 3, 28, 20, 0, 0, 0, berlin)},
		{"Berlin autumn", berlin, time.Date(2026, 10, 24, 20, 0, 0, 0, berlin)},
		{"New York spring", newYork, time.Date(2026, 3, 7, 20, 0, 0, 0, newYork)},
		{"New York autumn", newYork, time.Date(2026, 10, 31, 20, 0, 0, 0, newYork)},
	} {
		t.Run("hourly across "+tc.name, func(t *testing.T) {
			s, _ := Parse("0 * * * *", tc.loc)
			got := nexts(t, s, tc.from, 12)
			seen := map[string]bool{}
			for i, g := range got {
				if i > 0 && !g.After(got[i-1]) {
					t.Fatalf("times not increasing: %s then %s", got[i-1], g)
				}
				wall := g.In(tc.loc).Format("2006-01-02 15:04")
				if seen[wall] {
					t.Errorf("wall clock %s fired twice", wall)
				}
				seen[wall] = true
				if g.In(tc.loc).Minute() != 0 {
					t.Errorf("fired at %s", wall)
				}
			}
		})
	}

	t.Run("New York skipped and repeated", func(t *testing.T) {
		// New York springs forward 2026-03-08 02:00 -> 03:00 and falls back
		// 2026-11-01 02:00 -> 01:00.
		s, _ := Parse("30 1,2 * * *", newYork)
		spring := nexts(t, s, time.Date(2026, 3, 8, 0, 0, 0, 0, newYork), 2)
		if want := time.Date(2026, 3, 8, 1, 30, 0, 0, newYork); !spring[0].Equal(want) {
			t.Errorf("spring #1 = %s, want %s", spring[0], want)
		}
		if want := time.Date(2026, 3, 9, 1, 30, 0, 0, newYork); !spring[1].Equal(want) {
			t.Errorf("spring #2 = %s, want %s (02:30 does not exist)", spring[1].In(newYork), want)
		}
		autumn := nexts(t, s, time.Date(2026, 11, 1, 0, 0, 0, 0, newYork), 3)
		want := []time.Time{
			time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC), // 01:30 EDT
			time.Date(2026, 11, 1, 7, 30, 0, 0, time.UTC), // 02:30 EST
			time.Date(2026, 11, 2, 6, 30, 0, 0, time.UTC), // 01:30 EST next day
		}
		for i := range want {
			if !autumn[i].Equal(want[i]) {
				t.Errorf("autumn #%d = %s, want %s", i+1, autumn[i].UTC(), want[i])
			}
		}
	})
}
