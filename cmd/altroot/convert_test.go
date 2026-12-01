package main

import (
	"reflect"
	"testing"

	"github.com/dengweiquan/altroot/internal/diskbackup"
)

// The engine's Source must convert to diskSrc field for field: the
// clone path runs on the converted value, so a missed field silently
// changes clone behavior. This test pins every field, including the
// clone-target state the converter deliberately leaves zero
// (newUUID/newLVUUID are filled by clone planning, never by
// discovery, so the engine type does not carry them).
func TestDiskSrcFromRoundTrip(t *testing.T) {
	src := diskbackup.Source{
		Disk: "/dev/sda", DiskBytes: 100 << 30, Bios: true,
		EspDev: "/dev/sda1", EspMiB: 512, EspUUID: "esp-uuid",
		BiosBootPart: "/dev/sda1", Mbr: true,
		BootDev: "/dev/sda2", BootMiB: 1024, BootUUID: "boot-uuid",
		BootFSType: "ext4", VG: "vg0", VGUUID: "vg_uuid_raw",
		Parts: true, BootInRoot: true,
		SkippedParts: []string{"/dev/sda9"},
		SwapfilePath: "/swapfile", SwapfileSize: 2 << 30,
		LVs: []diskbackup.LV{
			{Name: "root", LVPath: "/dev/vg0/root", FSType: "ext4",
				Mount: "/", Used: 6 << 30, SrcSize: 20 << 30,
				TgtSize: "8G", OldUUID: "aaaa", OldLVUUID: "lvraw1"},
			{Name: "swap_1", LVPath: "/dev/vg0/swap_1", FSType: "swap",
				SrcSize: 2 << 30, TgtSize: "2G", OldUUID: "cccc"},
		},
	}
	got := diskSrcFrom(src)
	want := diskSrc{
		disk: "/dev/sda", diskBytes: 100 << 30, bios: true,
		espDev: "/dev/sda1", espMiB: 512, espUUID: "esp-uuid",
		biosBootPart: "/dev/sda1", mbr: true,
		bootDev: "/dev/sda2", bootMiB: 1024, bootUUID: "boot-uuid",
		bootFSType: "ext4", vg: "vg0", vgUUID: "vg_uuid_raw",
		parts: true, bootInRoot: true,
		skippedParts: []string{"/dev/sda9"},
		swapfilePath: "/swapfile", swapfileSize: 2 << 30,
		lvs: []lvClone{
			{name: "root", lvPath: "/dev/vg0/root", fstype: "ext4",
				mount: "/", used: 6 << 30, srcSize: 20 << 30,
				tgtSize: "8G", oldUUID: "aaaa", oldLVUUID: "lvraw1"},
			{name: "swap_1", lvPath: "/dev/vg0/swap_1", fstype: "swap",
				srcSize: 2 << 30, tgtSize: "2G", oldUUID: "cccc"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("diskSrcFrom mismatch:\n got %+v\nwant %+v", got, want)
	}
}
