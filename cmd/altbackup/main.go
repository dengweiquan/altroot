// Command altbackup backs up individual files and directories
// to an altserver, deduplicated at chunk level: every file is
// split into content-defined chunks (internal/chunk), only the
// chunks the server's dedup pool for this client lacks are
// uploaded, and a
// manifest (internal/backup, format 2) ties the set together.
// The restore half is altrestore.
//
//	altbackup <name> <path...>   back up paths as file set <name>
//	altbackup list               list this client's file sets
//	altbackup files <name>       list a set's entries
//	altbackup rm <name>          delete a file set (chunks go to GC)
//
// Connection flags mirror altroot backup's exactly (--server,
// --token/ALTROOT_TOKEN, --pin, --insecure), as do the TLS
// fingerprint rules (internal/netcli).
package main

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/dengweiquan/altroot/internal/backup"
	"github.com/dengweiquan/altroot/internal/chunk"
	"github.com/dengweiquan/altroot/internal/filestore"
	"github.com/dengweiquan/altroot/internal/license"
	"github.com/dengweiquan/altroot/internal/netcli"
	"github.com/dengweiquan/altroot/internal/run"
)

const version = "1.11.0"

func usage() {
	if run.English {
		fmt.Print(`Usage: altbackup <name> <path...> [flags] | altbackup <command>
  <name> <path...>  Back up files/directories as file set <name>
                    (files are chunked; only chunks the server lacks
                    are uploaded — rerunning a backup is incremental)
  --exclude <pat>   Exclude paths matching <pat> (repeatable; matched
                    against the full path or any trailing portion)
  --no-compress     Store chunks uncompressed (default: per-chunk gzip)
  --force           Overwrite an existing set of the same name
Commands:
  list              List this client's file sets on the server
  files <name>      List a file set's entries
  snapshots <name>  List a set's snapshots (every backup keeps one;
                    the set name itself is the latest)
  rm <name>         Delete a file set (its chunks are GC'd later)
  rm <name>@<id>    Delete only that snapshot of the set
Connection (same as altroot backup):
  --server <url>    altserver address, e.g. https://host:8443 (required)
  --token <tok>     Access token (or env ALTROOT_TOKEN)
  --pin <sha256>    Pin the server certificate fingerprint
  --insecure        Do not verify the server certificate (not recommended)
  -y, --yes         Skip confirmations
  -h, --help        Show this help
  -V, --version     Show version

Note: a set literally named list/files/snapshots/rm cannot be created (the
words are reserved for the commands above).
`)
		return
	}
	fmt.Print(`用法: altbackup <集名> <路径...> [选项] | altbackup <子命令>
  <集名> <路径...>  把文件/目录备份为文件集（内容分块，只上传服务器
                    缺的块；重复备份同一集即增量备份）
  --exclude <模式>  排除匹配的路径（可重复；按完整路径或任一尾部匹配）
  --no-compress     块不压缩存储（默认逐块 gzip）
  --force           覆盖同名文件集
子命令:
  list              列出本客户端在服务器上的文件集
  files <集名>      列出文件集内的条目
  snapshots <集名>  列出集的全部快照（每次备份留一份，集名即最新）
  rm <集名>         删除文件集（其块由服务器 gc 回收）
  rm <集名>@<快照>  只删该集的这一个快照
连接（与 altroot backup 完全一致）:
  --server <url>    altserver 地址，如 https://host:8443（必填）
  --token <令牌>    访问令牌（或环境变量 ALTROOT_TOKEN）
  --pin <sha256>    钉住服务器证书指纹
  --insecure        不校验服务器证书（不建议）
  -y, --yes         跳过二次确认
  -h, --help        显示本帮助
  -V, --version     显示版本

注: 集名不能用 list/files/snapshots/rm（保留给子命令）。
`)
}

