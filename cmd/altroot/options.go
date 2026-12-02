package main

import (
	"fmt"
	"strings"

	"github.com/dengweiquan/altroot/internal/backup"
	"github.com/dengweiquan/altroot/internal/cliopt"
)

var optSpec = cliopt.Spec{
	Command: "altroot", ShortHelp: true, Repeat: map[rune]bool{'L': true},
	Arity: map[rune]int{
		'c': 0, 'C': 0, 'U': 0, 'q': 0, 'm': 0, 'M': 0, 'a': 0, 'A': 0, 'x': 0, 'I': 0,
		'b': 0, 'l': 0, 'r': 0, 'R': 0, 'h': 0, 'V': 0, 'u': 0, 'w': 0,
		'g': 1, 'B': 1, 'L': 2, 's': 1, 'd': 1, 't': 1, 'P': 1, 'o': 1,
		'n': 1, 'S': 1, 'i': 0, 'f': 0, 'y': 0,
	},
}

type LVSize struct{ LV, Size string }

type Options struct {
	Op                                                             rune
	Help, Version, Sync, WithVar, Insecure, Force, Yes             bool
	Target, VG, Boot, Server, Dir, Token, Pin, Spool, Name, SnapID string
	LVs                                                            []LVSize
	Operands                                                       []string
}

var rootActions = map[rune]string{
	'h': "", 'V': "", 'c': "uygBL", 'C': "wy", 'U': "y", 'q': "", 'm': "", 'M': "",
	'a': "y", 'A': "y", 'x': "y", 'I': "", 'b': "sdtPionfy", 'l': "sdtPiny",
	'r': "sdtPinSy", 'R': "sdtPionSygBL",
}

// Parse validates the entire invocation before a command can touch system state.
func Parse(argv []string) (Options, error) {
	o := Options{Boot: "auto"}
	if len(argv) == 0 {
		o.Help = true
		return o, nil
	}
	if hint := rootLegacyHint(argv); hint != "" {
		return o, fmt.Errorf("旧写法已停用，请改用：altroot %s（用 -h 查看完整帮助）", hint)
	}
	a, err := optSpec.Scan(argv)
	if err != nil {
		return o, err
	}
	for _, opt := range a.Options {
		if _, ok := rootActions[opt.Rune]; ok {
			if o.Op != 0 {
				return o, fmt.Errorf("只能指定一个操作")
			}
			o.Op = opt.Rune
		}
	}
	if o.Op == 0 {
		return o, fmt.Errorf("缺少操作（用 -h 查看帮助）")
	}
	for _, opt := range a.Options {
		if opt.Rune != o.Op && !strings.ContainsRune(rootActions[o.Op], opt.Rune) {
			return o, fmt.Errorf("-%c 不接受选项 -%c", o.Op, opt.Rune)
		}
		for _, v := range opt.Values {
			if v == "" {
				return o, fmt.Errorf("-%c 的值不能为空", opt.Rune)
			}
		}
	}
	o.Operands = a.Operands
	switch o.Op {
	case 'c', 'R':
		if len(a.Operands) != 1 || !strings.HasPrefix(a.Operands[0], "/dev/") || a.Operands[0] == "/dev/" {
			return o, fmt.Errorf("-%c 需要一个目标盘设备路径（/dev/...），写在选项之后", o.Op)
		}
		o.Target = a.Operands[0]
	case 'm', 'M':
		if len(a.Operands) > 1 || len(a.Operands) == 1 && a.Operands[0] == "" {
			return o, fmt.Errorf("-%c 只接受一个可选的挂载目录", o.Op)
		}
	default:
		if len(a.Operands) != 0 {
			return o, fmt.Errorf("-%c 不接受位置参数", o.Op)
		}
	}
	for r, dest := range map[rune]*string{'g': &o.VG, 'B': &o.Boot, 's': &o.Server, 'd': &o.Dir, 't': &o.Token, 'P': &o.Pin, 'o': &o.Spool, 'n': &o.Name, 'S': &o.SnapID} {
		if v, ok := a.One(r); ok {
			*dest = v
		}
	}
	o.Help, o.Version = o.Op == 'h', o.Op == 'V'
	o.Sync, o.WithVar, o.Insecure, o.Force, o.Yes = a.Has('u'), a.Has('w'), a.Has('i'), a.Has('f'), a.Has('y')
	if o.Boot != "auto" && o.Boot != "uefi" && o.Boot != "bios" {
		return o, fmt.Errorf("-B 只能取 auto、uefi 或 bios")
	}
	if o.Sync && (a.Has('B') || a.Has('L')) {
		return o, fmt.Errorf("-cu 不接受 -B 或 -L")
	}
	var sizes []string
	for _, opt := range a.Options {
		if opt.Rune != 'L' {
			continue
		}
		if strings.Contains(opt.Values[0], "=") {
			return o, fmt.Errorf("用 -L LV SIZE 指定 LV 大小")
		}
		o.LVs = append(o.LVs, LVSize{opt.Values[0], opt.Values[1]})
		sizes = append(sizes, opt.Values[0]+"="+opt.Values[1])
	}
	if _, err := parseLVSizeFlags(sizes); err != nil {
		return o, err
	}
	if strings.ContainsRune("blrR", o.Op) {
		if (o.Server == "") == (o.Dir == "") {
			return o, fmt.Errorf("必须且只能指定 -s URL 或 -d DIR")
		}
		if o.Dir != "" && (a.Has('t') || a.Has('P') || a.Has('i') || a.Has('S') || o.Op == 'l' && a.Has('n')) {
			return o, fmt.Errorf("连接选项和集快照仅用于服务器模式（-s URL）")
		}
		if (a.Has('n') || o.Op == 'r' || o.Op == 'R') && !backup.ValidName(o.Name) {
			return o, fmt.Errorf("需要用 -n 指定有效的备份集名")
		}
		if a.Has('S') && !backup.ValidSnapshotID(o.SnapID) {
			return o, fmt.Errorf("-S 需要有效的快照 ID")
		}
	}
	return o, nil
}

// Migration hints are templates, not rewrites of user input: never echo credentials.
func rootLegacyHint(argv []string) string {
	switch argv[0] {
	case "clone":
		for _, arg := range argv[1:] {
			if arg == "--sync" {
				return "-cu [-g VG] DEV"
			}
		}
		return "-c [-g VG] [-B MODE] [-L LV SIZE] DEV"
	case "snapshot":
		if len(argv) > 1 {
			if hint := map[string]string{"create": "-C [-w]", "sync": "-U", "status": "-q", "mount": "-m [DIR]", "unmount": "-M [DIR]", "activate": "-a", "deactivate": "-A", "remove": "-x"}[argv[1]]; hint != "" {
				return hint
			}
		}
		return "-h"
	case "backup":
		return "-b {-s URL|-d DIR} [-n NAME]"
	case "backups":
		return "-l {-s URL|-d DIR} [-n NAME]"
	case "rm-backup":
		return "-r {-s URL|-d DIR} -n NAME [-S ID]"
	case "restore":
		return "-R {-s URL|-d DIR} -n NAME [-S ID] DEV"
	case "machine-id":
		return "-I"
	case "--version", "-version", "version":
		return "-V"
	case "help":
		return "-h"
	}
	if strings.HasPrefix(argv[0], "/dev/") {
		return "-c DEV"
	}
	return ""
}
