package main

import (
	"strings"
	"testing"

	"github.com/dengweiquan/altroot/internal/distro"
)

// findReq returns the requirement whose names contain name, or nil.
func findReq(reqs []toolReq, name string) *toolReq {
	for i := range reqs {
		for _, n := range reqs[i].names {
			if n == name {
				return &reqs[i]
			}
		}
	}
	return nil
}

func TestInstallToolReqsUEFI(t *testing.T) {
	reqs := installToolReqs(false, []string{"xfs", "ext4"}, true, true)
	for _, name := range []string{"mkfs.vfat", "efibootmgr", "mkfs.xfs", "mkfs.ext4",
		"pvcreate", "vgcreate", "lvcreate", "wipefs", "mkswap", "grub-install"} {
		r := findReq(reqs, name)
		if r == nil {
			t.Fatalf("UEFI/LVM requirements missing %s", name)
		}
		if !r.hard {
			t.Errorf("%s should be a hard requirement (UEFI target, UEFI-booted host)", name)
		}
	}
	// The grub requirement accepts either binary name.
	r := findReq(reqs, "grub2-install")
	if r == nil || !r.hard {
		t.Errorf("grub2-install alternative should satisfy the hard grub requirement: %+v", r)
	}
	// rsync stays soft: the tar fallback keeps the operation viable.
	if r := findReq(reqs, "rsync"); r == nil || r.hard {
		t.Errorf("rsync should be a soft requirement: %+v", r)
	}
	// Duplicate filesystem types collapse into one mkfs requirement.
	n := 0
	for _, r := range installToolReqs(false, []string{"xfs", "xfs", "swap", ""}, false, true) {
		if r.display() == "mkfs.xfs" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("mkfs.xfs requirement count = %d, want 1", n)
	}
}

func TestInstallToolReqsBIOS(t *testing.T) {
	reqs := installToolReqs(true, []string{"ext4"}, true, true)
	if r := findReq(reqs, "mkfs.vfat"); r != nil {
		t.Errorf("BIOS target must not require mkfs.vfat: %+v", r)
	}
	if r := findReq(reqs, "efibootmgr"); r != nil {
		t.Errorf("BIOS target must not mention efibootmgr at all: %+v", r)
	}
	if r := findReq(reqs, "grub-install"); r == nil || !r.hard {
		t.Errorf("BIOS target still needs the grub install tool (hard): %+v", r)
	}
}

// A UEFI target on a BIOS-booted host never invokes efibootmgr
// (finalizeInstall skips NVRAM and relies on the fallback), so
// there it must be soft — otherwise the cross-mode clone from a
// BIOS source (the .57 incident shape) would be blocked for a
// tool it never calls.
func TestInstallToolReqsUEFITargetBIOSHost(t *testing.T) {
	reqs := installToolReqs(false, []string{"xfs"}, false, false)
	r := findReq(reqs, "efibootmgr")
	if r == nil {
		t.Fatal("UEFI target should still list efibootmgr (as a note)")
	}
	if r.hard {
		t.Error("efibootmgr must be soft when the running system booted via BIOS")
	}
	if r := findReq(reqs, "mkfs.vfat"); r == nil || !r.hard {
		t.Errorf("mkfs.vfat stays hard for a UEFI target regardless of host firmware: %+v", r)
	}
	// Non-LVM layout: no pvcreate & co.
	if r := findReq(reqs, "pvcreate"); r != nil {
		t.Errorf("partition layout must not require LVM tools: %+v", r)
	}
}

func TestProbeTools(t *testing.T) {
	reqs := installToolReqs(false, []string{"xfs", "ext4"}, true, true)

	// Everything present: nothing missing.
	hard, soft := probeTools(reqs, func(string) bool { return true })
	if len(hard) != 0 || len(soft) != 0 {
		t.Fatalf("all-present probe: hard=%v soft=%v, want both empty", hard, soft)
	}

	// mkfs.vfat and mkfs.xfs missing (hard), rsync missing (soft):
	// the hard misses must aggregate, and rsync must not block.
	absent := map[string]bool{"mkfs.vfat": true, "mkfs.xfs": true, "rsync": true}
	hard, soft = probeTools(reqs, func(name string) bool { return !absent[name] })
	var hardNames, softNames []string
	for _, r := range hard {
		hardNames = append(hardNames, r.display())
	}
	for _, r := range soft {
		softNames = append(softNames, r.display())
	}
	joined := strings.Join(hardNames, ",")
	if !strings.Contains(joined, "mkfs.vfat") || !strings.Contains(joined, "mkfs.xfs") {
		t.Errorf("hard misses should aggregate mkfs.vfat and mkfs.xfs, got %v", hardNames)
	}
	if strings.Contains(joined, "rsync") {
		t.Errorf("rsync must never be a hard miss (tar fallback): %v", hardNames)
	}
	if !strings.Contains(strings.Join(softNames, ","), "rsync") {
		t.Errorf("rsync should be reported as a soft miss, got %v", softNames)
	}

	// An either-name requirement is satisfied by the alternative.
	hard, _ = probeTools(reqs, func(name string) bool { return name != "grub-install" })
	for _, r := range hard {
		if r.display() == "grub-install / grub2-install" {
			t.Error("grub requirement should be satisfied by grub2-install alone")
		}
	}
}

func TestInstallHint(t *testing.T) {
	reqs := installToolReqs(false, []string{"xfs"}, true, true)
	_, missing := probeTools(reqs, func(name string) bool {
		return name != "mkfs.vfat" && name != "mkfs.xfs"
	})
	// probeTools puts both in hard; rebuild the missing list in
	// requirement order for a deterministic hint.
	var miss []toolReq
	for _, r := range reqs {
		if r.display() == "mkfs.vfat" || r.display() == "mkfs.xfs" {
			miss = append(miss, r)
		}
	}
	_ = missing
	if got := installHint(miss, distro.Debian); got != "apt-get install -y dosfstools xfsprogs" {
		t.Errorf("Debian hint = %q", got)
	}
	got := installHint(miss, distro.RHEL)
	if !strings.HasPrefix(got, "dnf install -y ") && !strings.HasPrefix(got, "yum install -y ") {
		t.Errorf("RHEL hint should use dnf/yum: %q", got)
	}
	if !strings.Contains(got, "dosfstools") || !strings.Contains(got, "xfsprogs") {
		t.Errorf("RHEL hint missing packages: %q", got)
	}
	// Package alternatives collapse to the first entry.
	grub := findReq(reqs, "grub-install")
	if grub == nil {
		t.Fatal("grub requirement not found")
	}
	if got := installHint([]toolReq{*grub}, distro.Debian); strings.Contains(got, "/") {
		t.Errorf("hint should collapse alternatives to the first package: %q", got)
	}
}