type flags struct {
	server, token, pin string
	insecure, yes      bool
	force, noCompress  bool
	excludes           []string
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
		case "--exclude":
			f.excludes = append(f.excludes, next(&i, "--exclude"))
		case "--insecure":
			f.insecure = true
		case "--force":
			f.force = true
		case "--no-compress":
			f.noCompress = true
		case "-y", "--yes":
			f.yes = true
		case "-h", "--help":
			usage()
			os.Exit(0)
		case "-V", "--version":
			run.PrintVersion("altbackup", version)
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

// dial applies the shared connection rules (token required,
// from flag or ALTROOT_TOKEN).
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

func main() {
	run.InitLog("/var/log/altbackup.log")
	f := parseFlags(os.Args[1:])
	if len(f.pos) == 0 {
		usage()
		os.Exit(1)
	}
	switch f.pos[0] {
	case "list":
		cmdList(f)
	case "files":
		if len(f.pos) != 2 {
			run.Die("用法: altbackup files <集名>")
		}
		cmdFiles(f, f.pos[1])
	case "snapshots":
		if len(f.pos) != 2 {
			run.Die("用法: altbackup snapshots <集名>")
		}
		cmdSnapshots(f, f.pos[1])
	case "rm":
		if len(f.pos) != 2 {
			run.Die("用法: altbackup rm <集名> 或 altbackup rm <集名>@<快照 ID>")
		}
		cmdRm(f, f.pos[1])
	default:
		if len(f.pos) < 2 {
			run.Die("用法: altbackup <集名> <路径...>（用 -h 看帮助）")
		}
		cmdBackup(f, f.pos[0], f.pos[1:])
	}
}

func cmdList(f flags) {
	cli := f.dial()
	list, err := cli.ListFilesets()
	if err != nil {
		run.Die("获取文件集列表失败: %v", err)
	}
	if len(list) == 0 {
		fmt.Println(run.Tr("服务器上暂无文件集"))
		return
	}
	hasOwner := false
	for _, s := range list {
		if s.Owner != "" {
			hasOwner = true
		}
	}
	if hasOwner {
		fmt.Printf("%-28s %-16s %-22s %8s %12s %12s  %s\n", "名称", "主机", "创建时间", "条目", "逻辑大小", "实际占用", "归属")
	} else {
		fmt.Printf("%-28s %-16s %-22s %8s %12s %12s\n", "名称", "主机", "创建时间", "条目", "逻辑大小", "实际占用")
	}
	for _, s := range list {
		if hasOwner {
			fmt.Printf("%-28s %-16s %-22s %8d %12s %12s  %s\n",
				s.Name, s.Hostname, s.CreatedAt, s.Files,
				run.HumanBytes(s.TotalSize), run.HumanBytes(s.StoredSize), s.Owner)
		} else {
			fmt.Printf("%-28s %-16s %-22s %8d %12s %12s\n",
				s.Name, s.Hostname, s.CreatedAt, s.Files,
				run.HumanBytes(s.TotalSize), run.HumanBytes(s.StoredSize))
		}
	}
}

func cmdFiles(f flags, name string) {
	if !backup.ValidName(name) {
		run.Die("文件集名不合法: %q", name)
	}
	cli := f.dial()
	m, err := cli.GetFileset(name, false, "")
	if err != nil {
		run.Die("获取文件集 %q 失败: %v", name, err)
	}
	for _, e := range m.Files {
		switch e.Type {
		case backup.FileKindDir:
			fmt.Printf("d %-12s %s/\n", "-", e.Path)
		case backup.FileKindSymlink:
			fmt.Printf("l %-12s %s -> %s\n", "-", e.Path, e.Link)
		default:
			fmt.Printf("- %-12s %s\n", run.HumanBytes(e.Size), e.Path)
		}
	}
	fmt.Printf(run.Tr("共 %d 个条目，逻辑大小 %s")+"\n", len(m.Files), run.HumanBytes(m.LogicalSize()))
}

func cmdSnapshots(f flags, name string) {
	if !backup.ValidName(name) {
		run.Die("文件集名不合法: %q", name)
	}
	cli := f.dial()
	snaps, err := cli.ListFilesetSnapshots(name)
	if err != nil {
		run.Die("获取文件集 %q 的快照列表失败: %v", name, err)
	}
	fmt.Printf(run.Tr("文件集 %q 的快照（共 %d 个；* 为最新）:")+"\n", name, len(snaps))
	fmt.Printf("%-18s %-22s %8s %12s %12s\n", "快照 ID", "创建时间", "条目", "逻辑大小", "实际占用")
	for _, sn := range snaps {
		mark := ""
		if sn.Latest {
			mark = " *"
		}
		fmt.Printf("%-18s %-22s %8d %12s %12s%s\n",
			sn.Snapshot, sn.CreatedAt, sn.Files,
			run.HumanBytes(sn.TotalSize), run.HumanBytes(sn.StoredSize), mark)
	}
}

func cmdRm(f flags, nameArg string) {
	// rm <name>@<snapshot> deletes a single snapshot; the set
	// name itself never contains @ (ValidName forbids it), so
	// the split is unambiguous.
	name, snap, hasSnap := strings.Cut(nameArg, "@")
	if !backup.ValidName(name) {
		run.Die("文件集名不合法: %q", name)
	}
	if hasSnap && !backup.ValidSnapshotID(snap) {
		run.Die("快照 ID 不合法: %q", snap)
	}
	cli := f.dial()
	if hasSnap {
		if !f.yes && !run.Confirm("ALTROOT_YES", fmt.Sprintf(run.Tr("删除服务器上文件集 %q 的快照 %q？（其余快照保留）"), name, snap)) {
			run.Die("已取消")
		}
		if err := cli.DeleteFilesetSnapshot(name, snap); err != nil {
			run.Die("删除快照失败: %v", err)
		}
		fmt.Printf(run.Tr("已删除文件集 %q 的快照 %q")+"\n", name, snap)
		return
	}
	if !f.yes && !run.Confirm("ALTROOT_YES", fmt.Sprintf(run.Tr("删除服务器上的文件集 %q？（块由 gc 回收）"), name)) {
		run.Die("已取消")
	}
	if err := cli.DeleteFileset(name); err != nil {
		run.Die("删除失败: %v", err)
	}
	fmt.Printf(run.Tr("已删除文件集 %q")+"\n", name)
}

func cmdBackup(f flags, name string, paths []string) {
	enforceLicense(license.OpProducing)
	if !backup.ValidName(name) {
		run.Die("文件集名不合法: %q（只允许字母数字与 . _ -，且不含 ..）", name)
	}
	cli := f.dial()
	host, _ := os.Hostname()
	params := chunk.DefaultParams()
	m, skipped, err := filestore.Scan(paths, f.excludes, name, host, "altbackup", version, params)
	if err != nil {
		run.Die("扫描路径失败: %v", err)
	}
	m.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	for _, sk := range skipped {
		run.Info("跳过非常规文件（设备/管道/套接字）: %s", sk)
	}
	unique := m.UniqueChunks()
	hashes := make([]string, len(unique))
	rawByHash := map[string]int64{}
	for i, c := range unique {
		hashes[i] = c.Hash
		rawByHash[c.Hash] = int64(c.Size)
	}
	missingList, err := cli.ProbeMissing(hashes)
	if err != nil {
		run.Die("向服务器查询缺失块失败: %v", err)
	}
	missing := map[string]bool{}
	var hitBytes int64
	for _, c := range unique {
		hitBytes += int64(c.Size)
	}
	for _, h := range missingList {
		missing[h] = true
		hitBytes -= rawByHash[h]
	}
	if !f.yes && !run.Confirm("ALTROOT_YES", fmt.Sprintf(run.Tr("把 %d 个条目备份为文件集 %q 并上传？"), len(m.Files), name)) {
		run.Die("已取消")
	}
	start := time.Now()
	var uploadedStored int64
	put := func(hash string, stored []byte, compressed bool) (int64, error) {
		sz, err := cli.PutChunk(hash, stored, compressed)
		if err == nil {
			uploadedStored += sz
		}
		return sz, err
	}
	for i := range m.Files {
		e := &m.Files[i]
		if e.Type != backup.FileKindFile || len(e.Chunks) == 0 {
			continue
		}
		if err := filestore.UploadChunks(e, missing, !f.noCompress, params, put); err != nil {
			run.Die("%v（文件集未提交，可重跑）", err)
		}
	}
	if len(missing) > 0 {
		// Every unique chunk was either already present or in
		// some file's chunk list; leftovers mean the scan raced
		// a changing tree (UploadChunks already errors on that)
		// or a bug — refuse to commit an incomplete set.
		run.Die("仍有 %d 个块未上传，文件集未提交", len(missing))
	}
	if err := m.Validate(); err != nil {
		run.Die("清单自检失败: %v", err)
	}
	if err := cli.CommitFileset(m, f.force); err != nil {
		run.Die("服务器提交文件集失败: %v", err)
	}
	fmt.Printf(run.Tr("文件集 %q 备份完成：%d 个条目，用时 %s")+"\n",
		name, len(m.Files), time.Since(start).Round(time.Second))
	fmt.Printf(run.Tr("  逻辑大小：%s")+"\n", run.HumanBytes(m.LogicalSize()))
	fmt.Printf(run.Tr("  命中已有块：%s（去重，未上传）")+"\n", run.HumanBytes(hitBytes))
	fmt.Printf(run.Tr("  新增存储：%s（本次上传的块，压缩后）")+"\n", run.HumanBytes(uploadedStored))
}
