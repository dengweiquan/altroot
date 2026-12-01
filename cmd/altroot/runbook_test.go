package main

import (
	"fmt"
	"strings"
	"testing"
)

// The cross-mode classification is the predicate every
// completion path uses to choose between the historical
// one-line hint and the runbook: target mode vs the firmware
// mode the running system booted with.
func TestCrossModeKind(t *testing.T) {
	cases := []struct {
		tgtBios, runningEFI bool
		want                int
	}{
		{true, false, crossSame},    // BIOS -> BIOS
		{false, true, crossSame},    // UEFI -> UEFI
		{false, false, crossToUEFI}, // BIOS -> UEFI (the .57 case)
		{true, true, crossToBIOS},   // UEFI -> BIOS
	}
	for _, c := range cases {
		if got := crossModeKind(c.tgtBios, c.runningEFI); got != c.want {
			t.Errorf("crossModeKind(tgtBios=%v, runningEFI=%v) = %d, want %d",
				c.tgtBios, c.runningEFI, got, c.want)
		}
	}
}

func TestLvmRootSpec(t *testing.T) {
	if got, want := lvmRootSpec("vg00", "altroot-root"),
		"root=/dev/mapper/vg00-altroot--root rd.lvm.lv=vg00/altroot-root"; got != want {
		t.Errorf("lvmRootSpec = %q, want %q", got, want)
	}
	// Hyphens in VG/LV names are doubled in /dev/mapper paths
	// but stay single in rd.lvm.lv.
	if got, want := lvmRootSpec("centos-el7-alt", "root"),
		"root=/dev/mapper/centos--el7--alt-root rd.lvm.lv=centos-el7-alt/root"; got != want {
		t.Errorf("lvmRootSpec hyphen = %q, want %q", got, want)
	}
	if got := lvmRootSpec("", "root"); got != "" {
		t.Errorf("lvmRootSpec empty VG = %q, want empty", got)
	}
	if got := lvmRootSpec("vg00", ""); got != "" {
		t.Errorf("lvmRootSpec empty LV = %q, want empty", got)
	}
}

func TestDevRootSpec(t *testing.T) {
	if got, want := devRootSpec("/dev/sdb3"), "root=/dev/sdb3"; got != want {
		t.Errorf("devRootSpec = %q, want %q", got, want)
	}
	if got := devRootSpec(""); !strings.HasPrefix(got, "root=<") {
		t.Errorf("devRootSpec empty = %q, want placeholder", got)
	}
}

func renderRunbook(kind int, target, rootSpec string) string {
	var sb strings.Builder
	for _, l := range runbookFor(kind, target, rootSpec) {
		sb.WriteString(fmt.Sprintf(l.format, l.args...))
		sb.WriteByte('\n')
	}
	return sb.String()
}

// The UEFI runbook must carry the four steps the user asked
// for on 2026-10-23: firmware switch, Boot From File, the
// grub> recovery (configfile + manual three lines with the
// real target values), and altboot -p after the first boot.
func TestRunbookUEFIKeyLines(t *testing.T) {
	spec := lvmRootSpec("vg00", "altroot-root")
	out := renderRunbook(crossToUEFI, "/dev/sdb", spec)
	for _, want := range []string{
		"跨模式启动指引",
		"切换为 UEFI",
		"Boot From File",
		"EFI/altroot/grubx64.efi",
		"EFI/BOOT/BOOTX64.EFI",
		"configfile (hdX,gptN)/grub2/grub.cfg",
		"grub/grub.cfg",
		"set root=(hdX,gptN)",
		"linux /vmlinuz-<version> root=/dev/mapper/vg00-altroot--root rd.lvm.lv=vg00/altroot-root ro",
		"initrd /initramfs-<version>.img",
		"altboot -p /dev/sdb",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("UEFI runbook missing %q:\n%s", want, out)
		}
	}
}

func TestRunbookBIOSKeyLines(t *testing.T) {
	out := renderRunbook(crossToBIOS, "/dev/sdb", "root=/dev/sdb3")
	for _, want := range []string{
		"跨模式启动指引",
		"CSM",
		"/dev/sdb",
		"configfile (hdX,gptN)/grub2/grub.cfg",
		"root=/dev/sdb3",
		"没有 BootOrder",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("BIOS runbook missing %q:\n%s", want, out)
		}
	}
}

func TestRunbookSameModeEmpty(t *testing.T) {
	if lines := runbookFor(crossSame, "/dev/sdb", "root=/dev/sdb3"); lines != nil {
		t.Errorf("same-mode runbook = %v, want nil", lines)
	}
}
