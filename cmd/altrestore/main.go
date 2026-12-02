// Command altrestore restores individual files and directories
// from an altserver file set (created by altbackup) to local
// paths. The restore-side counterpart is deliberately ungated
// by licensing — like altroot -R, a restore must never be
// blocked by a licensing problem.
//
//	altrestore -s URL -n NAME [-d DIR] [-w] [PREFIX...]
//
// Placement policy: entries restore to their original absolute
// paths (or under -d). Existing files are SKIPPED by default
// and reported one by one; -w replaces them. Every file
// is assembled from its chunks and verified against its
// whole-file SHA-256 before it lands.
package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/dengweiquan/altroot/internal/backup"
	"github.com/dengweiquan/altroot/internal/cliopt"
	"github.com/dengweiquan/altroot/internal/filestore"
	"github.com/dengweiquan/altroot/internal/netcli"
	"github.com/dengweiquan/altroot/internal/run"
)

const version = "1.12.0"

func usage() {
	fmt.Print(`Usage: altrestore -s URL -n NAME [-S ID] [-d DIR] [-wiy] [PREFIX...]
  -d restores under DIR. -w replaces existing files; otherwise they are skipped.
  -t TOKEN (or ALTROOT_TOKEN); -P SHA256 pins the certificate.
  -i allows HTTP or unverified TLS; -y skips confirmations.
  -n 指定文件集名；-S 选择快照；-d 改根；-w 允许覆盖。
  -h, --help   Show help.  -V   Show version.
`)
}

type flags struct {
	server, token, pin string
	insecure, yes      bool
	overwrite          bool
	to                 string
}

var cliSpec = cliopt.Spec{Command: "altrestore", ShortHelp: true,
	Arity: map[rune]int{'h': 0, 'V': 0, 's': 1, 't': 1, 'P': 1, 'i': 0, 'y': 0, 'n': 1, 'S': 1, 'd': 1, 'w': 0},
}

func fileArgs(argv []string) (cliopt.Result, error) {
	args, err := cliSpec.Scan(argv)
	if err != nil {
		return args, fmt.Errorf("%w; use altrestore -h for the new syntax", err)
	}
	return args, nil
}

func (f flags) dial() *netcli.Client {
	if f.server == "" {
		run.Die("必须指定 -s（altserver 地址）")
	}
	tok := f.token
	if tok == "" {
		tok = os.Getenv("ALTROOT_TOKEN")
	}
	if tok == "" {
		run.Die("需要访问令牌：-t 或环境变量 ALTROOT_TOKEN")
	}
	cli, err := netcli.Dial(f.server, tok, f.pin, f.insecure, f.yes)
	if err != nil {
		run.Die("%v", err)
	}
	return cli
}

// selected reports whether an entry path is under any of the
// given original-path prefixes (no prefixes = whole set).
func selected(path string, prefixes []string) bool {
	if len(prefixes) == 0 {
		return true
	}
	for _, p := range prefixes {
		p = strings.TrimSuffix(p, "/")
		if path == p || strings.HasPrefix(path, p+"/") {
			return true
		}
	}
	return false
}

func main() {
	args, err := fileArgs(os.Args[1:])
	if err != nil {
		run.Die("%v", err)
	}
	if args.Has('h') || args.Has('V') {
		if len(args.Options) != 1 || len(args.Operands) != 0 {
			run.Die("Use -h or -V on its own")
		}
		if args.Has('h') {
			usage()
		} else {
			run.PrintVersion("altrestore", version)
		}
		return
	}
	value := func(r rune) string { s, _ := args.One(r); return s }
	f := flags{server: value('s'), token: value('t'), pin: value('P'), insecure: args.Has('i'), yes: args.Has('y') || os.Getenv("ALTROOT_YES") == "1"}
	name, snapshot := value('n'), value('S')
	if name == "" {
		run.Die("用法: altrestore -s URL -n NAME [-S ID] [-d DIR] [PREFIX...]")
	}
	if !backup.ValidName(name) {
		run.Die("文件集名不合法: %q", name)
	}
	if args.Has('S') && !backup.ValidSnapshotID(snapshot) {
		run.Die("快照 ID 不合法: %q", snapshot)
	}
	f.to, f.overwrite = value('d'), args.Has('w')
	prefixes := args.Operands
	run.InitLog("/var/log/altrestore.log")
	cli := f.dial()
	m, err := cli.GetFileset(name, true, snapshot)
	if err != nil {
		run.Die("获取文件集 %q 失败: %v", name, err)
	}
	if snapshot != "" {
		fmt.Printf(run.Tr("恢复点：文件集 %s 的快照 %s（创建于 %s）")+"\n", name, snapshot, m.CreatedAt)
	}
	fetch := func(hash string) ([]byte, error) { return cli.GetChunk(hash) }
	var restored, skipped, failed int
	var dirs []backup.FileEntry
	for i := range m.Files {
		e := m.Files[i]
		if !selected(e.Path, prefixes) {
			continue
		}
		dst := filestore.Rebase(f.to, e.Path)
		switch e.Type {
		case backup.FileKindDir:
			if err := filestore.RestoreDir(dst, e); err != nil {
				fmt.Printf(run.Tr("失败：目录 %s: %v")+"\n", dst, err)
				failed++
			} else {
				dirs = append(dirs, e)
				restored++
			}
		case backup.FileKindSymlink:
			oc, err := filestore.RestoreSymlink(dst, e, f.overwrite)
			switch oc {
			case filestore.Restored:
				restored++
			case filestore.Skipped:
				skipped++
				fmt.Printf(run.Tr("跳过（已存在）: %s")+"\n", dst)
			default:
				failed++
				fmt.Printf(run.Tr("失败：%s: %v")+"\n", dst, err)
			}
		default:
			oc, err := filestore.RestoreFile(dst, e, f.overwrite, fetch)
			switch oc {
			case filestore.Restored:
				restored++
			case filestore.Skipped:
				skipped++
				fmt.Printf(run.Tr("跳过（已存在）: %s")+"\n", dst)
			default:
				failed++
				fmt.Printf(run.Tr("失败：%s: %v")+"\n", dst, err)
			}
		}
	}
	// Directory timestamps go on last, after their contents
	// landed (writing children bumps the parent's mtime).
	for _, e := range dirs {
		filestore.ApplyAttrs(filestore.Rebase(f.to, e.Path), e)
	}
	fmt.Printf(run.Tr("恢复完成：已恢复 %d / 跳过（已存在）%d / 失败 %d")+"\n", restored, skipped, failed)
	if failed > 0 {
		os.Exit(1)
	}
}
