package main

import (
	"reflect"
	"testing"
)

// The same-disk rsync argument list is a compatibility surface:
// create must stay byte-for-byte the historic list, while sync
// additionally excludes the pseudo-filesystem mount points so
// rsync -X never tries to reconcile (and delete) the SELinux
// label of the target's /sys & friends (EPERM on EL7 Enforcing).
func TestSameDiskRsyncArgsCreateRoot(t *testing.T) {
	want := []string{"-aAXH", "--delete", "-x", "--exclude=/swapfile"}
	if got := sameDiskRsyncArgs("/", false, xattrFull); !reflect.DeepEqual(got, want) {
		t.Errorf("create / args = %v, want %v", got, want)
	}
}

func TestSameDiskRsyncArgsSyncRootExcludesPseudoFS(t *testing.T) {
	want := []string{"-aAXH", "--delete", "-x", "--exclude=/swapfile",
		"--exclude=/dev", "--exclude=/proc", "--exclude=/run", "--exclude=/sys"}
	if got := sameDiskRsyncArgs("/", true, xattrFull); !reflect.DeepEqual(got, want) {
		t.Errorf("sync / args = %v, want %v", got, want)
	}
}

// A separate /var copy unit contains no pseudo-filesystem mount
// points of its own: create and sync must produce the bare
// historic argument list there (no swapfile exclude either —
// that only applies to the root copy).
func TestSameDiskRsyncArgsVarUnaffected(t *testing.T) {
	want := []string{"-aAXH", "--delete", "-x"}
	for _, incremental := range []bool{false, true} {
		if got := sameDiskRsyncArgs("/var", incremental, xattrFull); !reflect.DeepEqual(got, want) {
			t.Errorf("args(/var, incremental=%v) = %v, want %v", incremental, got, want)
		}
	}
}

// The SELinux governance decision matrix: only an Enforcing
// system changes anything; rsync >= 3.1.0 gets the surgical
// xattr filter, anything older loses -X for the governed run.
func TestSelinuxSyncModeMatrix(t *testing.T) {
	cases := []struct {
		enforcing bool
		maj, min  int
		want      int
	}{
		{false, 3, 1, xattrFull},         // not enforcing: historic
		{false, 0, 0, xattrFull},         // no rsync probed, not enforcing
		{true, 3, 1, xattrFilterSelinux}, // EL7's 3.1.2 class
		{true, 3, 2, xattrFilterSelinux},
		{true, 4, 0, xattrFilterSelinux},
		{true, 3, 0, xattrDropX}, // pre-filter rsync
		{true, 2, 6, xattrDropX},
		{true, 0, 0, xattrDropX}, // enforcing but version unknown
	}
	for _, c := range cases {
		if got := selinuxSyncMode(c.enforcing, c.maj, c.min); got != c.want {
			t.Errorf("selinuxSyncMode(%v, %d, %d) = %d, want %d",
				c.enforcing, c.maj, c.min, got, c.want)
		}
	}
}

// Governed argument lists: the filter form appends exactly one
// rule and keeps every historic element (including the pseudo-fs
// excludes); the drop-X form only strips X from the bundled
// flags. Create (incremental=false) ignores the mode entirely.
func TestSameDiskRsyncArgsGoverned(t *testing.T) {
	wantFiltered := []string{"-aAXH", "--delete", "-x", "--exclude=/swapfile",
		"--exclude=/dev", "--exclude=/proc", "--exclude=/run", "--exclude=/sys",
		"--filter=-x security.selinux"}
	if got := sameDiskRsyncArgs("/", true, xattrFilterSelinux); !reflect.DeepEqual(got, wantFiltered) {
		t.Errorf("filtered sync / args = %v, want %v", got, wantFiltered)
	}
	wantDropped := []string{"-aAH", "--delete", "-x", "--exclude=/swapfile",
		"--exclude=/dev", "--exclude=/proc", "--exclude=/run", "--exclude=/sys"}
	if got := sameDiskRsyncArgs("/", true, xattrDropX); !reflect.DeepEqual(got, wantDropped) {
		t.Errorf("drop-X sync / args = %v, want %v", got, wantDropped)
	}
	wantCreate := []string{"-aAXH", "--delete", "-x", "--exclude=/swapfile"}
	if got := sameDiskRsyncArgs("/", false, xattrFilterSelinux); !reflect.DeepEqual(got, wantCreate) {
		t.Errorf("create with filter mode = %v, want historic %v", got, wantCreate)
	}
	if got := sameDiskRsyncArgs("/", false, xattrDropX); !reflect.DeepEqual(got, wantCreate) {
		t.Errorf("create with drop-X mode = %v, want historic %v", got, wantCreate)
	}
}

// governRsyncArgs on a copyTree-shaped vector (-aAX head).
func TestGovernRsyncArgsCopyTreeShape(t *testing.T) {
	base := []string{"-aAX", "--delete", "-H"}
	if got, want := governRsyncArgs(base, xattrFilterSelinux),
		[]string{"-aAX", "--delete", "-H", "--filter=-x security.selinux"}; !reflect.DeepEqual(got, want) {
		t.Errorf("filter = %v, want %v", got, want)
	}
	if got, want := governRsyncArgs(base, xattrDropX),
		[]string{"-aA", "--delete", "-H"}; !reflect.DeepEqual(got, want) {
		t.Errorf("dropX = %v, want %v", got, want)
	}
	if got := governRsyncArgs(base, xattrFull); !reflect.DeepEqual(got, base) {
		t.Errorf("full = %v, want unchanged %v", got, base)
	}
}
