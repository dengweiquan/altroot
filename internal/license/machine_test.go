package license

import (
	"os"
	"path/filepath"
	"testing"
)

// fakeSys builds a fabricated sysfs tree: a UUID, a board serial,
// two NICs (lo + eth0), and a disk (sda, serial WD-TEST123) with
// partitions (sda2, sda3) plus a dm device (dm-0) whose slave is
// sda3. The disk's serial is reachable through the disk entry
// itself; partitions and the dm device converge on it.
func fakeSys(t *testing.T) (sysRoot string) {
	t.Helper()
	base := t.TempDir()
	sysRoot = filepath.Join(base, "sys")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(sysRoot, "class", "dmi", "id"), 0o755))
	must(os.WriteFile(filepath.Join(sysRoot, "class", "dmi", "id", "product_uuid"), []byte("12345678-1234-1234-1234-123456789abc\n"), 0o644))
	must(os.WriteFile(filepath.Join(sysRoot, "class", "dmi", "id", "board_serial"), []byte("BOARD-9\n"), 0o644))
	must(os.MkdirAll(filepath.Join(sysRoot, "class", "net", "lo"), 0o755))
	must(os.WriteFile(filepath.Join(sysRoot, "class", "net", "lo", "address"), []byte("00:00:00:00:00:00\n"), 0o644))
	must(os.MkdirAll(filepath.Join(sysRoot, "class", "net", "eth0"), 0o755))
	must(os.WriteFile(filepath.Join(sysRoot, "class", "net", "eth0", "address"), []byte("52:54:00:12:34:56\n"), 0o644))
	diskDir := filepath.Join(sysRoot, "devices", "pci", "block", "sda")
	must(os.MkdirAll(filepath.Join(diskDir, "device"), 0o755))
	must(os.WriteFile(filepath.Join(diskDir, "device", "serial"), []byte("WD-TEST123\n"), 0o644))
	must(os.MkdirAll(filepath.Join(diskDir, "sda2"), 0o755))
	must(os.MkdirAll(filepath.Join(diskDir, "sda3"), 0o755))
	must(os.MkdirAll(filepath.Join(sysRoot, "devices", "virtual", "block", "dm-0", "slaves", "sda3"), 0o755))
	must(os.MkdirAll(filepath.Join(sysRoot, "class", "block"), 0o755))
	must(os.Symlink("../../devices/pci/block/sda", filepath.Join(sysRoot, "class", "block", "sda")))
	must(os.Symlink("../../devices/pci/block/sda/sda2", filepath.Join(sysRoot, "class", "block", "sda2")))
	must(os.Symlink("../../devices/pci/block/sda/sda3", filepath.Join(sysRoot, "class", "block", "sda3")))
	must(os.Symlink("../../devices/virtual/block/dm-0", filepath.Join(sysRoot, "class", "block", "dm-0")))
	return sysRoot
}

func TestCollectAnchors(t *testing.T) {
	a := CollectAnchors(fakeSys(t))
	if a.UUID != "12345678-1234-1234-1234-123456789abc" {
		t.Errorf("UUID = %q", a.UUID)
	}
	if a.Board != "BOARD-9" {
		t.Errorf("Board = %q", a.Board)
	}
	if len(a.Disks) != 1 || a.Disks[0] != "WD-TEST123" {
		t.Errorf("Disks = %q, want [WD-TEST123] (disk, partitions, and dm slave converge)", a.Disks)
	}
	if len(a.MACs) != 1 || a.MACs[0] != "52:54:00:12:34:56" {
		t.Errorf("MACs = %q, want [52:54:00:12:34:56] (lo skipped)", a.MACs)
	}
	if a.Count() != 4 {
		t.Errorf("Count = %d, want 4", a.Count())
	}
}

