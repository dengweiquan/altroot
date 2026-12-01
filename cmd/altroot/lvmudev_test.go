package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// fakeUdevEnv builds a tempdir pair standing in for /run/udev and
// /proc and returns their paths. runDir=false leaves the udev dir
// nonexistent (the stock rescue-initramfs shape); procs maps PID ->
// comm contents.
func fakeUdevEnv(t *testing.T, runDir, control bool, procs map[string]string) (string, string) {
	t.Helper()
	root := t.TempDir()
	runUdev := filepath.Join(root, "run", "udev")
	if runDir {
		if err := os.MkdirAll(runUdev, 0o755); err != nil {
			t.Fatal(err)
		}
		if control {
			if err := os.WriteFile(filepath.Join(runUdev, "control"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	proc := filepath.Join(root, "proc")
	if err := os.MkdirAll(proc, 0o755); err != nil {
		t.Fatal(err)
	}
	// A non-PID entry, like the real /proc has, must be ignored.
	if err := os.WriteFile(filepath.Join(proc, "meminfo"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for pid, comm := range procs {
		dir := filepath.Join(proc, pid)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "comm"), []byte(comm+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return runUdev, proc
}

func TestUdevPresent(t *testing.T) {
	cases := []struct {
		name            string
		runDir, control bool
		procs           map[string]string
		want            bool
	}{
		{"rescue shape: nothing at all", false, false, map[string]string{"1": "init", "7": "sh"}, false},
		{"control socket", true, true, nil, true},
		{"run dir only (daemon ran, socket gone)", true, false, nil, true},
		{"systemd-udevd process only", false, false, map[string]string{"321": "systemd-udevd"}, true},
		{"bare udevd process only", false, false, map[string]string{"99": "udevd"}, true},
		{"unrelated processes only", false, false, map[string]string{"1": "systemd", "2": "bash"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			runUdev, proc := fakeUdevEnv(t, c.runDir, c.control, c.procs)
			if got := udevPresent(realUdevSignals, runUdev, proc); got != c.want {
				t.Errorf("udevPresent = %v, want %v", got, c.want)
			}
		})
	}
	// A /proc that cannot be listed at all is not evidence of a
	// daemon: verdict stays "absent" (the safe direction is via the
	// /run signals, which a real udev system always has).
	runUdev, _ := fakeUdevEnv(t, false, false, nil)
	if udevPresent(realUdevSignals, runUdev, filepath.Join(t.TempDir(), "nope")) {
		t.Error("udevPresent with unlistable /proc = true, want false")
	}
}

func TestNoUdevOverride(t *testing.T) {
	withUdevRun, withUdevProc := fakeUdevEnv(t, true, true, nil)
	withoutRun, withoutProc := fakeUdevEnv(t, false, false, nil)
	env := func(v string) func(string) string {
		return func(string) string { return v }
	}
	cases := []struct {
		name     string
		envVal   string
		run, prc string
		want     bool
	}{
		{"force on beats present signals", "1", withUdevRun, withUdevProc, true},
		{"force off beats absent signals", "0", withoutRun, withoutProc, false},
		{"auto with udev", "", withUdevRun, withUdevProc, false},
		{"auto without udev", "", withoutRun, withoutProc, true},
		{"unrecognised value falls back to auto", "yes", withoutRun, withoutProc, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := noUdev(env(c.envVal), realUdevSignals, c.run, c.prc); got != c.want {
				t.Errorf("noUdev(%q) = %v, want %v", c.envVal, got, c.want)
			}
		})
	}
}

func TestLvmArgsInjection(t *testing.T) {
	orig := []string{"-y", "-W", "y", "-L", "10G", "-n", "root", "vg0"}
	// Every write/activation command altroot actually calls (plus
	// lvchange, the remaining activation verb) must be eligible.
	for _, cmd := range []string{"pvcreate", "vgcreate", "lvcreate", "vgchange", "lvchange", "vgremove", "lvremove"} {
		got := lvmArgs(cmd, true, orig)
		want := append([]string{"--config", lvmNoUdevConfig}, orig...)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: lvmArgs = %v, want %v", cmd, got, want)
		}
		// The override must lead the vector (position 0/1), ahead of
		// every command option.
		if got[0] != "--config" || got[1] != lvmNoUdevConfig {
			t.Errorf("%s: override not at head: %v", cmd, got)
		}
	}
	// The caller's slice must come through injection unmodified.
	if !reflect.DeepEqual(orig, []string{"-y", "-W", "y", "-L", "10G", "-n", "root", "vg0"}) {
		t.Errorf("input slice mutated by injection: %v", orig)
	}
}

func TestLvmArgsUnchanged(t *testing.T) {
	orig := []string{"--noheadings", "-o", "lv_path", "vg0/root"}
	// Udev present: even write commands pass through untouched —
	// this is the feature's safety bottom line.
	for _, cmd := range []string{"lvcreate", "vgchange", "pvcreate"} {
		if got := lvmArgs(cmd, false, orig); !reflect.DeepEqual(got, orig) {
			t.Errorf("%s with udev present: lvmArgs = %v, want unchanged %v", cmd, got, orig)
		}
	}
	// No udev, but not a write command (reports and non-LVM tools):
	// never injected.
	for _, cmd := range []string{"lvs", "vgs", "pvs", "lvdisplay", "vgdisplay", "pvscan", "mkswap", "udevadm", "dmsetup"} {
		if got := lvmArgs(cmd, true, orig); !reflect.DeepEqual(got, orig) {
			t.Errorf("%s with no udev: lvmArgs = %v, want unchanged %v", cmd, got, orig)
		}
	}
}

func TestLvmNoUdevConfigString(t *testing.T) {
	// Pin the exact payload: it is lvm.conf syntax for the
	// activation section, mirroring what contrib/pxe writes into
	// the rescue image's lvm.conf.
	if lvmNoUdevConfig != "activation { udev_sync = 0 udev_rules = 0 }" {
		t.Errorf("lvmNoUdevConfig = %q", lvmNoUdevConfig)
	}
}
