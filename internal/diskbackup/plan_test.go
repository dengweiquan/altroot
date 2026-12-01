package diskbackup

import "testing"

// planTestSrc mirrors cmd/altroot's partBackupSrc fixture in the
// engine's Source shape: a partition layout with a live swapfile.
func planTestSrc() Source {
	return Source{
		Parts: true, Disk: "/dev/vda", BootInRoot: true,
		SwapfilePath: "/swapfile", SwapfileSize: 1 << 30,
		LVs: []LV{
			{Name: "p2", LVPath: "/dev/vda2", FSType: "ext4", Mount: "/", SrcSize: 20 << 30, Used: 6 << 30, OldUUID: "aaaa"},
			{Name: "p3", LVPath: "/dev/vda3", FSType: "swap", SrcSize: 2 << 30, OldUUID: "cccc"},
			{Name: "p4", LVPath: "/dev/vda4", FSType: "xfs", Mount: "/home", SrcSize: 30 << 30, Used: 3 << 30, OldUUID: "bbbb"},
			{Name: "p5", LVPath: "/dev/vda5", FSType: "ext4", Mount: "", SrcSize: 5 << 30}, // unmounted: recorded only
		},
	}
}

// The backup plan for a partition layout: every unit is recorded,
// swap and unmounted units carry no payload, /boot gets no payload
// of its own while it lives inside root, and the unit holding the
// live swapfile excludes it from its archive.
func TestPlanBackupUnitsPartitions(t *testing.T) {
	items, infos := PlanUnits(planTestSrc())
	if len(infos) != 4 {
		t.Fatalf("infos = %d, want 4 (all units recorded)", len(infos))
	}
	if infos[1].Name != "p3" || !infos[1].Swap {
		t.Errorf("swap unit not recorded as swap: %+v", infos[1])
	}
	byPayload := map[string]Unit{}
	for _, it := range items {
		byPayload[it.Payload] = it
	}
	if len(items) != 2 {
		t.Fatalf("items = %v, want the two mounted data units only", items)
	}
	root, ok := byPayload["lv-p2.tar.gz"]
	if !ok || root.Dir != "/" || root.Kind != "lv" || root.LV != "p2" {
		t.Errorf("root item wrong: %+v", root)
	}
	if root.Exclude != "./swapfile" {
		t.Errorf("root item exclude = %q, want ./swapfile", root.Exclude)
	}
	home, ok := byPayload["lv-p4.tar.gz"]
	if !ok || home.Exclude != "" {
		t.Errorf("home item wrong: %+v", home)
	}
	if _, ok := byPayload["boot.tar.gz"]; ok {
		t.Error("bootInRoot layout must not produce a boot payload")
	}
}

// With a separate /boot partition the boot payload returns, and an
// LVM-shaped source (no parts flag, no swapfile) keeps the exact
// historical item set.
func TestPlanBackupUnitsBootAndLVM(t *testing.T) {
	src := planTestSrc()
	src.BootInRoot = false
	src.SwapfilePath = ""
	items, _ := PlanUnits(src)
	var boot *Unit
	for i := range items {
		if items[i].Kind == "boot" {
			boot = &items[i]
		}
		if items[i].Exclude != "" {
			t.Errorf("no swapfile recorded, but item %s has exclude %q", items[i].Payload, items[i].Exclude)
		}
	}
	if boot == nil || boot.Payload != "boot.tar.gz" || boot.Dir != "/boot" {
		t.Errorf("separate /boot must produce the boot payload, items: %v", items)
	}

	lvm := Source{VG: "vg0", LVs: []LV{
		{Name: "root", FSType: "ext4", Mount: "/", Used: 6 << 30},
		{Name: "swap_1", FSType: "swap"},
	}}
	items, infos := PlanUnits(lvm)
	if len(infos) != 2 || len(items) != 2 { // root payload + boot payload
		t.Fatalf("LVM plan changed: infos=%v items=%v", infos, items)
	}
	if items[0].Payload != "lv-root.tar.gz" || items[1].Payload != "boot.tar.gz" {
		t.Errorf("LVM items changed: %v", items)
	}
}
