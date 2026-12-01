// Package cron parses standard five-field cron expressions
// (minute hour day-of-month month day-of-week) and computes the
// next occurrence in a given timezone. It exists for altclient
// policy scheduling and for the altserver console's "next run"
// display; it is deliberately small and dependency-free.
//
// Field syntax: "*", "*/n", "a", "a,b", "a-b", "a-b/n". Month
// and weekday names (jan-dec, sun-sat, case-insensitive) are
// accepted; weekday 7 is Sunday, like 0. Nicknames (@daily,
// @hourly, ...) are rejected: policies store five fields only.
//
// Day matching follows Vixie cron: when both day-of-month and
// day-of-week are restricted, a day matches if either matches;
// when only one is restricted, that one decides; when neither
// is restricted, every day matches.
//
// Next scans minute by minute in the policy's timezone. Across
// a spring-forward gap the missing wall-clock minutes simply
// never match (the job does not run that day); across a
// fall-back repeat the first occurrence wins. Both are the
// standard cron behaviors for those days.
package cron

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Schedule is a parsed five-field cron expression.
type Schedule struct {
	Expr string // the expression as given (for display)

	// Value-indexed sets (index == field value; unused slots
	// stay false): minute 0..59, hour 0..23, dom 1..31,
	// month 1..12, dow 0..6 with 0 = Sunday (7 folded into 0).
	minute [64]bool
	hour   [64]bool
	dom    [64]bool
	month  [64]bool
	dow    [64]bool

	domRestricted bool
	dowRestricted bool
}

var monthNames = map[string]int{
	"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6,
	"jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12,
}

var dowNames = map[string]int{
	"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6,
}

// Parse parses a five-field cron expression. It rejects anything
// else (wrong field count, nicknames, out-of-range values, bad
// steps) with an error naming the offending field.
func Parse(expr string) (*Schedule, error) {
	expr = strings.TrimSpace(expr)
	if strings.HasPrefix(expr, "@") {
		return nil, fmt.Errorf("cron: 不支持昵称 %q，请用标准五段表达式（分 时 日 月 周）", expr)
	}
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return nil, fmt.Errorf("cron: 需要 5 段（分 时 日 月 周），实得 %d 段", len(fields))
	}
	s := &Schedule{Expr: expr}
	var err error
	if s.minute, err = parseField(fields[0], 0, 59, nil, "分"); err != nil {
		return nil, err
	}
	if s.hour, err = parseField(fields[1], 0, 23, nil, "时"); err != nil {
		return nil, err
	}
	if s.dom, err = parseField(fields[2], 1, 31, nil, "日"); err != nil {
		return nil, err
	}
	if s.month, err = parseField(fields[3], 1, 12, monthNames, "月"); err != nil {
		return nil, err
	}
	if s.dow, err = parseField(fields[4], 0, 7, dowNames, "周"); err != nil {
		return nil, err
	}
	// Weekday 7 is Sunday: fold it into slot 0.
	if s.dow[7] {
		s.dow[0] = true
	}
	s.domRestricted = fields[2] != "*"
	s.dowRestricted = fields[4] != "*"
	return s, nil
}

// parseField parses one field into a set indexed by value
// (index == field value; day-of-month's index 0 stays false).
func parseField(field string, min, max int, names map[string]int, label string) ([64]bool, error) {
	// The caller copies the relevant slice into its own array;
	// 64 slots cover every field's range.
	var set [64]bool
	parseValue := func(tok string) (int, error) {
		if v, ok := names[strings.ToLower(tok)]; ok {
			return v, nil
		}
		v, err := strconv.Atoi(tok)
		if err != nil {
			return 0, fmt.Errorf("cron: %s段 %q 无效", label, tok)
		}
		if v < min || v > max {
			return 0, fmt.Errorf("cron: %s段 %d 超出范围 %d-%d", label, v, min, max)
		}
		return v, nil
	}
	for _, part := range strings.Split(field, ",") {
		if part == "" {
			return set, fmt.Errorf("cron: %s段 %q 含空项", label, field)
		}
		step := 1
		base := part
		if i := strings.Index(part, "/"); i >= 0 {
			base = part[:i]
			n, err := strconv.Atoi(part[i+1:])
			if err != nil || n < 1 {
				return set, fmt.Errorf("cron: %s段步长 %q 无效（须为正整数）", label, part)
			}
			step = n
		}
		lo, hi := min, max
		switch {
		case base == "*":
			// full range
		case strings.Contains(base, "-"):
			parts := strings.SplitN(base, "-", 2)
			var err error
			if lo, err = parseValue(parts[0]); err != nil {
				return set, err
			}
			if hi, err = parseValue(parts[1]); err != nil {
				return set, err
			}
			if lo > hi {
				return set, fmt.Errorf("cron: %s段范围 %q 起大于止", label, base)
			}
		default:
			v, err := parseValue(base)
			if err != nil {
				return set, err
			}
			lo, hi = v, v
		}
		for v := lo; v <= hi; v += step {
			set[v] = true
		}
	}
	return set, nil
}

// Matches reports whether t (already in the schedule's
// timezone) satisfies the schedule. Callers convert to the
// policy timezone first; Next does that internally.
func (s *Schedule) Matches(t time.Time) bool { return s.matches(t) }

// matches reports whether t (already in the policy timezone)
// satisfies the schedule.
func (s *Schedule) matches(t time.Time) bool {
	if !s.month[t.Month()] || !s.hour[t.Hour()] || !s.minute[t.Minute()] {
		return false
	}
	domMatch := s.dom[t.Day()]
	dowMatch := s.dow[int(t.Weekday())]
	switch {
	case s.domRestricted && s.dowRestricted:
		return domMatch || dowMatch
	case s.domRestricted:
		return domMatch
	case s.dowRestricted:
		return dowMatch
	default:
		return true
	}
}

// Next returns the first occurrence strictly after `after`,
// in loc (nil means time.Local). It returns the zero time when
// no occurrence exists within five years (e.g. February 31).
// The scan is minute-by-minute, so a schedule denser than one
// per minute is still correct, and DST gaps/repeats behave as
// documented in the package comment.
func (s *Schedule) Next(after time.Time, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.Local
	}
	t := after.In(loc).Truncate(time.Minute).Add(time.Minute)
	const limit = 5 * 366 * 24 * 60 // five years of minutes
	for i := 0; i < limit; i++ {
		if s.matches(t) {
			return t
		}
		t = t.Add(time.Minute)
	}
	return time.Time{}
}
