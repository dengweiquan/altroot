package altmount

// Pin liveness: deciding whether a pin is stale.
//
// A pin is stale only when its mount is certainly gone. The
// check is deliberately conservative (a false "active" only
// costs the operator a --force; a false "stale" could drop
// protection from a live mount):
//   - The owning pid is alive AND looks like altmount
//     (comm or cmdline mentions altmount) → active.
//   - Otherwise, the pin's mountpoint is still a live mount
//     in /proc/mounts → active (covers a mount whose daemon
//     pid cannot be verified, e.g. another pid namespace).
//   - Otherwise → stale.
// Pid reuse is the reason for the comm/cmdline check: a dead
// owner's pid may have been recycled by an unrelated process,
// and that process must not keep a dead mount's pin alive.

import (
	"os"
	"strings"
	"syscall"

	"github.com/dengweiquan/altroot/internal/backup"
)

// unescapeMountpoint reverses /proc/mounts octal escaping.
func unescapeMountpoint(s string) string {
	s = strings.ReplaceAll(s, `\040`, " ")
	s = strings.ReplaceAll(s, `\011`, "\t")
	s = strings.ReplaceAll(s, `\012`, "\n")
	s = strings.ReplaceAll(s, `\\`, `\`)
	return s
}

// MountpointMounted reports whether path is currently a
// mountpoint (any filesystem, per /proc/mounts).
func MountpointMounted(path string) bool {
	raw, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		if unescapeMountpoint(fields[1]) == path {
			return true
		}
	}
	return false
}

// procIsAltMount reports whether pid looks like an altmount
// process (comm or cmdline mentions altmount).
func procIsAltMount(pid int) bool {
	commPath := "/proc/" + itoa(pid) + "/comm"
	if raw, err := os.ReadFile(commPath); err == nil {
		if strings.Contains(strings.TrimSpace(string(raw)), "altmount") {
			return true
		}
	}
	cmdPath := "/proc/" + itoa(pid) + "/cmdline"
	if raw, err := os.ReadFile(cmdPath); err == nil {
		// cmdline is NUL-separated argv; altmount appears
		// in argv[0].
		for _, arg := range strings.Split(string(raw), "\x00") {
			if strings.Contains(arg, "altmount") {
				return true
			}
		}
	}
	return false
}

// itoa is strconv.Itoa without importing strconv here.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// PinStatus is a pin's liveness verdict.
type PinStatus int

const (
	// PinActive: the owning process is alive and looks
	// like altmount, or its liveness cannot be verified
	// (EPERM): the mount must be treated as live.
	PinActive PinStatus = iota
	// PinLingering: the owner is gone or unrecognizable but
	// the mountpoint is still mounted. No live reader can
	// exist when the owner is certainly dead, yet a
	// renamed daemon binary could hide behind a recycled
	// pid, so release refuses until the mountpoint is
	// cleaned up (plain umount) or --force is given.
	PinLingering
	// PinStale: the mount is certainly gone and the pin
	// may be released.
	PinStale
)

// PinState classifies a pin. The decision tree:
//   - owner pid alive and looks like altmount → Active.
//   - owner pid certainly dead (ESRCH) → Stale: a
//     lingering mountpoint is just a stale mount, and no
//     reader can exist without the daemon.
//   - owner pid alive but not altmount (recycled pid):
//     Stale when the mountpoint is gone, Lingering when
//     it is still mounted (a renamed daemon cannot be
//     told apart from a recycled pid by comm alone).
//   - owner pid unverifiable (EPERM) or missing with a
//     mounted mountpoint → Active/Lingering (conservative).
func PinState(p backup.MountPin) PinStatus {
	mounted := MountpointMounted(p.Mountpoint)
	if p.PID <= 0 {
		if mounted {
			return PinLingering
		}
		return PinStale
	}
	err := syscall.Kill(p.PID, 0)
	switch err {
	case nil:
		if procIsAltMount(p.PID) {
			return PinActive
		}
		if mounted {
			return PinLingering
		}
		return PinStale
	case syscall.ESRCH:
		return PinStale
	default:
		// EPERM and anything else: cannot verify, assume live.
		return PinActive
	}
}
