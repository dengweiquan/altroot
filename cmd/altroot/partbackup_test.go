package main

import (
	"testing"

	"github.com/dengweiquan/altroot/internal/backup"
)

func partBackupSrc() diskSrc {
	return diskSrc{
		parts: true, disk: "/dev/vda", bootInRoot: true,
		swapfilePath: "/swapfile", swapfileSize: 1 << 30,
		lvs: []lvClone{
			{name: "p2", lvPath: "/dev/vda2", fstype: "ext4", mount: "/", srcSize: 20 << 30, used: 6 << 30, oldUUID: "aaaa"},
			{name: "p3", lvPath: "/dev/vda3", fstype: "swap", srcSize: 2 << 30, oldUUID: "cccc"},
			{name: "p4", lvPath: "/dev/vda4", fstype: "xfs", mount: "/home", srcSize: 30 << 30, used: 3 << 30, oldUUID: "bbbb"},
			{name: "p5", lvPath: "/dev/vda5", fstype: "ext4", mount: "", srcSize: 5 << 30}, // unmounted: recorded only
		},
	}
}

func partManifestFixture() *backup.Manifest {
	return &backup.Manifest{
		Format: backup.FormatVersion, Name: "plain1", BootMode: "uefi",
		Layout: backup.LayoutPartitions, SourceDisk: "/dev/vda",
		LVs: []backup.LVInfo{
			{Name: "p2", FSType: "ext4", Mount: "/", SizeBytes: 20 << 30, UsedBytes: 6 << 30, UUID: "aaaa"},
			{Name: "p3", FSType: "swap", Swap: true, SizeBytes: 2 << 30, UUID: "cccc"},
			{Name: "p4", FSType: "xfs", Mount: "/home", SizeBytes: 30 << 30, UsedBytes: 3 << 30, UUID: "bbbb"},
		},
	}
}

// The restore plan rebuilds source device paths from the manifest
// and sizes by the clone rules: 1:1 when everything fits, swap
// preserved with proportional shrink (floored) when it does not.
func TestPlanPartRestore(t *testing.T) {
	man := partManifestFixture()
	units, sizes, err := planPartRestore(man, 100<<30, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"/dev/vda2", "/dev/vda3", "/dev/vda4"} {
		if units[i].lvPath != want {
			t.Errorf("units[%d].lvPath = %q, want %q", i, units[i].lvPath, want)
		}
	}
	for i, want := range []uint64{20 << 30, 2 << 30, 30 << 30} {
		if sizes[i] != want {
			t.Errorf("fits: sizes[%d] = %d, want %d (1:1)", i, sizes[i], want)
		}
	}

	// Smaller target: swap keeps its size, data shrinks but stays
	// at or above the used*1.2 floors and within the space.
	_, sizes, err = planPartRestore(man, 30<<30, nil)
	if err != nil {
		t.Fatal(err)
	}
	if sizes[1] != 2<<30 {
		t.Errorf("swap 应保持原大小, got %d", sizes[1])
	}
	var total uint64
	for _, s := range sizes {
		total += s
	}
	if total > 30<<30 {
		t.Errorf("缩小后总和 %d 应不超过可用 30G", total)
	}
	for _, i := range []int{0, 2} {
		if sizes[i] >= man.LVs[i].SizeBytes {
			t.Errorf("目标更小时 %s 应缩小, got %d", man.LVs[i].Name, sizes[i])
		}
		if min := lvDataFloor(man.LVs[i].UsedBytes); sizes[i] < min {
			t.Errorf("%s 大小 %d 低于下限 %d", man.LVs[i].Name, sizes[i], min)
		}
	}

	// Overrides resolve by mountpoint and by "swap", like the clone.
	_, sizes, err = planPartRestore(man, 100<<30, map[string]uint64{"/home": 10 << 30, "swap": 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	if sizes[2] != 10<<30 || sizes[1] != 1<<30 {
		t.Errorf("override 未生效: sizes = %v", sizes)
	}

	// A unit name that is not p<N> corrupts the plan: refuse.
	bad := partManifestFixture()
	bad.LVs[0].Name = "root"
	if _, _, err := planPartRestore(bad, 100<<30, nil); err == nil {
		t.Error("非 p<N> 的单元名应报错")
	}
}
