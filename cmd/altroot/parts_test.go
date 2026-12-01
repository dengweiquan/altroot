package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func partUnitsFixture() []lvClone {
	return []lvClone{
		{name: "p2", lvPath: "/dev/sda2", fstype: "ext4", mount: "/", srcSize: 20 << 30, used: 6 << 30},
		{name: "p3", lvPath: "/dev/sda3", fstype: "ext4", mount: "/home", srcSize: 30 << 30, used: 3 << 30},
		{name: "p4", lvPath: "/dev/sda4", fstype: "swap", srcSize: 2 << 30},
	}
}

// --lv-size keys in the partition layout: partition key, mountpoint
// and "swap" all resolve to unit names; unknown keys error out.
func TestResolvePartSizeOverrides(t *testing.T) {
	units := partUnitsFixture()
	got, err := resolvePartSizeOverrides(units, map[string]uint64{
		"p2": 10 << 30, "/home": 8 << 30, "swap": 1 << 30,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]uint64{"p2": 10 << 30, "p3": 8 << 30, "p4": 1 << 30}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("resolved[%q] = %d, want %d (all: %v)", k, got[k], v, got)
		}
	}
	if _, err := resolvePartSizeOverrides(units, map[string]uint64{"/nope": 1 << 30}); err == nil {
		t.Error("未知挂载点应报错")
	}
	if _, err := resolvePartSizeOverrides(units, map[string]uint64{"root": 1 << 30}); err == nil {
		t.Error("LV 风格的名字在分区布局下应报错")
	}
}

