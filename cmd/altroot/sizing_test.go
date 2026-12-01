package main

import (
	"strings"
	"testing"
)

func mkLV(name, fstype string, srcSize, used uint64) lvClone {
	return lvClone{name: name, fstype: fstype, srcSize: srcSize, used: used}
}

func sizeOf(t *testing.T, lvs []lvClone, sizes []uint64, name string) uint64 {
	t.Helper()
	for i := range lvs {
		if lvs[i].name == name {
			return sizes[i]
		}
	}
	t.Fatalf("LV %s not found", name)
	return 0
}

// Bigger target: every LV keeps its source size exactly (never
// scaled up); swap keeps its size too.
func TestPlanLVSizesOneToOne(t *testing.T) {
	lvs := []lvClone{
		mkLV("root", "ext4", 30*giB, 5*giB),
		mkLV("home", "xfs", 400*giB, 50*giB),
		mkLV("swap_1", "swap", 2*giB, 0),
	}
	sizes, err := planLVSizes(lvs, 600*giB, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := sizeOf(t, lvs, sizes, "root"); got != 30*giB {
		t.Errorf("root = %d, want %d (1:1)", got, 30*giB)
	}
	if got := sizeOf(t, lvs, sizes, "home"); got != 400*giB {
		t.Errorf("home = %d, want %d (1:1)", got, 400*giB)
	}
	if got := sizeOf(t, lvs, sizes, "swap_1"); got != 2*giB {
		t.Errorf("swap = %d, want %d", got, 2*giB)
	}
}

// Smaller target: data LVs shrink proportionally, respecting the
// used*1.2 floor, and the total fits the data space.
func TestPlanLVSizesShrink(t *testing.T) {
	lvs := []lvClone{
		mkLV("root", "ext4", 30*giB, 5*giB),
		mkLV("home", "xfs", 400*giB, 50*giB),
		mkLV("swap_1", "swap", 2*giB, 0),
	}
	vg := uint64(100 * giB)
	sizes, err := planLVSizes(lvs, vg, nil)
	if err != nil {
		t.Fatal(err)
	}
	root := sizeOf(t, lvs, sizes, "root")
	home := sizeOf(t, lvs, sizes, "home")
	if root >= 30*giB || home >= 400*giB {
		t.Errorf("expected shrink, got root=%d home=%d", root, home)
	}
	if root < lvDataFloor(5*giB) || home < lvDataFloor(50*giB) {
		t.Errorf("below floor: root=%d home=%d", root, home)
	}
	if total := root + home + 2*giB; total > vg {
		t.Errorf("total %d exceeds VG space %d", total, vg)
	}
	if got := sizeOf(t, lvs, sizes, "swap_1"); got != 2*giB {
		t.Errorf("swap = %d, want %d (swap never shrinks by default)", got, 2*giB)
	}
}

// A nearly-full small LV must not be shrunk below its floor even
// when its proportional share is smaller.
func TestPlanLVSizesFloorBinds(t *testing.T) {
	lvs := []lvClone{
		mkLV("root", "ext4", 10*giB, 9*giB), // floor = 10.8G > share
		mkLV("home", "xfs", 400*giB, 50*giB),
		mkLV("swap_1", "swap", 2*giB, 0),
	}
	sizes, err := planLVSizes(lvs, 100*giB, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := sizeOf(t, lvs, sizes, "root"); got != lvDataFloor(9*giB) {
		t.Errorf("root = %d, want floor %d", got, lvDataFloor(9*giB))
	}
}

// Overrides: growing one LV into the surplus keeps the others 1:1.
func TestPlanLVSizesOverrideGrow(t *testing.T) {
	lvs := []lvClone{
		mkLV("root", "ext4", 30*giB, 5*giB),
		mkLV("home", "xfs", 400*giB, 50*giB),
		mkLV("swap_1", "swap", 2*giB, 0),
	}
	sizes, err := planLVSizes(lvs, 600*giB, map[string]uint64{"home": 550 * giB})
	if err != nil {
		t.Fatal(err)
	}
	if got := sizeOf(t, lvs, sizes, "home"); got != 550*giB {
		t.Errorf("home = %d, want %d", got, 550*giB)
	}
	if got := sizeOf(t, lvs, sizes, "root"); got != 30*giB {
		t.Errorf("root = %d, want %d (untouched)", got, 30*giB)
	}
}

func TestPlanLVSizesOverrideErrors(t *testing.T) {
	lvs := []lvClone{
		mkLV("root", "ext4", 30*giB, 5*giB), // floor 6G
		mkLV("swap_1", "swap", 2*giB, 0),
	}
	if _, err := planLVSizes(lvs, 600*giB, map[string]uint64{"root": 5 * giB}); err == nil {
		t.Error("override below floor: expected error")
	}
	if _, err := planLVSizes(lvs, 600*giB, map[string]uint64{"swap_1": 512 * miB}); err == nil {
		t.Error("swap override below 1G: expected error")
	}
	_, err := planLVSizes(lvs, 600*giB, map[string]uint64{"nope": 10 * giB})
	if err == nil || !strings.Contains(err.Error(), "root") {
		t.Errorf("unknown LV: expected error listing valid names, got %v", err)
	}
}

// When even the floors do not fit, planLVSizes still returns sizes
// whose total exceeds the VG space so the caller can negotiate
// (shrink swap / report) instead of silently truncating data.
func TestPlanLVSizesOverCommitted(t *testing.T) {
	lvs := []lvClone{
		mkLV("root", "ext4", 30*giB, 25*giB), // floor 30G
		mkLV("swap_1", "swap", 2*giB, 0),
	}
	sizes, err := planLVSizes(lvs, 20*giB, nil)
	if err != nil {
		t.Fatal(err)
	}
	var total uint64
	for _, s := range sizes {
		total += s
	}
	if total <= 20*giB {
		t.Errorf("total %d should exceed the 20G VG space (floors bind)", total)
	}
}

func TestParseLVSize(t *testing.T) {
	cases := map[string]uint64{
		"100G":   100 * giB,
		"51200M": 51200 * miB,
		"2T":     2 << 40,
		"1.5T":   3 << 39,
		"10":     10 * giB, // bare number = GiB
		"100GB":  100 * giB,
		"1024B":  1024,
		" 50g ":  50 * giB,
	}
	for in, want := range cases {
		got, err := parseLVSize(in)
		if err != nil {
			t.Errorf("parseLVSize(%q): %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("parseLVSize(%q) = %d, want %d", in, got, want)
		}
	}
	for _, bad := range []string{"", "abc", "0", "-5G", "G"} {
		if _, err := parseLVSize(bad); err == nil {
			t.Errorf("parseLVSize(%q): expected error", bad)
		}
	}
}

func TestParseLVSizeFlags(t *testing.T) {
	m, err := parseLVSizeFlags([]string{"home=100G", "root=30G"})
	if err != nil {
		t.Fatal(err)
	}
	if m["home"] != 100*giB || m["root"] != 30*giB {
		t.Errorf("flags parsed wrong: %v", m)
	}
	if _, err := parseLVSizeFlags([]string{"home100G"}); err == nil {
		t.Error("missing '=': expected error")
	}
	if _, err := parseLVSizeFlags(nil); err != nil {
		t.Errorf("nil flags: %v", err)
	}
}
