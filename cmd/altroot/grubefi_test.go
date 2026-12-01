package main

import (
	"strings"
	"testing"

	"github.com/dengweiquan/altroot/internal/distro"
)

// TestGrubEfiEmbeddedModules guards the .57 cross-mode failure:
// the regenerated grubx64.efi must statically embed a filesystem
// module for every /boot filesystem the tool can create
// (cloneFSTool: ext4/xfs/btrfs) plus fat — grub-mkimage never
// adds filesystem modules on its own, and without one the
// embedded UUID search cannot read /boot at all, stranding the
// machine at a grub prompt whose module files sit on that same
// unreadable /boot.
func TestGrubEfiEmbeddedModules(t *testing.T) {
	have := map[string]bool{}
	for _, m := range grubEfiEmbeddedModules {
		have[m] = true
	}
	for _, want := range []string{
		// filesystems: every /boot type cloneFSTool can make, + ESP
		"fat", "ext2", "xfs", "btrfs",
		// the chain that gets from firmware to grub.cfg
		"boot", "linux", "normal", "configfile",
		"part_gpt", "part_msdos", "search", "search_fs_uuid",
	} {
		if !have[want] {
			t.Errorf("embedded module list is missing %q (list: %s)", want, strings.Join(grubEfiEmbeddedModules, " "))
		}
	}
}

func TestGrubDirForFamily(t *testing.T) {
	if got := grubDirForFamily(distro.RHEL); got != "grub2" {
		t.Errorf("RHEL family grub dir = %q, want grub2", got)
	}
	for _, f := range []distro.Family{distro.Debian, distro.SUSE, distro.Arch, ""} {
		if got := grubDirForFamily(f); got != "grub" {
			t.Errorf("family %q grub dir = %q, want grub", f, got)
		}
	}
}

func TestGrubMkimageCmd(t *testing.T) {
	cmd := grubMkimageCmd("/tmp/altroot-grub-embedded.cfg", "grub2")
	for _, want := range []string{
		"-O x86_64-efi", "-p /grub2", "-c /tmp/altroot-grub-embedded.cfg",
		" xfs ", " btrfs ", " fat ", " ext2 ", " search_fs_uuid",
		"-o /boot/efi/EFI/altroot/grubx64.efi",
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("mkimage command missing %q:\n%s", want, cmd)
		}
	}
	if cmd2 := grubMkimageCmd("/tmp/c.cfg", "grub"); !strings.Contains(cmd2, "-p /grub ") {
		t.Errorf("debian mkimage command should carry -p /grub: %s", cmd2)
	}
}

func TestFirmwareOverlayNeeded(t *testing.T) {
	cases := []struct {
		tgtBios, hostEFI, want bool
	}{
		{true, false, false}, // BIOS target on BIOS host: bind tells the truth
		{false, true, false}, // UEFI target on UEFI host: same
		{false, false, true}, // UEFI target on BIOS host: present a fake efi dir
		{true, true, true},   // BIOS target on UEFI host: hide the efi dir
	}
	for _, c := range cases {
		if got := firmwareOverlayNeeded(c.tgtBios, c.hostEFI); got != c.want {
			t.Errorf("firmwareOverlayNeeded(tgtBios=%v, hostEFI=%v) = %v, want %v",
				c.tgtBios, c.hostEFI, got, c.want)
		}
	}
}