func TestDMIPlaceholdersSkipped(t *testing.T) {
	sysRoot := fakeSys(t)
	if err := os.WriteFile(filepath.Join(sysRoot, "class", "dmi", "id", "product_uuid"), []byte("FFFFFFFF-FFFF-FFFF-FFFF-FFFFFFFFFFFF\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sysRoot, "class", "dmi", "id", "board_serial"), []byte("None\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := CollectAnchors(sysRoot)
	if a.UUID != "" {
		t.Errorf("placeholder UUID not skipped: %q", a.UUID)
	}
	if a.Board != "" {
		t.Errorf("placeholder board serial not skipped: %q", a.Board)
	}
	if a.Count() != 2 {
		t.Errorf("Count = %d, want 2 (disk + MAC remain)", a.Count())
	}
}

func TestCollectAnchorsEmpty(t *testing.T) {
	a := CollectAnchors(t.TempDir())
	if a.Count() != 0 {
		t.Errorf("empty tree Count = %d, want 0", a.Count())
	}
}

// useFakeAnchors redirects HostID and bindingAt to a fabricated
// tree for the duration of the test.
func useFakeAnchors(t *testing.T, sysRoot string) {
	t.Helper()
	old := collectAnchorsFunc
	collectAnchorsFunc = func(string) Anchors { return CollectAnchors(sysRoot) }
	t.Cleanup(func() { collectAnchorsFunc = old })
}

func TestHostIDDeterministic(t *testing.T) {
	sysRoot := fakeSys(t)
	useFakeAnchors(t, sysRoot)
	id1, err := HostID()
	if err != nil {
		t.Fatal(err)
	}
	id2, err := HostID()
	if err != nil || id1 != id2 {
		t.Fatalf("HostID not deterministic: %q vs %q, err %v", id1, id2, err)
	}
	if len(id1) != 64 {
		t.Errorf("HostID len = %d, want 64 hex", len(id1))
	}
	// A changed anchor changes the id.
	if err := os.WriteFile(filepath.Join(sysRoot, "class", "net", "eth0", "address"), []byte("52:54:00:aa:bb:cc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	id3, err := HostID()
	if err != nil || id3 == id1 {
		t.Errorf("MAC change did not change HostID: %q, err %v", id3, err)
	}
}

func TestHostIDEmpty(t *testing.T) {
	useFakeAnchors(t, t.TempDir())
	if _, err := HostID(); err != ErrNoAnchor {
		t.Errorf("empty anchors: err = %v, want ErrNoAnchor", err)
	}
}

func TestMatchAnchorsUUID(t *testing.T) {
	live := CollectAnchors(fakeSys(t))
	lic := Anchors{UUID: "12345678-1234-1234-1234-123456789abc"}
	b := MatchAnchors(lic, live)
	if !b.Bound || !b.Match || !b.UUIDMatch {
		t.Fatalf("UUID match: %+v, want Bound+Match+UUIDMatch", b)
	}
	if b.Degraded() {
		t.Errorf("UUID match must not be degraded")
	}
	if b.MatchedCount != 1 {
		t.Errorf("MatchedCount = %d, want 1", b.MatchedCount)
	}
}

func TestMatchAnchorsTwoRule(t *testing.T) {
	live := CollectAnchors(fakeSys(t))
	// UUID changed (mainboard replaced) but board + disk still
	// match: the two-anchor rule keeps the authorization.
	lic := Anchors{UUID: "deadbeef-dead-dead-dead-deaddeaddead", Board: "BOARD-9", Disks: []string{"WD-TEST123"}}
	b := MatchAnchors(lic, live)
	if !b.Bound || !b.Match || b.UUIDMatch {
		t.Fatalf("two-anchor match: %+v, want Bound+Match without UUIDMatch", b)
	}
	if !b.Degraded() {
		t.Errorf("two-anchor match must be degraded (rebind at renewal)")
	}
	if b.MatchedCount != 2 {
		t.Errorf("MatchedCount = %d, want 2", b.MatchedCount)
	}
}

func TestMatchAnchorsOneOnly(t *testing.T) {
	live := CollectAnchors(fakeSys(t))
	// Only one anchor still matches and the UUID differs: not
	// enough, this is a different machine (or a full rebuild).
	// The single-anchor exception below does not apply: this
	// license names two anchors, not one.
	lic := Anchors{UUID: "deadbeef-dead-dead-dead-deaddeaddead", MACs: []string{"52:54:00:12:34:56"}}
	b := MatchAnchors(lic, live)
	if b.Match {
		t.Fatalf("one-anchor match: %+v, want no Match", b)
	}
}

func TestMatchAnchorsSingleAnchor(t *testing.T) {
	live := CollectAnchors(fakeSys(t))
	// A license naming exactly one anchor (a host without a
	// UUID) matches when that anchor matches, and is never
	// degraded: there is no UUID to rebind to.
	for _, lic := range []Anchors{
		{MACs: []string{"52:54:00:12:34:56"}},
		{Board: "BOARD-9"},
	} {
		b := MatchAnchors(lic, live)
		if !b.Bound || !b.Match || b.Degraded() {
			t.Fatalf("single-anchor match %+v: %+v, want Bound+Match, not degraded", lic, b)
		}
		if b.MatchedCount != 1 {
			t.Errorf("single-anchor match %+v: MatchedCount = %d, want 1", lic, b.MatchedCount)
		}
	}
	// The same single anchor not matching is still a mismatch.
	b := MatchAnchors(Anchors{MACs: []string{"aa:bb:cc:dd:ee:ff"}}, live)
	if b.Match {
		t.Fatalf("single-anchor mismatch: %+v, want no Match", b)
	}
}

func TestMatchAnchorsNoUUIDMultiAnchorNotDegraded(t *testing.T) {
	live := CollectAnchors(fakeSys(t))
	// A multi-anchor license naming no UUID matches on two
	// anchors but is not degraded: degradation means a named
	// UUID failed to match, and there is none here.
	lic := Anchors{Board: "BOARD-9", Disks: []string{"WD-TEST123"}}
	b := MatchAnchors(lic, live)
	if !b.Bound || !b.Match || b.Degraded() {
		t.Fatalf("no-UUID two-anchor match: %+v, want Bound+Match, not degraded", b)
	}
}

func TestMatchAnchorsNone(t *testing.T) {
	live := CollectAnchors(fakeSys(t))
	lic := Anchors{UUID: "other-uuid", Board: "OTHER-BOARD", Disks: []string{"OTHER-DISK"}, MACs: []string{"aa:bb:cc:dd:ee:ff"}}
	b := MatchAnchors(lic, live)
	if b.Match || b.NoLiveAnchors {
		t.Fatalf("no match: %+v, want no Match, live anchors present", b)
	}
}

func TestMatchAnchorsNoLive(t *testing.T) {
	lic := Anchors{UUID: "12345678-1234-1234-1234-123456789abc"}
	b := MatchAnchors(lic, CollectAnchors(t.TempDir()))
	if b.Match || !b.NoLiveAnchors {
		t.Fatalf("no live anchors: %+v, want no Match + NoLiveAnchors", b)
	}
}

func TestMatchAnchorsCaseInsensitive(t *testing.T) {
	live := CollectAnchors(fakeSys(t))
	lic := Anchors{UUID: "12345678-1234-1234-1234-123456789ABC", MACs: []string{"52:54:00:12:34:56"}}
	b := MatchAnchors(lic, live)
	if !b.Match || !b.UUIDMatch {
		t.Fatalf("case-insensitive match: %+v, want Match+UUIDMatch", b)
	}
}

func TestMatchAnchorsDedup(t *testing.T) {
	live := CollectAnchors(fakeSys(t))
	// The same disk listed twice must count once: two copies of
	// one anchor are not two anchors.
	lic := Anchors{UUID: "deadbeef-dead-dead-dead-deaddeaddead", Disks: []string{"WD-TEST123", "WD-TEST123"}}
	b := MatchAnchors(lic, live)
	if b.Match {
		t.Fatalf("duplicated anchor: %+v, want no Match (counted once)", b)
	}
	if b.MatchedCount != 1 {
		t.Errorf("MatchedCount = %d, want 1", b.MatchedCount)
	}
}

func TestMatchAnchorsUnbound(t *testing.T) {
	b := MatchAnchors(Anchors{}, CollectAnchors(fakeSys(t)))
	if b.Bound || b.Match {
		t.Fatalf("unbound: %+v, want neither Bound nor Match", b)
	}
}
