package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The clone's fstab must not keep pointing at the source disk: every
// UUID= reference (Debian default for / and swap) has to follow the
// fresh UUIDs created by mkfs on the target disk.
func TestRewriteFstabUUIDRemap(t *testing.T) {
	dir := t.TempDir()
	fstab := filepath.Join(dir, "fstab")
	content := `# /etc/fstab: static file system information.
UUID=aaaa-1111 / ext4 errors=remount-ro 0 1
UUID=bbbb-2222 /home ext4 defaults 0 2
UUID=cccc-3333 none swap sw 0 0
UUID=dddd-4444 /boot/efi vfat umask=0077 0 1
UUID=eeee-5555 /boot ext4 defaults 0 2
/dev/mapper/debian--vg-data /data ext4 defaults 0 2
`
	if err := os.WriteFile(fstab, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	src := diskSrc{vg: "debian-vg", espUUID: "dddd-4444", bootUUID: "eeee-5555"}
	uuidMap := map[string]string{
		"aaaa-1111": "aaaa-9999", // /
		"bbbb-2222": "bbbb-9999", // /home
		"cccc-3333": "cccc-9999", // swap
		"dddd-4444": "dddd-9999", // ESP
		"eeee-5555": "eeee-9999", // /boot
	}
	rewriteFstab(fstab, src, "debian-vg-alt", uuidMap, map[string]string{
		"/boot/efi": "vfat",
		"/boot":     "ext4",
		"/":         "ext4",
		"/home":     "ext4",
	}, false, "dddd-9999", nil, nil, nil)

	out, err := os.ReadFile(fstab)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{
		"UUID=aaaa-9999 / ",
		"UUID=bbbb-9999 /home",
		"UUID=cccc-9999 none swap",
		"UUID=dddd-9999 /boot/efi",
		"UUID=eeee-9999 /boot ",
		"/dev/mapper/debian--vg--alt-data /data",
		"# /etc/fstab",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("重写后的 fstab 缺少 %q\n---\n%s", want, s)
		}
	}
	for _, stale := range []string{"aaaa-1111", "bbbb-2222", "cccc-3333", "dddd-4444", "eeee-5555"} {
		if strings.Contains(s, stale) {
			t.Errorf("重写后的 fstab 仍指向源盘 UUID %q\n---\n%s", stale, s)
		}
	}
	// The backup of the original must be kept.
	if _, err := os.Stat(fstab + ".altroot-bak"); err != nil {
		t.Errorf("缺少 fstab 备份文件: %v", err)
	}
}

// UUID remapping must be case-insensitive: installers often write the
// resume/fstab UUIDs in uppercase while blkid reports lowercase.
func TestRewriteFstabUUIDCaseInsensitive(t *testing.T) {
	dir := t.TempDir()
	fstab := filepath.Join(dir, "fstab")
	content := "UUID=AAAA-1111 none swap sw 0 0\n"
	if err := os.WriteFile(fstab, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	src := diskSrc{vg: "debian-vg"}
	rewriteFstab(fstab, src, "debian-vg-alt", map[string]string{"aaaa-1111": "aaaa-9999"}, map[string]string{}, false, "", nil, nil, nil)

	out, err := os.ReadFile(fstab)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "UUID=aaaa-9999") {
		t.Errorf("大小写不同的 UUID 未被重映射: %s", out)
	}
}

