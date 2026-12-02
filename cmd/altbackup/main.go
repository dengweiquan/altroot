// Command altbackup backs up individual files and directories
// to an altserver, deduplicated at chunk level: every file is
// split into content-defined chunks (internal/chunk), only the
// chunks the server's dedup pool for this client lacks are
// uploaded, and a
// manifest (internal/backup, format 2) ties the set together.
// The restore half is altrestore.
package main

import (
	"fmt"
	"os"
	"time"

	"github.com/dengweiquan/altroot/internal/backup"
	"github.com/dengweiquan/altroot/internal/chunk"
	"github.com/dengweiquan/altroot/internal/cliopt"
	"github.com/dengweiquan/altroot/internal/filestore"
	"github.com/dengweiquan/altroot/internal/license"
	"github.com/dengweiquan/altroot/internal/netcli"
	"github.com/dengweiquan/altroot/internal/run"
)

const version = "1.12.0"

func usage() {
	fmt.Print(`Usage: altbackup -s URL -n NAME [-x PATTERN]... [-Cfiy] PATH...
  altbackup -s URL -l [-n NAME]
  altbackup -s URL -e -n NAME
  altbackup -s URL -r -n NAME [-S ID] [-y]
  -l lists sets, or snapshots with -n. -e lists entries. -r deletes.
  -x excludes paths; -C disables compression; -f replaces an existing set.
  -t TOKEN (or ALTROOT_TOKEN); -P SHA256 pins the certificate.
  -i allows HTTP or unverified TLS; -y skips confirmations.
  -n 指定文件集名；-l 列集或集快照；-e 列条目；-r 删除。
  -h, --help   Show help.  -V   Show version.
`)
}

type flags struct {
	server, token, pin string
	insecure, yes      bool
	force, noCompress  bool
	excludes           []string
}

var cliSpec = cliopt.Spec{Command: "altbackup", ShortHelp: true,
	Arity: map[rune]int{'h': 0, 'V': 0, 's': 1, 't': 1, 'P': 1, 'i': 0, 'y': 0, 'n': 1, 'S': 1, 'x': 1, 'C': 0, 'f': 0, 'l': 0, 'e': 0, 'r': 0}, Repeat: map[rune]bool{'x': true},
}

func fileArgs(argv []string) (cliopt.Result, error) {
	if len(argv) > 0 {
		if hint := map[string]string{"list": "-l", "snapshots": "-l -n NAME", "files": "-e -n NAME", "rm": "-r -n NAME [-S ID]"}[argv[0]]; hint != "" {
			return cliopt.Result{}, fmt.Errorf("use altbackup -s URL %s", hint)
		}
	}
	args, err := cliSpec.Scan(argv)
	if err != nil {
		return args, fmt.Errorf("%w; use altbackup -h for the new syntax", err)
	}
	return args, nil
}

// dial applies the shared connection rules (token required,
// from flag or ALTROOT_TOKEN).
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
			run.PrintVersion("altbackup", version)
		}
		return
	}
	value := func(r rune) string { s, _ := args.One(r); return s }
	f := flags{server: value('s'), token: value('t'), pin: value('P'), insecure: args.Has('i'), yes: args.Has('y') || os.Getenv("ALTROOT_YES") == "1"}
	name, snapshot := value('n'), value('S')
	actions := 0
	for _, r := range "ler" {
		if args.Has(r) {
			actions++
		}
	}
	if (name == "" && (!args.Has('l') || args.Has('n'))) || actions > 1 || (actions == 0 && len(args.Operands) == 0) || (actions > 0 && len(args.Operands) > 0) {
		run.Die("用法: altbackup -s URL -n NAME PATH...；列表、查看或删除请用 -h 查询新写法")
	}
	if actions > 0 && (args.Has('x') || args.Has('C') || args.Has('f')) {
		run.Die("-x、-C 和 -f 仅用于备份")
	}
	if args.Has('S') && (!args.Has('r') || !backup.ValidSnapshotID(snapshot)) {
		run.Die("-S 需要有效快照 ID，且仅用于 -r")
	}
	if name != "" && !backup.ValidName(name) {
		run.Die("文件集名不合法: %q", name)
	}
	if f.server == "" {
		run.Die("必须指定 -s URL")
	}
	run.InitLog("/var/log/altbackup.log")
	switch {
	case args.Has('l') && name == "":
		cmdList(f)
	case args.Has('l'):
		cmdSnapshots(f, name)
	case args.Has('e'):
		cmdFiles(f, name)
	case args.Has('r'):
		cmdRm(f, name, snapshot)
	default:
		f.force, f.noCompress, f.excludes = args.Has('f'), args.Has('C'), args.All('x')
		cmdBackup(f, name, args.Operands)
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

func cmdRm(f flags, name, snap string) {
	cli := f.dial()
	if snap != "" {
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
