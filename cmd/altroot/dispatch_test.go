package main

import (
	"reflect"
	"testing"
)

// The command restructure (clone / snapshot groups) lives in
// route/movedHint/parseCloneArgs precisely so the dispatch
// shape is testable without touching the system.

func TestRoute(t *testing.T) {
	cases := []struct {
		name string
		rest []string
		want target
	}{
		{"no args", nil, target{cmd: "usage"}},
		{"help short", []string{"-h"}, target{cmd: "help"}},
		{"help long", []string{"--help"}, target{cmd: "help"}},
		{"version", []string{"-V"}, target{cmd: "version"}},
		{"version long", []string{"--version"}, target{cmd: "version"}},

		{"clone bare", []string{"clone"}, target{cmd: "clone", args: []string{}}},
		{"clone with args", []string{"clone", "-t", "/dev/sdb", "--vg-name", "x"},
			target{cmd: "clone", args: []string{"-t", "/dev/sdb", "--vg-name", "x"}}},

		{"snapshot bare", []string{"snapshot"}, target{cmd: "usage"}},
		{"snapshot help", []string{"snapshot", "--help"}, target{cmd: "usage"}},
		{"snapshot unknown verb", []string{"snapshot", "bogus"},
			target{cmd: "snapshot", verb: "bogus", args: []string{}}},

		// Removed forms route to "moved" with the replacement
		// command line as the hint.
		{"moved device", []string{"/dev/sdb"},
			target{cmd: "moved", hint: "altroot clone -t /dev/sdb"}},
		{"moved device with flags", []string{"/dev/sdb", "--vg-name", "x"},
			target{cmd: "moved", hint: "altroot clone -t /dev/sdb --vg-name x"}},

		{"backup", []string{"backup", "--server", "u"},
			target{cmd: "backup", args: []string{"--server", "u"}}},
		{"backups", []string{"backups"}, target{cmd: "backups", args: []string{}}},
		{"rm-backup", []string{"rm-backup", "--name", "n"},
			target{cmd: "rm-backup", args: []string{"--name", "n"}}},
		{"restore", []string{"restore", "--name", "n", "/dev/sdc"},
			target{cmd: "restore", args: []string{"--name", "n", "/dev/sdc"}}},

		{"machine-id bare", []string{"machine-id"},
			target{cmd: "machine-id", args: []string{}}},
		{"machine-id show", []string{"machine-id", "show"},
			target{cmd: "machine-id", args: []string{"show"}}},
		{"machine-id rotate", []string{"machine-id", "rotate", "-y"},
			target{cmd: "machine-id", args: []string{"rotate", "-y"}}},

		{"unknown", []string{"frobnicate"}, target{cmd: "unknown", args: []string{"frobnicate"}}},
	}
	// Every snapshot verb routes under the group, bare and
	// with trailing arguments.
	for _, v := range snapshotVerbs {
		cases = append(cases,
			struct {
				name string
				rest []string
				want target
			}{"snapshot " + v, []string{"snapshot", v},
				target{cmd: "snapshot", verb: v, args: []string{}}},
			struct {
				name string
				rest []string
				want target
			}{"moved verb " + v, []string{v},
				target{cmd: "moved", hint: "altroot snapshot " + v}},
		)
	}
	cases = append(cases, struct {
		name string
		rest []string
		want target
	}{"snapshot create with flag", []string{"snapshot", "create", "--with-var"},
		target{cmd: "snapshot", verb: "create", args: []string{"--with-var"}}})
	cases = append(cases, struct {
		name string
		rest []string
		want target
	}{"moved verb with args", []string{"mount", "/mnt/x"},
		target{cmd: "moved", hint: "altroot snapshot mount /mnt/x"}})

	for _, c := range cases {
		got := route(c.rest)
		if got.cmd != c.want.cmd || got.verb != c.want.verb ||
			got.hint != c.want.hint || !reflect.DeepEqual(got.args, c.want.args) {
			t.Errorf("%s: route(%v) = %+v, want %+v", c.name, c.rest, got, c.want)
		}
	}
}

func TestMovedHintNewFormsNotMoved(t *testing.T) {
	for _, rest := range [][]string{
		{"clone", "/dev/sdb"},
		{"snapshot", "create"},
		{"backup"},
		{"-h"},
		{"clone"},
		{},
	} {
		if hint, ok := movedHint(rest); ok {
			t.Errorf("movedHint(%v) = %q, true; want not moved", rest, hint)
		}
	}
}

