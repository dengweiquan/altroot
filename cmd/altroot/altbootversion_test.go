package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dengweiquan/altroot/internal/grub"
)

// fakeAltboot writes an executable stub named altboot into dir;
// -V prints first (and fails when exitCode != 0).
func fakeAltboot(t *testing.T, dir, first string, exitCode int) string {
	t.Helper()
	p := filepath.Join(dir, "altboot")
	body := "#!/bin/sh\n"
	if first != "" {
		body += fmt.Sprintf("echo %q\n", first)
	}
	if exitCode != 0 {
		body += fmt.Sprintf("exit %d\n", exitCode)
	}
	if err := os.WriteFile(p, []byte(body), 0755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestCheckAltbootVersionMatch(t *testing.T) {
	p := fakeAltboot(t, t.TempDir(), "altboot "+version, 0)
	if err := checkAltbootVersion(p); err != nil {
		t.Fatalf("同版本 altboot 应通过，得到 %v", err)
	}
}

func TestCheckAltbootVersionMismatch(t *testing.T) {
	p := fakeAltboot(t, t.TempDir(), "altboot 1.4.1", 0)
	err := checkAltbootVersion(p)
	if err == nil {
		t.Fatal("1.4.1 altboot 对 1.10.2 altroot 应拒绝，得到 nil")
	}
	for _, want := range []string{p, "1.4.1", version} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("错误应点名 %q，得到 %v", want, err)
		}
	}
}

func TestCheckAltbootVersionUnparseable(t *testing.T) {
	p := fakeAltboot(t, t.TempDir(), "garbage line", 0)
	if err := checkAltbootVersion(p); err == nil {
		t.Fatal("无法识别的 -V 输出应拒绝，得到 nil")
	}
	p2 := fakeAltboot(t, t.TempDir(), "", 3)
	if err := checkAltbootVersion(p2); err == nil {
		t.Fatal("-V 失败的 altboot 应拒绝，得到 nil")
	}
}

func TestFindAltbootPrefersPath(t *testing.T) {
	dir := t.TempDir()
	p := fakeAltboot(t, dir, "altboot "+version, 0)
	t.Setenv("PATH", dir)
	if got := findAltboot(); got != p {
		t.Fatalf("LookPath 应优先命中 PATH 前位的 altboot，得到 %q，想要 %q", got, p)
	}
}

// espFixture mirrors the vm-uos-uefi ESP grub.cfg shape from the
// 1102 matrix evidence: osprober submenu with Tab-indented
// duplicate titles, a Tab-indented top-level 10_linux entry, and
// the ALTROOT block as a column-0 top-level entry (line 458 in
// the evidence: menuentry 'UOS Server 20 (altroot)').
const espFixture = `menuentry 'UOS Server 20 (4.19.90-2403.3.0.0270.84.uel20.x86_64)' --class uos --class gnu-linux --class gnu --class os $menuentry_id_option 'gnulinux-simple-xyz' {
	linux /vmlinuz-4.19.90-2403.3.0.0270.84.uel20.x86_64 root=UUID=aaa ro quiet
}
	menuentry 'UOS Server 20 (4.19.90-2403.3.0.0270.84.uel20.x86_64) (recovery mode)' --class uos --class gnu-linux --class gnu --class os $menuentry_id_option 'gnulinux-recovery-xyz' {
		linux /vmlinuz-4.19.90-2403.3.0.0270.84.uel20.x86_64 root=UUID=aaa ro recovery
	}
menuentry 'UOS Server 20 (20) (on /dev/mapper/uos--uefi--vg-altroot--root)' --class uos --class gnu-linux --class gnu --class os $menuentry_id_option 'osprober-gnulinux-simple-48ff2aa5' {
	linux /vmlinuz root=UUID=48ff2aa5 ro quiet
}
submenu 'Advanced options for UOS Server 20 (20) (on /dev/mapper/uos--uefi--vg-altroot--root)' $menuentry_id_option 'osprober-gnulinux-advanced-48ff2aa5' {
	menuentry 'UOS Server 20 (20) (on /dev/mapper/uos--uefi--vg-altroot--root)' --class gnu-linux --class gnu --class os $menuentry_id_option 'osprober-gnulinux-/vmlinuz--48ff2aa5' {
		linux /vmlinuz root=UUID=48ff2aa5 ro quiet
	}
	menuentry 'UOS Server 20 (20) (on /dev/mapper/uos--uefi--vg-altroot--root)' --class gnu-linux --class gnu --class os $menuentry_id_option 'osprober-gnulinux-/vmlinuz-0-rescue--48ff2aa5' {
		linux /vmlinuz-0-rescue root=UUID=48ff2aa5 ro quiet
	}
}
### ALTROOT BEGIN ###  (altroot 自动生成，remove 时会删掉这一段）
menuentry 'UOS Server 20 (altroot)' --class uos --unrestricted --class gnu-linux --class gnu --class os {
    linux /vmlinuz-4.19.90-2403.3.0.0270.84.uel20.x86_64 root=UUID=48ff2aa5-d832-4cc7-8645-cda45a3df34c ro crashkernel=auto rd.lvm.lv=uos-uefi-vg/altroot-root rd.lvm.lv=uos-uefi-vg/swap rhgb quiet elevator=none
}
`

// TestActivateListTitleConsistency pins the 1102 matrix
// requirement: for the same ESP grub.cfg, the list path
// (Titles) and the activate path (ResolveEntry over Entries)
// must agree on the snapshot title. A regression here is the
// "entry present in ESP, activate still reports 0 matches"
// shape — which in the matrix leg came from activate exec'ing
// a shadowing old altboot that read a different file, not from
// this matcher; the version gate above is what keeps the two
// paths on the same binary version.
func TestActivateListTitleConsistency(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "grub.cfg")
	if err := os.WriteFile(cfg, []byte(espFixture), 0644); err != nil {
		t.Fatal(err)
	}
	const target = "UOS Server 20 (altroot)"
	titles := grub.Titles(cfg)
	found := false
	for _, ti := range titles {
		if ti == target {
			found = true
		}
	}
	if !found {
		t.Fatalf("列表路径应含 %q，得到 %v", target, titles)
	}
	e, err := grub.ResolveEntry(target, grub.Entries(cfg))
	if err != nil {
		t.Fatalf("activate 路径应对同一标题一次成功，得到 %v", err)
	}
	if e.Title != target {
		t.Fatalf("activate 路径应解析为 %q，得到 %q", target, e.Title)
	}
}

// TestResolveEntryMissingFileZeroMatches documents the exact
// failure shape the old binary produced: resolving against a
// grub.cfg that does not exist (the pre-91270fd family
// fallback /boot/grub/grub.cfg on ESP full-config layouts)
// yields 0 matches even though the real ESP file holds the
// entry. The version gate exists so activate never silently
// runs a binary that resolves this way.
func TestResolveEntryMissingFileZeroMatches(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "boot", "grub", "grub.cfg")
	_, err := grub.ResolveEntry("UOS Server 20 (altroot)", grub.Entries(missing))
	if err == nil {
		t.Fatal("对不存在的 grub.cfg 解析应报 0 匹配，得到 nil")
	}
	if !strings.Contains(err.Error(), "匹配到 0 个") {
		t.Fatalf("错误应为 0 匹配，得到 %v", err)
	}
}
