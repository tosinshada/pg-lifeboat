// Package cron parses standard five-field cron expressions and finds the
// times they match in a time zone.
//
// Fields are minute (0-59), hour (0-23), day of month (1-31), month (1-12 or
// jan-dec) and day of week (0-7 or sun-sat, where 0 and 7 are Sunday). Each
// accepts *, single values, ranges (a-b), lists (a,b) and steps (*/n, a-b/n,
// a/n). The descriptors @yearly, @annually, @monthly, @weekly, @daily,
// @midnight and @hourly are also accepted.
//
// As in Vixie cron, when both the day-of-month and day-of-week fields are
// restricted (neither starts with *), a day matches if either matches.
//
// Times are found by walking forward in absolute time, so a local time that
// a daylight-saving change skips never matches, and one that occurs twice
// matches only at its first occurrence.
package cron

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// SearchYears bounds how far ahead Next looks. An expression with no match in
// this span is treated as never matching; eight years always includes a 29
// February.
const SearchYears = 8

// Schedule is a parsed cron expression bound to a time zone.
type Schedule struct {
	expr                         string
	minute, hour, dom, month, dw bits
	// domRestricted and dowRestricted are false when the field starts with
	// '*'; they decide between AND and OR for the two day fields.
	domRestricted, dowRestricted bool
	loc                          *time.Location
}

type bits uint64

func (b bits) has(n int) bool { return b&(1<<uint(n)) != 0 }

type field struct {
	name     string
	min, max int
	names    map[string]int
}

var (
	minuteField = field{name: "minute", min: 0, max: 59}
	hourField   = field{name: "hour", min: 0, max: 23}
	domField    = field{name: "day-of-month", min: 1, max: 31}
	monthField  = field{name: "month", min: 1, max: 12, names: map[string]int{
		"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
		"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
	}}
	dowField = field{name: "day-of-week", min: 0, max: 7, names: map[string]int{
		"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6,
	}}
)

var descriptors = map[string]string{
	"@yearly":   "0 0 1 1 *",
	"@annually": "0 0 1 1 *",
	"@monthly":  "0 0 1 * *",
	"@weekly":   "0 0 * * 0",
	"@daily":    "0 0 * * *",
	"@midnight": "0 0 * * *",
	"@hourly":   "0 * * * *",
}

// ErrNeverMatches reports an expression that matches no time.
var ErrNeverMatches = errors.New("the expression never matches (check the day of month against the month)")

// Parse parses expr and binds it to loc (UTC when nil).
func Parse(expr string, loc *time.Location) (*Schedule, error) {
	if loc == nil {
		loc = time.UTC
	}
	text := strings.TrimSpace(expr)
	if text == "" {
		return nil, errors.New("the expression is empty")
	}
	if strings.HasPrefix(text, "@") {
		d, ok := descriptors[strings.ToLower(text)]
		if !ok {
			return nil, fmt.Errorf("unknown descriptor %q (use @yearly, @annually, @monthly, @weekly, @daily, @midnight or @hourly)", text)
		}
		text = d
	}
	parts := strings.Fields(text)
	if len(parts) != 5 {
		return nil, fmt.Errorf("expected 5 fields (minute hour day-of-month month day-of-week), got %d", len(parts))
	}
	s := &Schedule{expr: strings.TrimSpace(expr), loc: loc}
	var err error
	if s.minute, err = minuteField.parse(parts[0]); err != nil {
		return nil, err
	}
	if s.hour, err = hourField.parse(parts[1]); err != nil {
		return nil, err
	}
	if s.dom, err = domField.parse(parts[2]); err != nil {
		return nil, err
	}
	if s.month, err = monthField.parse(parts[3]); err != nil {
		return nil, err
	}
	if s.dw, err = dowField.parse(parts[4]); err != nil {
		return nil, err
	}
	if s.dw.has(7) {
		s.dw |= 1 << 0
	}
	s.domRestricted = !strings.HasPrefix(parts[2], "*")
	s.dowRestricted = !strings.HasPrefix(parts[4], "*")

	// The check is independent of the current date: from any start, eight
	// years contain every day of month in every month that has it.
	ref := time.Date(2024, time.January, 1, 0, 0, 0, 0, loc)
	if _, ok := s.Next(ref); !ok {
		return nil, ErrNeverMatches
	}
	return s, nil
}

