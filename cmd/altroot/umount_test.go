package main

import (
	"strings"
	"testing"
)

// The finalize mount tree must come down children-first, including
// submounts chroot tools added on their own (fusectl under sys/),
// and mounts outside the tree must not be touched.
func TestTreeMounts(t *testing.T) {
	mounts := `proc /proc proc rw 0 0
/dev/mapper/vg-root /tmp/altroot-123 ext4 rw 0 0
sysfs /tmp/altroot-123/sys sysfs rw 0 0
fusectl /tmp/altroot-123/sys/fs/fuse/connections fusectl rw 0 0
/dev/mapper/vg-var /tmp/altroot-123/var ext4 rw 0 0
/dev/sda2 /tmp/altroot-123/boot xfs rw 0 0
tmpfs /tmp/altroot-1234 tmpfs rw 0 0
/dev/sdb1 /mnt/other vfat rw 0 0
`
	got := treeMounts(mounts, "/tmp/altroot-123")
	want := map[string]bool{
		"/tmp/altroot-123":                         true,
		"/tmp/altroot-123/sys":                     true,
		"/tmp/altroot-123/sys/fs/fuse/connections": true,
		"/tmp/altroot-123/var":                     true,
		"/tmp/altroot-123/boot":                    true,
	}
	if len(got) != len(want) {
		t.Fatalf("treeMounts = %v, want set %v", got, want)
	}
	pos := map[string]int{}
	for i, mp := range got {
		if !want[mp] {
			t.Fatalf("unexpected mount in result: %s", mp)
		}
		pos[mp] = i
	}
	// Every mount must precede all of its ancestors in the list.
	for mp := range want {
		for anc := range want {
			if anc != mp && strings.HasPrefix(mp, anc+"/") && pos[mp] > pos[anc] {
				t.Fatalf("%s (idx %d) must come before its ancestor %s (idx %d)", mp, pos[mp], anc, pos[anc])
			}
		}
	}
	// Sibling with a common prefix must not match.
	if got := treeMounts(mounts, "/tmp/altroot-12"); len(got) != 0 {
		t.Fatalf("prefix sibling matched: %v", got)
	}
}
