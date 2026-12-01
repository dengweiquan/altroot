package diskbackup

import "testing"

// Layout classification: the ESP and BIOS-boot partitions are
// infrastructure, swap is cloned by type, /boot is infrastructure,
// any other mounted partition is a data unit, and anything
// unmounted is skipped.
func TestClassifyPartition(t *testing.T) {
	cases := []struct {
		typeGUID, fstype, mount string
		want                    partRole
	}{
		{EspTypeGUID, "vfat", "/boot/efi", roleESP},
		{EspTypeGUID, "vfat", "", roleESP}, // ESP type wins even unmounted
		{BiosBootTypeGUID, "", "", roleBIOSBoot},
		{"", "vfat", "/boot/efi", roleESP}, // ESP by mount, no type GUID
		{"", "swap", "", roleSwap},
		{"", "swap", "[SWAP]", roleSwap},
		{"0fc63daf-8483-4772-8e79-3d69d8477de4", "ext4", "/boot", roleBoot},
		{"0fc63daf-8483-4772-8e79-3d69d8477de4", "ext4", "/", roleData},
		{"0fc63daf-8483-4772-8e79-3d69d8477de4", "xfs", "/home", roleData},
		{"0fc63daf-8483-4772-8e79-3d69d8477de4", "ext4", "", roleSkip}, // unmounted data partition
		{"", "", "", roleSkip},
		{"e6d6d379-f507-44c2-a23c-238f2a3df928", "", "", roleSkip}, // a PV partition is not cloned as a unit
	}
	for _, c := range cases {
		if got := classifyPartition(c.typeGUID, c.fstype, c.mount); got != c.want {
			t.Errorf("classifyPartition(%q, %q, %q) = %d, want %d", c.typeGUID, c.fstype, c.mount, got, c.want)
		}
	}
}

// The swapfile must land in the unit whose mount contains it, with
// the mount-relative anchored path used for copy exclusion.
func TestSwapfileRel(t *testing.T) {
	cases := []struct {
		mount, path string
		want        string
		ok          bool
	}{
		{"/", "/swapfile", "/swapfile", true},
		{"/", "/var/swapfile", "/var/swapfile", true},
		{"/var", "/var/swapfile", "/swapfile", true},
		{"/var", "/swapfile", "", false},
		{"/home", "/var/swapfile", "", false},
		{"", "/swapfile", "", false},
		{"/", "/", "", false},
	}
	for _, c := range cases {
		got, ok := SwapfileRel(c.mount, c.path)
		if got != c.want || ok != c.ok {
			t.Errorf("SwapfileRel(%q, %q) = (%q, %v), want (%q, %v)", c.mount, c.path, got, ok, c.want, c.ok)
		}
	}
}
