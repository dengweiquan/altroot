// lvmudev.go: LVM write commands in environments without udev.
//
// PXE prototype finding 1 (docs/pxe-restore-prototype.md): in a
// rescue initramfs with no udev daemon, lvcreate aborts with
// "device not cleared" while verifying the new LV's device node —
// LVM defaults to udev_sync=1 and expects udev to create the node
// and report back. The shipped rescue image works around this in
// its own lvm.conf; this file gives altroot itself the same ability
// so clone/create/restore survive in ANY udev-less environment.
//
// When (and only when) the environment provably has no udev,
// write/activation LVM commands get
//
//	--config 'activation { udev_sync = 0 udev_rules = 0 }'
//
// prepended (lvm(8): --config takes a string in exactly lvm.conf
// syntax and overrides the file configuration; udev_sync and
// udev_rules both live in the activation section). When udev is
// present the argument list is passed through untouched, byte for
// byte — the pre-feature behaviour.

package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/dengweiquan/altroot/internal/run"
)

// lvmNoUdevConfig is the --config payload disabling udev
// synchronisation for one LVM invocation. Same format as lvm.conf:
// section { key = value ... }.
const lvmNoUdevConfig = "activation { udev_sync = 0 udev_rules = 0 }"

// noUdevEnv overrides detection when set: "1" forces the no-udev
// verdict (always inject), "0" forces udev-present (never inject);
// unset or any other value means auto-detect. It exists for rescue
// environments whose shape the heuristics misjudge and for tests.
const noUdevEnv = "ALTROOT_NO_UDEV"

// lvmWriteCmds is the set of LVM commands that create, modify or
// change the activation state of PVs/VGs/LVs. Only calls routed
// through lvmLive with one of these names are eligible for
// injection; report commands (lvs/vgs/pvs, *display, *scan) are
// deliberately absent and never get the override.
var lvmWriteCmds = map[string]bool{
	"pvchange": true, "pvcreate": true, "pvremove": true, "pvresize": true,
	"vgcreate": true, "vgchange": true, "vgremove": true, "vgextend": true,
	"vgreduce": true, "vgrename": true,
	"lvcreate": true, "lvchange": true, "lvremove": true, "lvextend": true,
	"lvreduce": true, "lvresize": true, "lvrename": true, "lvconvert": true,
}

// udevSignals abstracts the filesystem observations udevPresent
// makes, so tests can fake an environment. The zero value is not
// usable; use realUdevSignals outside tests.
type udevSignals struct {
	stat     func(name string) (os.FileInfo, error)
	readDir  func(name string) ([]os.DirEntry, error)
	readFile func(name string) ([]byte, error)
}

var realUdevSignals = udevSignals{stat: os.Stat, readDir: os.ReadDir, readFile: os.ReadFile}

// udevPresent reports whether a udev daemon appears to be on duty.
// It is deliberately conservative — ANY positive signal means
// "present" — because the failure asymmetry demands it: a false
// "present" verdict only keeps the status quo, while a false
// "absent" verdict would bypass udev synchronisation on a healthy
// system. "Absent" is concluded only when every signal is
// negative:
//
//   - /run/udev/control exists: systemd-udevd's control socket,
//     created when the daemon starts;
//   - /run/udev exists as a directory: created by systemd-udevd
//     (and eudev) at startup to hold the socket, queue and
//     database — a system where udev ever ran has it;
//   - a process named systemd-udevd or udevd appears in /proc
//     (covers daemons started with a non-/run runtime dir).
//
// A stock rescue initramfs has none of the three: no /run/udev at
// all and no daemon process.
func udevPresent(sig udevSignals, runUdevDir, procDir string) bool {
	if st, err := sig.stat(filepath.Join(runUdevDir, "control")); err == nil && !st.IsDir() {
		return true
	}
	if st, err := sig.stat(runUdevDir); err == nil && st.IsDir() {
		return true
	}
	entries, err := sig.readDir(procDir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		name := e.Name()
		if name == "" || name[0] < '0' || name[0] > '9' {
			continue // not a PID directory
		}
		comm, err := sig.readFile(filepath.Join(procDir, name, "comm"))
		if err != nil {
			continue // process vanished mid-scan; not evidence
		}
		switch strings.TrimSpace(string(comm)) {
		case "systemd-udevd", "udevd":
			return true
		}
	}
	return false
}

// noUdev resolves the effective verdict: environment override
// first, detection otherwise. Pure in its inputs so tests can drive
// every branch.
func noUdev(getenv func(string) string, sig udevSignals, runUdevDir, procDir string) bool {
	switch getenv(noUdevEnv) {
	case "1":
		return true
	case "0":
		return false
	}
	return !udevPresent(sig, runUdevDir, procDir)
}

var (
	noUdevOnce   sync.Once
	noUdevResult bool
	noticeOnce   sync.Once
)

// lvmNoUdev is the process-wide verdict, resolved once. Detection
// is cheap, but the environment cannot gain or lose a udev daemon
// mid-clone in any scenario altroot targets, and a stable verdict
// keeps every LVM call in a run consistent.
func lvmNoUdev() bool {
	noUdevOnce.Do(func() {
		noUdevResult = noUdev(os.Getenv, realUdevSignals, "/run/udev", "/proc")
	})
	return noUdevResult
}

// lvmArgs builds the argument vector for an LVM invocation. With
// inject=false, or for a command outside the write set, args is
// returned exactly as passed (same slice, same contents — the
// byte-for-byte pre-feature behaviour). With inject=true the
// --config pair is prepended into a fresh slice; the caller's
// slice is never modified.
func lvmArgs(name string, inject bool, args []string) []string {
	if !inject || !lvmWriteCmds[name] {
		return args
	}
	out := make([]string, 0, len(args)+2)
	out = append(out, "--config", lvmNoUdevConfig)
	return append(out, args...)
}

// lvmLive is run.Live for LVM write/activation commands. When udev
// is present it is indistinguishable from run.Live; when udev is
// absent it prepends the --config override and prints a one-time
// notice (once per process, not once per command).
func lvmLive(name string, args ...string) error {
	inject := lvmWriteCmds[name] && lvmNoUdev()
	if inject {
		noticeOnce.Do(func() {
			run.Info("未检测到 udev 守护进程：LVM 写操作附加 --config 禁用 udev 同步（udev_sync=0、udev_rules=0）")
		})
	}
	return run.Live(name, lvmArgs(name, inject, args)...)
}
