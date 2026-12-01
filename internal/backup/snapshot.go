package backup

// Set snapshots (phase 3 of the file-backup line): every commit
// of a server-side set — whole-system or file set — keeps an
// immutable, timestamped snapshot of its manifest, and the set
// name itself is the "latest" pointer. Restores may name any
// retained snapshot instead of the latest. This file holds the
// snapshot-ID rules shared by the server and the clients.
//
// A snapshot ID is the commit time in UTC, formatted
// 20060102T150405Z; when two commits land in the same second the
// server appends -2, -3, ... The zero-padded form sorts
// lexicographically in chronological order.

import (
	"regexp"
	"time"
)

// SnapshotID formats t as a snapshot ID (UTC).
func SnapshotID(t time.Time) string {
	return t.UTC().Format("20060102T150405Z")
}

var snapshotIDRe = regexp.MustCompile(`^\d{8}T\d{6}Z(-\d+)?$`)

// ValidSnapshotID reports whether s is a legal snapshot ID. The
// charset deliberately excludes path separators and dots.
func ValidSnapshotID(s string) bool { return snapshotIDRe.MatchString(s) }

// LegacySnapshotID derives the snapshot ID of a set committed
// before snapshots existed (a lone manifest, no snapshot store)
// from its manifest creation time, so pre-snapshot sets present
// as a set with exactly one snapshot. "" when the creation time
// cannot be parsed.
func LegacySnapshotID(createdAt string) string {
	t, err := time.Parse(time.RFC3339, createdAt)
	if err != nil {
		return ""
	}
	return SnapshotID(t)
}

// SnapshotTime parses the timestamp embedded in a snapshot ID
// (the -N collision suffix, when present, is ignored).
func SnapshotTime(id string) (time.Time, error) {
	base := id
	if len(base) > 16 {
		base = base[:16]
	}
	return time.Parse("20060102T150405Z", base)
}

// SnapshotRef is one retained snapshot of a set, in ascending
// (chronological) order within a slice.
type SnapshotRef struct {
	ID        string
	CreatedAt time.Time
}

// SelectPrune applies the retention policy and returns the IDs
// to delete. keepCount > 0 keeps that many newest snapshots;
// keepDays > 0 keeps snapshots created within that many days.
// When both are set a snapshot must violate BOTH limits to be
// deleted (the conservative reading: retention never removes
// more than either single rule would on its own). The latest
// snapshot is never selected, whatever the policy says. A zero
// policy (both unset) deletes nothing.
func SelectPrune(refs []SnapshotRef, latest string, keepCount, keepDays int, now time.Time) []string {
	if keepCount <= 0 && keepDays <= 0 {
		return nil
	}
	var out []string
	for i, r := range refs {
		if r.ID == latest {
			continue
		}
		beyondCount := keepCount > 0 && len(refs)-i > keepCount
		tooOld := keepDays > 0 && r.CreatedAt.Before(now.Add(-time.Duration(keepDays)*24*time.Hour))
		switch {
		case keepCount > 0 && keepDays > 0:
			if beyondCount && tooOld {
				out = append(out, r.ID)
			}
		case keepCount > 0:
			if beyondCount {
				out = append(out, r.ID)
			}
		default:
			if tooOld {
				out = append(out, r.ID)
			}
		}
	}
	return out
}