// Partition sizing through planLVSizes (the shared planner):
// 1:1 when everything fits, swap preserved, proportional shrink
// with floors when the target is smaller, and the totals report
// "does not fit" via sizes exceeding the space.
func TestPlanPartSizes(t *testing.T) {
	units := partUnitsFixture()
	// Fits with room to spare: everything 1:1, swap untouched.
	sizes, err := planLVSizes(units, 100<<30, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []uint64{20 << 30, 30 << 30, 2 << 30} {
		if sizes[i] != want {
			t.Errorf("fits: sizes[%d] = %d, want %d", i, sizes[i], want)
		}
	}
	// Smaller target (30G usable): swap keeps 2G; data shrinks
	// proportionally but never below used*1.2.
	sizes, err = planLVSizes(units, 30<<30, nil)
	if err != nil {
		t.Fatal(err)
	}
	if sizes[2] != 2<<30 {
		t.Errorf("swap 应保持原大小, got %d", sizes[2])
	}
	var total uint64
	for _, s := range sizes {
		total += s
	}
	if total > 30<<30 {
		t.Errorf("缩小后总和 %d 应不超过可用 30G（floors 未硬顶时）", total)
	}
	for i, u := range units[:2] {
		if sizes[i] >= u.srcSize {
			t.Errorf("目标更小时 %s 应缩小, got %d (src %d)", u.name, sizes[i], u.srcSize)
		}
		if min := lvDataFloor(u.used); sizes[i] < min {
			t.Errorf("%s 大小 %d 低于下限 %d", u.name, sizes[i], min)
		}
	}
	// An override below the floor is refused.
	if _, err := planLVSizes(units, 100<<30, map[string]uint64{"p2": 1 << 30}); err == nil {
		t.Error("低于下限的 override 应报错")
	}
	// An override above the source size is honoured (user's call).
	sizes, err = planLVSizes(units, 100<<30, map[string]uint64{"p3": 40 << 30})
	if err != nil {
		t.Fatal(err)
	}
	if sizes[1] != 40<<30 {
		t.Errorf("override 未生效: %d", sizes[1])
	}
	// Hopeless target: even the floors exceed the space — the plan
	// still returns (the caller negotiates/dies), with swap intact.
	sizes, err = planLVSizes(units, 4<<30, nil)
	if err != nil {
		t.Fatal(err)
	}
	var tot uint64
	for _, s := range sizes {
		tot += s
	}
	if tot <= 4<<30 {
		t.Errorf("装不下时总和应大于可用空间以便调用方报错, got %d", tot)
	}
}

// The partition fstab rewrite: device-path entries follow devMap to
// the new UUIDs, UUID= entries follow uuidMap, and no VG string
// replacement happens (src.vg == "").
func TestRewriteFstabParts(t *testing.T) {
	dir := t.TempDir()
	fstab := filepath.Join(dir, "fstab")
	content := `# /etc/fstab: static file system information.
/dev/sda2 / ext4 errors=remount-ro 0 1
UUID=bbbb-2222 /home ext4 defaults 0 2
/dev/sda4 none swap sw 0 0
UUID=dddd-4444 /boot/efi vfat umask=0077 0 1
/dev/sdb1 /data ext4 defaults 0 2
`
	if err := os.WriteFile(fstab, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	src := diskSrc{parts: true, bootInRoot: true} // vg stays ""
	uuidMap := map[string]string{
		"bbbb-2222": "bbbb-9999",
		"dddd-4444": "dddd-9999",
	}
	devMap := map[string]string{
		"/dev/sda2": "UUID=aaaa-9999",
		"/dev/sda4": "UUID=cccc-9999",
	}
	rewriteFstab(fstab, src, "", uuidMap, map[string]string{
		"/": "ext4", "/home": "ext4", "/boot/efi": "vfat",
	}, false, "dddd-9999", devMap, nil, nil)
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
		"/dev/sdb1 /data", // not cloned: the guard's job, not the rewrite's
	} {
		if !strings.Contains(s, want) {
			t.Errorf("分区 fstab 改写缺少 %q\n---\n%s", want, s)
		}
	}
	for _, stale := range []string{"/dev/sda2", "/dev/sda4", "bbbb-2222", "dddd-4444"} {
		if strings.Contains(s, stale) {
			t.Errorf("改写后仍残留源引用 %q\n---\n%s", stale, s)
		}
	}
}

// PARTUUID= entries for cloned partitions follow the target
// disk's new partition GUIDs; an entry naming a partition that was
// not cloned keeps the source PARTUUID (the guard handles it).
func TestRewriteFstabPartUUID(t *testing.T) {
	dir := t.TempDir()
	fstab := filepath.Join(dir, "fstab")
	content := `UUID=aaaa-1111 / ext4 errors=remount-ro 0 1
PARTUUID=11111111-2222-3333-4444-555555555555 /home ext4 defaults 0 2
PARTUUID=99999999-8888-7777-6666-555555555555 /data ext4 defaults 0 2
`
	if err := os.WriteFile(fstab, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	src := diskSrc{parts: true, bootInRoot: true}
	partUUIDMap := map[string]string{
		"11111111-2222-3333-4444-555555555555": "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
	}
	rewriteFstab(fstab, src, "", map[string]string{"aaaa-1111": "aaaa-9999"}, map[string]string{
		"/": "ext4", "/home": "ext4",
	}, false, "", nil, partUUIDMap, nil)
	out, err := os.ReadFile(fstab)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if !strings.Contains(s, "PARTUUID=aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee /home") {
		t.Errorf("已克隆分区的 PARTUUID 未重映射:\n%s", s)
	}
	if !strings.Contains(s, "PARTUUID=99999999-8888-7777-6666-555555555555 /data") {
		t.Errorf("未克隆分区的 PARTUUID 不应被改动:\n%s", s)
	}
}

// BLS / GRUB_CMDLINE UUID re-pointing for partition clones.
func TestRewriteUUIDRefs(t *testing.T) {
	text := "options root=UUID=aaaa-1111 ro resume=UUID=cccc-3333 quiet\n" +
		"GRUB_CMDLINE_LINUX=\"root=UUID=AAAA-1111\"\n"
	got, changed := rewriteUUIDRefs(text, map[string]string{
		"aaaa-1111": "aaaa-9999",
		"cccc-3333": "cccc-9999",
	})
	if !changed {
		t.Fatal("应报告有改动")
	}
	for _, want := range []string{"root=UUID=aaaa-9999", "resume=UUID=cccc-9999"} {
		if !strings.Contains(got, want) {
			t.Errorf("缺少 %q: %s", want, got)
		}
	}
	if strings.Contains(got, "1111") || strings.Contains(got, "3333") {
		t.Errorf("旧 UUID 残留: %s", got)
	}
	if _, changed := rewriteUUIDRefs("nothing here", map[string]string{"aaaa-1111": "aaaa-9999"}); changed {
		t.Error("无匹配时不应报告改动")
	}
}
