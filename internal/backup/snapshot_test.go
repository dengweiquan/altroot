package backup

import (
	"testing"
	"time"
)

func TestSnapshotIDAndValidity(t *testing.T) {
	ts := time.Date(2026, 10, 23, 3, 4, 5, 0, time.FixedZone("X", 8*3600))
	id := SnapshotID(ts)
	if id != "20261022T190405Z" {
		t.Fatalf("SnapshotID = %q, want UTC conversion 20261022T190405Z", id)
	}
	for _, ok := range []string{"20261022T190405Z", "20261022T190405Z-2", "20261022T190405Z-13"} {
		if !ValidSnapshotID(ok) {
			t.Errorf("ValidSnapshotID(%q) = false, want true", ok)
		}
	}
	for _, bad := range []string{"", "2026-10-22", "20261022T190405", "../etc", "20261022T190405Z/x", "20261022T190405Z-", "2026102T190405Z"} {
		if ValidSnapshotID(bad) {
			t.Errorf("ValidSnapshotID(%q) = true, want false", bad)
		}
	}
	if got := LegacySnapshotID("2026-10-23T11:22:33Z"); got != "20261023T112233Z" {
		t.Errorf("LegacySnapshotID = %q", got)
	}
	if got := LegacySnapshotID("not-a-time"); got != "" {
		t.Errorf("LegacySnapshotID(bad) = %q, want \"\"", got)
	}
	pt, err := SnapshotTime("20261023T112233Z-2")
	if err != nil || pt.Hour() != 11 || pt.Minute() != 22 {
		t.Errorf("SnapshotTime = %v, %v", pt, err)
	}
}

func TestSelectPrune(t *testing.T) {
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	mk := func(day int, id string) SnapshotRef {
		return SnapshotRef{ID: id, CreatedAt: time.Date(2026, 10, day, 0, 0, 0, 0, time.UTC)}
	}
	refs := []SnapshotRef{mk(1, "a"), mk(5, "b"), mk(20, "c"), mk(23, "d")}
	// No policy: nothing pruned.
	if got := SelectPrune(refs, "d", 0, 0, now); len(got) != 0 {
		t.Errorf("no policy pruned %v", got)
	}
	// Count only: keep newest 2 -> a, b go.
	if got := SelectPrune(refs, "d", 2, 0, now); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("count policy = %v", got)
	}
	// Days only: keep 7 days -> a (22d), b (18d) go.
	if got := SelectPrune(refs, "d", 0, 7, now); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("days policy = %v", got)
	}
	// Both: must violate both -> a, b are beyond count(2) AND old; c is
	// within count. Same result here.
	if got := SelectPrune(refs, "d", 2, 7, now); len(got) != 2 {
		t.Errorf("both policy = %v", got)
	}
	// Both, divergent: count says prune b (beyond 3? no)... keep 3 by
	// count prunes only a; days=30 prunes nothing; AND -> nothing.
	if got := SelectPrune(refs, "d", 3, 30, now); len(got) != 0 {
		t.Errorf("both conservative = %v, want none", got)
	}
	// Latest is never pruned even when it violates everything.
	old := []SnapshotRef{mk(1, "only")}
	if got := SelectPrune(old, "only", 0, 1, now); len(got) != 0 {
		t.Errorf("latest pruned: %v", got)
	}
}
