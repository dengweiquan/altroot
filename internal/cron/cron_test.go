package cron

import (
	"testing"
	"time"
)

func TestParseErrors(t *testing.T) {
	bad := []string{
		"",             // empty
		"* * * *",      // 4 fields
		"* * * * * *",  // 6 fields
		"@daily",       // nickname
		"@hourly",      // nickname
		"60 * * * *",   // minute out of range
		"* 24 * * *",   // hour out of range
		"* * 0 * *",    // day-of-month 0
		"* * 32 * *",   // day-of-month 32
		"* * * 13 *",   // month 13
		"* * * * 8",    // weekday 8
		"*/0 * * * *",  // zero step
		"*/x * * * *",  // non-numeric step
		"5-2 * * * *",  // reversed range
		"foo * * * *",  // unknown token
		"* * * * xyz",  // unknown weekday name
		"1,,2 * * * *", // empty list item
		"1- * * * *",   // dangling range
	}
	for _, expr := range bad {
		if _, err := Parse(expr); err == nil {
			t.Errorf("Parse(%q) should fail", expr)
		}
	}
}

func TestParseValid(t *testing.T) {
	good := []string{
		"* * * * *",
		"*/15 * * * *",
		"0 2 * * 1-5",
		"0 9 * * MON-FRI",
		"0 0 1 JAN *",
		"30 2 29 2 *",
		"0 0 * * 7", // 7 = Sunday
		"0 0 * * 0,7",
		"0 0-23/2 * * *",
	}
	for _, expr := range good {
		if _, err := Parse(expr); err != nil {
			t.Errorf("Parse(%q) should pass: %v", expr, err)
		}
	}
}

func mustParse(t *testing.T, expr string) *Schedule {
	t.Helper()
	s, err := Parse(expr)
	if err != nil {
		t.Fatalf("Parse(%q): %v", expr, err)
	}
	return s
}

func TestNextBasic(t *testing.T) {
	utc := time.UTC
	mk := func(y int, mo time.Month, d, h, mi int) time.Time {
		return time.Date(y, mo, d, h, mi, 0, 0, utc)
	}
	cases := []struct {
		expr  string
		after time.Time
		want  time.Time
	}{
		// Same day, later: 02:00 after 01:00.
		{"0 2 * * *", mk(2026, 10, 24, 1, 0), mk(2026, 10, 24, 2, 0)},
		// Strictly after: exactly on the occurrence skips to next day.
		{"0 2 * * *", mk(2026, 10, 24, 2, 0), mk(2026, 10, 25, 2, 0)},
		// Every 15 minutes.
		{"*/15 * * * *", mk(2026, 10, 24, 10, 7), mk(2026, 10, 24, 10, 15)},
		// Weekday list: 2026-10-24 is a Saturday; next Monday.
		{"0 9 * * 1-5", mk(2026, 10, 24, 10, 0), mk(2026, 10, 26, 9, 0)},
		// DOM/DOW OR: 15th vs Monday — 2026-10-26 (Monday) comes first.
		{"0 0 15 * 1", mk(2026, 10, 24, 0, 0), mk(2026, 10, 26, 0, 0)},
		// DOM only: next 1st.
		{"0 0 1 * *", mk(2026, 10, 24, 0, 0), mk(2026, 11, 1, 0, 0)},
		// Weekday 7 == Sunday.
		{"0 0 * * 7", mk(2026, 10, 24, 0, 0), mk(2026, 10, 25, 0, 0)},
		// Month name: next January 1st.
		{"0 0 1 JAN *", mk(2026, 10, 24, 0, 0), mk(2027, 1, 1, 0, 0)},
	}
	for _, c := range cases {
		got := mustParse(t, c.expr).Next(c.after, utc)
		if !got.Equal(c.want) {
			t.Errorf("Next(%q, %v) = %v, want %v", c.expr, c.after, got, c.want)
		}
	}
}

func TestMatches(t *testing.T) {
	s := mustParse(t, "30 2 * * 1-5")
	utc := time.UTC
	// 2026-10-26 is a Monday.
	if !s.Matches(time.Date(2026, 10, 26, 2, 30, 0, 0, utc)) {
		t.Errorf("Monday 02:30 should match")
	}
	// 2026-10-24 is a Saturday.
	if s.Matches(time.Date(2026, 10, 24, 2, 30, 0, 0, utc)) {
		t.Errorf("Saturday 02:30 should not match a Mon-Fri schedule")
	}
	if s.Matches(time.Date(2026, 10, 26, 2, 31, 0, 0, utc)) {
		t.Errorf("02:31 should not match a :30 schedule")
	}
}

func TestNextImpossible(t *testing.T) {
	s := mustParse(t, "30 2 31 2 *") // February 31 never happens
	if got := s.Next(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.UTC); !got.IsZero() {
		t.Errorf("February 31 should have no next run, got %v", got)
	}
}

func TestNextTimezone(t *testing.T) {
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatalf("LoadLocation Asia/Shanghai: %v", err)
	}
	// 09:00 Shanghai = 01:00 UTC. After 2026-10-24 00:30 UTC
	// (08:30 Shanghai), the next 09:00 Shanghai is 2026-10-24
	// 01:00 UTC — the same UTC day, not the next one.
	s := mustParse(t, "0 9 * * *")
	after := time.Date(2026, 10, 24, 0, 30, 0, 0, time.UTC)
	want := time.Date(2026, 10, 24, 1, 0, 0, 0, time.UTC)
	if got := s.Next(after, shanghai); !got.Equal(want) {
		t.Errorf("Next in Asia/Shanghai = %v, want %v", got, want)
	}
}

func TestNextDST(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("LoadLocation America/New_York: %v", err)
	}
	// Spring forward 2026-03-08: 02:30 does not exist, so
	// after 00:00 on the gap day the next 02:30 is the
	// following day (not the gap day itself).
	s := mustParse(t, "30 2 * * *")
	after := time.Date(2026, 3, 8, 0, 0, 0, 0, ny)
	want := time.Date(2026, 3, 9, 2, 30, 0, 0, ny)
	if got := s.Next(after, ny); !got.Equal(want) {
		t.Errorf("spring-forward Next = %v, want %v", got, want)
	}
	// Fall back 2026-11-01: 01:30 occurs twice; the first
	// occurrence (EDT) wins.
	s = mustParse(t, "30 1 * * *")
	after = time.Date(2026, 11, 1, 0, 0, 0, 0, ny)
	got := s.Next(after, ny)
	want = time.Date(2026, 11, 1, 1, 30, 0, 0, ny)
	if !got.Equal(want) {
		t.Errorf("fall-back Next = %v, want %v", got, want)
	}
	if _, off := got.Zone(); off != -4*3600 {
		t.Errorf("fall-back Next should be EDT (-4h), got offset %d", off)
	}
}