// Defect D-2, end to end: a Curtin-style fstab (every LV named
// by /dev/disk/by-id/dm-uuid-LVM-<VG UUID><LV UUID>, /home by
// dm-name) must come out of rewriteFstab pointing at the clone:
// new VG/LV UUIDs in the dm-uuid bodies, the new VG name in
// dm-name, and the guard must then flag only the genuinely
// foreign /data entry — the /var line survives (in the field it
// was commented out and the restored system booted degraded).
func TestRewriteFstabCurtinDM(t *testing.T) {
	oldVG := "A" + strings.Repeat("a", 31)
	newVG := "B" + strings.Repeat("b", 31)
	oldRoot := "R" + strings.Repeat("r", 31)
	newRoot := "N" + strings.Repeat("n", 31)
	oldVar := "V" + strings.Repeat("v", 31)
	newVar := "W" + strings.Repeat("w", 31)
	oldSwap := "S" + strings.Repeat("s", 31)
	newSwap := "T" + strings.Repeat("t", 31)
	dir := t.TempDir()
	fstab := filepath.Join(dir, "fstab")
	content := "# /etc/fstab: static file system information.\n" +
		"/dev/disk/by-id/dm-uuid-LVM-" + oldVG + oldRoot + " / ext4 defaults 0 1\n" +
		"/dev/disk/by-id/dm-uuid-LVM-" + oldVG + oldVar + " /var ext4 defaults 0 2\n" +
		"/dev/disk/by-id/dm-uuid-LVM-" + oldVG + oldSwap + " none swap sw 0 0\n" +
		"UUID=boot-1111 /boot ext4 defaults 0 2\n" +
		"/dev/disk/by-id/dm-name-ubuntu--vg-home /home ext4 defaults 0 2\n" +
		"/dev/disk/by-id/dm-uuid-LVM-" + oldVG + "Z" + strings.Repeat("z", 31) + " /data ext4 defaults 0 2\n"
	if err := os.WriteFile(fstab, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	src := diskSrc{vg: "ubuntu-vg", vgUUID: oldVG}
	dm := &dmRemap{
		srcVGName: "ubuntu-vg", newVGName: "ubuntu-vg-restored",
		srcVGUUID: oldVG, newVGUUID: newVG,
		lvUUID: map[string]string{oldRoot: newRoot, oldVar: newVar, oldSwap: newSwap},
		byMount: map[string]string{
			"/":    "/dev/ubuntu-vg-restored/root",
			"/var": "/dev/ubuntu-vg-restored/var",
		},
		swapSpec: "/dev/ubuntu-vg-restored/swap",
	}
	rewriteFstab(fstab, src, "ubuntu-vg-restored",
		map[string]string{"boot-1111": "boot-9999"},
		map[string]string{"/": "ext4", "/var": "ext4", "/boot": "ext4", "/home": "ext4"},
		true, "", nil, nil, dm)
	out, err := os.ReadFile(fstab)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{
		"dm-uuid-LVM-" + newVG + newRoot + " / ",
		"dm-uuid-LVM-" + newVG + newVar + " /var",
		"dm-uuid-LVM-" + newVG + newSwap + " none swap",
		"UUID=boot-9999 /boot",
		"dm-name-ubuntu--vg--restored-home /home",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("重写后的 fstab 缺少 %q\n---\n%s", want, s)
		}
	}
	for _, stale := range []string{oldRoot, oldVar, oldSwap, "boot-1111"} {
		if strings.Contains(s, stale) {
			t.Errorf("重写后的 fstab 仍含源侧标识 %q\n---\n%s", stale, s)
		}
	}
	// The guard's verdict on the rewritten fstab: only the
	// foreign /data line is risky; the root special case and
	// every rewritten LV line pass.
	keep := fstabKeep{
		devices:   map[string]bool{"/dev/mapper/ubuntu--vg--restored-home": true},
		uuids:     map[string]bool{"boot-9999": true},
		partuuids: map[string]bool{},
		lvUUIDs:   map[string]bool{newRoot: true, newVar: true, newSwap: true},
		vgUUID:    newVG,
	}
	_, flagged := scanFstabRisk(s, keep, nil)
	if len(flagged) != 1 || !strings.Contains(flagged[0], "/data") {
		t.Errorf("守卫应只标记 /data 行，实际: %v\n---\n%s", flagged, s)
	}
}

// resolveTargetBios: auto follows the source, uefi/bios force it.
func TestResolveTargetBios(t *testing.T) {
	cases := []struct {
		mode, name string
		srcBios    bool
		want       bool
	}{
		{"auto", "UEFI 源", false, false},
		{"auto", "BIOS 源", true, true},
		{"uefi", "UEFI 源", false, false},
		{"uefi", "BIOS 源", true, false},
		{"bios", "UEFI 源", false, true},
		{"bios", "BIOS 源", true, true},
	}
	for _, c := range cases {
		if got := resolveTargetBios(c.mode, c.srcBios); got != c.want {
			t.Errorf("resolveTargetBios(%q, srcBios=%v) = %v, want %v", c.mode, c.srcBios, got, c.want)
		}
	}
}

// UEFI->BIOS: the /boot/efi line must be dropped (its UUID points at the
// source disk's ESP which no longer belongs to this system).
func TestRewriteFstabBiosTargetDropsEfi(t *testing.T) {
	dir := t.TempDir()
	fstab := filepath.Join(dir, "fstab")
	content := "UUID=aaaa-1111 / ext4 defaults 0 1\nUUID=dddd-4444 /boot/efi vfat umask=0077 0 1\n"
	if err := os.WriteFile(fstab, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	src := diskSrc{vg: "debian-vg"}
	rewriteFstab(fstab, src, "debian-vg-alt",
		map[string]string{"aaaa-1111": "aaaa-9999", "dddd-4444": "dddd-9999"},
		map[string]string{"/": "ext4"}, true, "", nil, nil, nil)
	out, err := os.ReadFile(fstab)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if strings.Contains(s, "/boot/efi") {
		t.Errorf("BIOS 目标的 fstab 不应保留 /boot/efi 行: %s", s)
	}
	if !strings.Contains(s, "UUID=aaaa-9999 / ") {
		t.Errorf("/ 的 UUID 重映射丢失: %s", s)
	}
}

// BIOS->UEFI: a /boot/efi line must be added for the new ESP.
func TestRewriteFstabUefiTargetAddsEfi(t *testing.T) {
	dir := t.TempDir()
	fstab := filepath.Join(dir, "fstab")
	content := "UUID=aaaa-1111 / ext4 defaults 0 1\n"
	if err := os.WriteFile(fstab, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	src := diskSrc{vg: "debian-vg", bios: true}
	rewriteFstab(fstab, src, "debian-vg-alt",
		map[string]string{"aaaa-1111": "aaaa-9999"},
		map[string]string{"/": "ext4", "/boot/efi": "vfat"}, false, "eeee-1234", nil, nil, nil)
	out, err := os.ReadFile(fstab)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if !strings.Contains(s, "UUID=eeee-1234 /boot/efi vfat") {
		t.Errorf("UEFI 目标的 fstab 缺少新增的 /boot/efi 行: %s", s)
	}
}
