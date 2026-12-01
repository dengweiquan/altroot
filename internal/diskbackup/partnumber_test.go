package diskbackup

import "testing"

// partNumber is the inverse of partDevPath on both naming schemes.
func TestPartNumber(t *testing.T) {
	cases := []struct {
		disk, dev string
		want      int
	}{
		{"/dev/sda", "/dev/sda1", 1},
		{"/dev/sda", "/dev/sda12", 12},
		{"/dev/vda", "/dev/vda3", 3},
		{"/dev/nvme0n1", "/dev/nvme0n1p2", 2},
		{"/dev/mmcblk0", "/dev/mmcblk0p1", 1},
		{"/dev/sda", "/dev/sdb1", 0}, // another disk
		{"/dev/sda", "/dev/sda", 0},  // the disk itself
		{"/dev/sda", "", 0},          // absent device
		{"", "/dev/sda1", 0},         // no disk recorded
	}
	for _, c := range cases {
		if got := partNumber(c.disk, c.dev); got != c.want {
			t.Errorf("partNumber(%q, %q) = %d, want %d", c.disk, c.dev, got, c.want)
		}
	}
}