func TestParseCloneArgs(t *testing.T) {
	okCases := []struct {
		name string
		args []string
		want cloneArgs
	}{
		{"target only", []string{"-t", "/dev/sdb"},
			cloneArgs{target: "/dev/sdb", bootMode: "auto"}},
		{"target long flag", []string{"--target", "/dev/sdb"},
			cloneArgs{target: "/dev/sdb", bootMode: "auto"}},
		{"target long flag equals", []string{"--target=/dev/sdb"},
			cloneArgs{target: "/dev/sdb", bootMode: "auto"}},
		{"all flags", []string{"-t", "/dev/sdb", "--vg-name", "myvg", "--boot-mode=bios",
			"--lv-size", "home=600G", "--lv-size=root=30G"},
			cloneArgs{target: "/dev/sdb", newVG: "myvg", bootMode: "bios",
				lvSizes: []string{"home=600G", "root=30G"}}},
		{"flags before target", []string{"--vg-name", "myvg", "-t", "/dev/sdb"},
			cloneArgs{target: "/dev/sdb", newVG: "myvg", bootMode: "auto"}},
		{"boot mode uefi", []string{"-t", "/dev/nvme0n1", "--boot-mode=uefi"},
			cloneArgs{target: "/dev/nvme0n1", bootMode: "uefi"}},
	}
	for _, c := range okCases {
		got, err := parseCloneArgs(c.args)
		if err != nil {
			t.Errorf("%s: parseCloneArgs(%v) error %v", c.name, c.args, err)
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: parseCloneArgs(%v) = %+v, want %+v", c.name, c.args, got, c.want)
		}
	}

	errCases := []struct {
		name    string
		args    []string
		wantErr string // exact Error() string (Chinese source message)
	}{
		{"no args", nil, "clone 需要用 -t 指定目标盘，如 altroot clone -t /dev/sdX（用 -h 看帮助）"},
		{"flags but no target", []string{"--vg-name", "x"},
			"clone 需要用 -t 指定目标盘，如 altroot clone -t /dev/sdX（用 -h 看帮助）"},
		{"positional target", []string{"/dev/sdb"},
			"clone 的位置参数已取消：请改用 'altroot clone -t /dev/sdb'"},
		{"positional target with flags", []string{"/dev/sdb", "--vg-name", "x"},
			"clone 的位置参数已取消：请改用 'altroot clone -t /dev/sdb --vg-name x'"},
		{"positional after flags", []string{"--vg-name", "x", "/dev/sdb"},
			"clone 的位置参数已取消：请改用 'altroot clone -t /dev/sdb --vg-name x'"},
		{"target flag and positional", []string{"-t", "/dev/sdb", "/dev/sdc"},
			"clone 同时给了 -t 与位置参数 /dev/sdc，目标盘请只用 -t 指定"},
		{"non-device target", []string{"-t", "sdb"},
			"clone 的目标必须是磁盘设备路径（/dev/...），收到 sdb"},
		{"dangling -t", []string{"-t"}, "-t/--target 需要目标盘设备路径，如 -t /dev/sdb"},
		{"dangling --target", []string{"--target"}, "-t/--target 需要目标盘设备路径，如 -t /dev/sdb"},
		{"bad boot mode", []string{"-t", "/dev/sdb", "--boot-mode=x"},
			"--boot-mode 只能是 auto|uefi|bios（收到 \"x\"）"},
		{"unknown flag", []string{"-t", "/dev/sdb", "--bogus"}, "未知参数 --bogus"},
		{"dangling --vg-name", []string{"-t", "/dev/sdb", "--vg-name"}, "未知参数 --vg-name"},
		{"dangling --lv-size", []string{"-t", "/dev/sdb", "--lv-size"}, "未知参数 --lv-size"},
	}
	for _, c := range errCases {
		_, err := parseCloneArgs(c.args)
		if err == nil {
			t.Errorf("%s: parseCloneArgs(%v) succeeded, want error %q", c.name, c.args, c.wantErr)
			continue
		}
		if _, ok := err.(*parseError); !ok {
			t.Errorf("%s: error type %T, want *parseError", c.name, err)
		}
		if err.Error() != c.wantErr {
			t.Errorf("%s: error %q, want %q", c.name, err.Error(), c.wantErr)
		}
	}
}
