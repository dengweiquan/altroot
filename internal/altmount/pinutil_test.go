package altmount

import (
	"os"
	"os/exec"
	"testing"

	"github.com/dengweiquan/altroot/internal/backup"
)

func TestPinStale(t *testing.T) {
	// Our own test process is alive and its comm mentions
	// altmount (binary name altmount.test), so a pin owned
	// by it is active.
	self := backup.MountPin{ID: "self", Kind: "sys", Set: "s", Snapshot: "snap", Mountpoint: "/nonexistent-mnt", PID: os.Getpid()}
	if got := PinState(self); got != PinActive {
		t.Fatalf("self pin state = %d, want Active", got)
	}
	// A certainly-dead pid (a reaped child) is stale even
	// if a mountpoint lingers: no reader can exist without
	// the daemon (this is the kill -9 case).
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	deadPid := cmd.ProcessState.Pid()
	dead := backup.MountPin{ID: "dead", Kind: "sys", Set: "s", Snapshot: "snap", Mountpoint: "/nonexistent-mnt", PID: deadPid}
	if got := PinState(dead); got != PinStale {
		t.Fatalf("dead pid state = %d, want Stale", got)
	}
	// No pid recorded at all, mountpoint gone: stale.
	nopid := backup.MountPin{ID: "nopid", Kind: "sys", Set: "s", Snapshot: "snap", Mountpoint: "/nonexistent-mnt", PID: 0}
	if got := PinState(nopid); got != PinStale {
		t.Fatalf("no-pid state = %d, want Stale", got)
	}
	// No pid but a mounted mountpoint: lingering (the
	// mount could belong to a live daemon whose pid was
	// never recorded). /proc is a mountpoint everywhere.
	lingering := backup.MountPin{ID: "ling", Kind: "sys", Set: "s", Snapshot: "snap", Mountpoint: "/proc", PID: 0}
	if got := PinState(lingering); got != PinLingering {
		t.Fatalf("no-pid mounted state = %d, want Lingering", got)
	}
}