// String returns the expression as given.
func (s *Schedule) String() string { return s.expr }

// Location returns the time zone the schedule is evaluated in.
func (s *Schedule) Location() *time.Location { return s.loc }

func (f field) parse(text string) (bits, error) {
	var out bits
	for _, part := range strings.Split(text, ",") {
		b, err := f.parsePart(part)
		if err != nil {
			return 0, fmt.Errorf("%s field: %w", f.name, err)
		}
		out |= b
	}
	return out, nil
}

func (f field) parsePart(part string) (bits, error) {
	if part == "" {
		return 0, errors.New("empty list entry")
	}
	rangeText, stepText, hasStep := strings.Cut(part, "/")
	step := 1
	if hasStep {
		n, err := strconv.Atoi(stepText)
		if err != nil || n < 1 {
			return 0, fmt.Errorf("step %q must be a positive integer", stepText)
		}
		step = n
	}
	lo, hi := f.min, f.max
	if f.name == dowField.name && rangeText == "*" {
		hi = 6 // * already covers Sunday as 0
	}
	switch {
	case rangeText == "*":
	case strings.Contains(rangeText, "-"):
		a, b, _ := strings.Cut(rangeText, "-")
		var err error
		if lo, err = f.value(a); err != nil {
			return 0, err
		}
		if hi, err = f.value(b); err != nil {
			return 0, err
		}
		if lo > hi {
			return 0, fmt.Errorf("range %q runs backwards", rangeText)
		}
	default:
		v, err := f.value(rangeText)
		if err != nil {
			return 0, err
		}
		lo, hi = v, v
		if hasStep {
			hi = f.max
		}
	}
	var b bits
	for v := lo; v <= hi; v += step {
		b |= 1 << uint(v)
	}
	return b, nil
}

func (f field) value(text string) (int, error) {
	if f.names != nil {
		if v, ok := f.names[strings.ToLower(text)]; ok {
			return v, nil
		}
	}
	v, err := strconv.Atoi(text)
	if err != nil {
		if f.names != nil {
			return 0, fmt.Errorf("%q is not a number or a three-letter name", text)
		}
		return 0, fmt.Errorf("%q is not a number", text)
	}
	if v < f.min || v > f.max {
		return 0, fmt.Errorf("%d is out of range %d-%d", v, f.min, f.max)
	}
	return v, nil
}

// dayMatches applies the Vixie rule for the two day fields.
func (s *Schedule) dayMatches(w time.Time) bool {
	dom := s.dom.has(w.Day())
	dow := s.dw.has(int(w.Weekday()))
	if s.domRestricted && s.dowRestricted {
		return dom || dow
	}
	return dom && dow
}

// Next returns the first time strictly after after that matches the
// schedule, and false when there is none within SearchYears.
func (s *Schedule) Next(after time.Time) (time.Time, bool) {
	t := after.Truncate(time.Minute).Add(time.Minute)
	limit := after.AddDate(SearchYears, 0, 0)
	for t.Before(limit) {
		w := t.In(s.loc)
		if !s.month.has(int(w.Month())) || !s.dayMatches(w) || !s.hour.has(w.Hour()) {
			t = t.Add(time.Duration(60-w.Minute()) * time.Minute)
			continue
		}
		if !s.minute.has(w.Minute()) {
			next := -1
			for m := w.Minute() + 1; m < 60; m++ {
				if s.minute.has(m) {
					next = m
					break
				}
			}
			if next < 0 {
				next = 60
			}
			t = t.Add(time.Duration(next-w.Minute()) * time.Minute)
			continue
		}
		if s.repeated(t, w) {
			t = t.Add(time.Minute)
			continue
		}
		return t, true
	}
	return time.Time{}, false
}

// repeated reports whether the wall clock w of t was already shown by an
// earlier instant, as happens when clocks go back.
func (s *Schedule) repeated(t, w time.Time) bool {
	for _, d := range []time.Duration{30 * time.Minute, time.Hour, 2 * time.Hour} {
		p := t.Add(-d).In(s.loc)
		if p.Year() == w.Year() && p.YearDay() == w.YearDay() && p.Hour() == w.Hour() && p.Minute() == w.Minute() {
			return true
		}
	}
	return false
}
