// Command altrestore restores individual files and directories
// from an altserver file set (created by altbackup) to local
// paths. The restore-side counterpart is deliberately ungated
// by licensing — like altroot restore, a restore must never be
// blocked by a licensing problem.
//
//	altrestore <name> [path-prefix...] [--to <dir>] [--overwrite]
//
// Placement policy: entries restore to their original absolute
// paths (or under --to). Existing files are SKIPPED by default
// and reported one by one; --overwrite replaces them. Every file
// is assembled from its chunks and verified against its
// whole-file SHA-256 before it lands.
package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/dengweiquan/altroot/internal/backup"
	"github.com/dengweiquan/altroot/internal/filestore"
	"github.com/dengweiquan/altroot/internal/netcli"
	"github.com/dengweiquan/altroot/internal/run"
)

const version = "1.11.0"

func usage() {
	if run.English {
		fmt.Print(`Usage: altrestore <name>[@<snapshot>] [path-prefix...] [flags]
  <name>            File set to restore from; append @<snapshot-id>
                    to restore that snapshot instead of the latest
                    (see: altbackup snapshots <name>)
  [path-prefix...]  Restore only entries under these original paths
                    (default: the whole set)
  --to <dir>        Rebase: restore under <dir> instead of the
                    original absolute paths
  --overwrite       Replace existing files (default: skip and report
                    every existing file, leaving it untouched)
Connection (same as altroot backup):
  --server <url>    altserver address, e.g. https://host:8443 (required)
  --token <tok>     Access token (or env ALTROOT_TOKEN)
  --pin <sha256>    Pin the server certificate fingerprint
  --insecure        Do not verify the server certificate (not recommended)
  -y, --yes         Skip confirmations
  -h, --help        Show this help
  -V, --version     Show version

Exit status is 0 only when nothing failed; the closing summary
always prints restored / skipped (already exists) / failed counts.
`)
		return
	}
	fmt.Print(`用法: altrestore <集名>[@<快照 ID>] [路径前缀...] [选项]
  <集名>            要恢复的文件集；加 @<快照 ID> 恢复该快照
                    而非最新（快照列表见 altbackup snapshots <集名>）
  [路径前缀...]     只恢复原路径在这些前缀下的条目（缺省恢复整集）
  --to <目录>       改根：恢复到 <目录> 之下，而非原始绝对路径
  --overwrite       覆盖已存在的文件（默认跳过并逐个报告，文件不动）
连接（与 altroot backup 完全一致）:
  --server <url>    altserver 地址，如 https://host:8443（必填）
  --token <令牌>    访问令牌（或环境变量 ALTROOT_TOKEN）
  --pin <sha256>    钉住服务器证书指纹
  --insecure        不校验服务器证书（不建议）
  -y, --yes         跳过二次确认
  -h, --help        显示本帮助
  -V, --version     显示版本

仅当没有失败项时退出码为 0；结束时总会打印
已恢复 / 跳过（已存在）/ 失败 三个计数。
`)
}

type flags struct {
	server, token, pin string
	insecure, yes      bool
	overwrite          bool
	to                 string
	pos                []string
}

func parseFlags(args []string) flags {
	var f flags
	next := func(i *int, flag string) string {
		if *i+1 >= len(args) {
			run.Die("%s 缺参数", flag)
		}
		*i++
		return args[*i]
	}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--server":
			f.server = next(&i, "--server")
		case "--token":
			f.token = next(&i, "--token")
		case "--pin":
			f.pin = next(&i, "--pin")
		case "--to":
			f.to = next(&i, "--to")
		case "--insecure":
			f.insecure = true
		case "--overwrite":
			f.overwrite = true
		case "-y", "--yes":
			f.yes = true
		case "-h", "--help":
			usage()
			os.Exit(0)
		case "-V", "--version":
			run.PrintVersion("altrestore", version)
			os.Exit(0)
		default:
			if strings.HasPrefix(args[i], "-") {
				run.Die("未知参数 %s（用 -h 看帮助）", args[i])
			}
			f.pos = append(f.pos, args[i])
		}
	}
	if f.yes || os.Getenv("ALTROOT_YES") == "1" {
		f.yes = true
	}
	return f
}

func (f flags) dial() *netcli.Client {
	if f.server == "" {
		run.Die("必须指定 --server（altserver 地址）")
	}
	tok := f.token
	if tok == "" {
		tok = os.Getenv("ALTROOT_TOKEN")
	}
	if tok == "" {
		run.Die("需要访问令牌：--token 或环境变量 ALTROOT_TOKEN")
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
	run.InitLog("/var/log/altrestore.log")
	f := parseFlags(os.Args[1:])
	if len(f.pos) == 0 {
		usage()
		os.Exit(1)
	}
	nameArg := f.pos[0]
	name, snapshot, hasSnap := strings.Cut(nameArg, "@")
	if !backup.ValidName(name) {
		run.Die("文件集名不合法: %q", name)
	}
	if hasSnap && !backup.ValidSnapshotID(snapshot) {
		run.Die("快照 ID 不合法: %q", snapshot)
	}
	prefixes := f.pos[1:]
	cli := f.dial()
	m, err := cli.GetFileset(name, true, snapshot)
	if err != nil {
		run.Die("获取文件集 %q 失败: %v", name, err)
	}
	if hasSnap {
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
