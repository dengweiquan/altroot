package main

import (
	"reflect"
	"testing"
)

// The fstab rewrite is driven by a mountpoint -> clone-device
// mapping: "/" always, "/var" too for a --with-var clone. Only
// the device field of uncommented, mapped lines may change.
func TestSameDiskFstabContentMap(t *testing.T) {
	rootDev := "/dev/mapper/vg-altroot--root"
	varDev := "/dev/mapper/vg-altroot--root--var"
	cases := []struct {
		name    string
		in      string
		mapping map[string]string
		want    string
	}{
		{
			name:    "root only",
			in:      "UUID=aaaa / ext4 defaults 0 1\nUUID=bbbb /var ext4 defaults 0 2\n",
			mapping: map[string]string{"/": rootDev},
			want:    rootDev + " / ext4 defaults 0 1\nUUID=bbbb /var ext4 defaults 0 2\n",
		},
		{
			name:    "root and var",
			in:      "UUID=aaaa / ext4 defaults 0 1\nUUID=bbbb /var ext4 defaults 0 2\nUUID=cccc /home ext4 defaults 0 2\n",
			mapping: map[string]string{"/": rootDev, "/var": varDev},
			want:    rootDev + " / ext4 defaults 0 1\n" + varDev + " /var ext4 defaults 0 2\nUUID=cccc /home ext4 defaults 0 2\n",
		},
		{
			name:    "var mapped but no var line",
			in:      "UUID=aaaa / ext4 defaults 0 1\nUUID=dddd /boot ext4 defaults 0 2\n",
			mapping: map[string]string{"/": rootDev, "/var": varDev},
			want:    rootDev + " / ext4 defaults 0 1\nUUID=dddd /boot ext4 defaults 0 2\n",
		},
		{
			name:    "no target lines",
			in:      "UUID=cccc /home ext4 defaults 0 2\ntmpfs /tmp tmpfs defaults 0 0\n",
			mapping: map[string]string{"/": rootDev, "/var": varDev},
			want:    "UUID=cccc /home ext4 defaults 0 2\ntmpfs /tmp tmpfs defaults 0 0\n",
		},
		{
			name:    "comment lines untouched",
			in:      "#UUID=aaaa / ext4 defaults 0 1\n  # UUID=bbbb /var ext4 defaults 0 2\nUUID=aaaa / ext4 defaults 0 1\n",
			mapping: map[string]string{"/": rootDev, "/var": varDev},
			want:    "#UUID=aaaa / ext4 defaults 0 1\n  # UUID=bbbb /var ext4 defaults 0 2\n" + rootDev + " / ext4 defaults 0 1\n",
		},
		{
			name:    "empty mapping changes nothing",
			in:      "UUID=aaaa / ext4 defaults 0 1\n",
			mapping: map[string]string{},
			want:    "UUID=aaaa / ext4 defaults 0 1\n",
		},
	}
	for _, c := range cases {
		if got := sameDiskFstabContent(c.in, c.mapping); got != c.want {
			t.Errorf("%s:\ngot:\n%s\nwant:\n%s", c.name, got, c.want)
		}
	}
}

// The shared (not-covered) listing covers mounted LVs of the
// root VG outside the cloned mountpoints — and nothing else.
func TestFilterSharedMounts(t *testing.T) {
	ms := []lvMount{
		{LV: "root", Mount: "/", FSType: "xfs"},
		{LV: "var", Mount: "/var", FSType: "xfs"},
		{LV: "home", Mount: "/home", FSType: "ext4"},
		{LV: "opt", Mount: "/opt", FSType: "ext4"},
		{LV: "boot", Mount: "/boot", FSType: "xfs"},
		{LV: "efi", Mount: "/boot/efi", FSType: "vfat"},
		{LV: "swap", Mount: "", FSType: "swap"},
		{LV: "scratch", Mount: "", FSType: "ext4"},
		{LV: "altroot-root", Mount: "/mnt/altroot", FSType: "xfs"},
		{LV: "altroot-root-var", Mount: "/mnt/altroot/var", FSType: "xfs"},
	}
	cloneLVs := map[string]bool{"altroot-root": true, "altroot-root-var": true}

	// Single-LV form: only "/" is cloned, so /var is shared.
	got := filterSharedMounts(ms, map[string]bool{"/": true}, cloneLVs)
	want := []lvMount{
		{LV: "home", Mount: "/home", FSType: "ext4"},
		{LV: "opt", Mount: "/opt", FSType: "ext4"},
		{LV: "var", Mount: "/var", FSType: "xfs"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("single-LV form: got %v, want %v", got, want)
	}

	// With-var form: /var is cloned too and drops off the list.
	got = filterSharedMounts(ms, map[string]bool{"/": true, "/var": true}, cloneLVs)
	want = []lvMount{
		{LV: "home", Mount: "/home", FSType: "ext4"},
		{LV: "opt", Mount: "/opt", FSType: "ext4"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("with-var form: got %v, want %v", got, want)
	}

	// Nothing but cloned/covered mounts: empty result.
	got = filterSharedMounts(ms[:2], map[string]bool{"/": true, "/var": true}, cloneLVs)
	if len(got) != 0 {
		t.Fatalf("all covered: got %v, want empty", got)
	}
}

func TestParseSizeBytes(t *testing.T) {
	cases := []struct {
		in   string
		want uint64
	}{
		{"10.00g", 10 << 30},
		{"20G", 20 << 30},
		{"512m", 512 << 20},
		{"512M", 512 << 20},
		{"2T", 2 << 40},
		{"1024k", 1024 << 10},
		{"1073741824B", 1073741824},
		{"1073741824", 1073741824},
		{"  1.5g  ", 1610612736},
		{"", 0},
		{"bogus", 0},
		{"-3g", 0},
	}
	for _, c := range cases {
		if got := parseSizeBytes(c.in); got != c.want {
			t.Errorf("parseSizeBytes(%q) = %d, want %d", c.in, got, c.want)
		}
	}
}
