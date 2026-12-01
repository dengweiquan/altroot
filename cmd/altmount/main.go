// Command altmount mounts an altserver backup set snapshot
// read-only on the server host itself: standard tools can
// inspect it and single files can be copied out, without
// restoring a whole volume.
//
// altmount is a local administrator tool. It reads the server
// data directory directly (it is not a network client), it
// never modifies backup data, and its read path is not subject
// to the producing license gate: mounting and reading are
// read-only operations, like restore.
//
// Mounting pins the snapshot first (see internal/backup's pin
// protocol): while a mount is up, the server refuses to delete
// the snapshot, retention skips it with a recorded reason, and
// chunk GC counts its chunks as live. The pin is released only
// after the FUSE session has fully ended and every in-flight
// read has drained — a lazy unmount detaches the mountpoint
// but does not release the pin. A pin left behind by a killed
// altmount is stale; `altmount pins` lists pins and
// `altmount release` removes one (refusing live ones unless
// --force is given).
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/dengweiquan/altroot/internal/altmount"
	"github.com/dengweiquan/altroot/internal/backup"
)

// version is the tool version. It is set to the in-development
// 1.10.0 line; the release process finalizes it (like the
// other tools' version constants) at release time.
const version = "1.11.0"

const defaultDataDir = "/var/lib/altrootserver"

func usage() {
	fmt.Print(`用法: altmount <命令> [选项]

  altmount mount <集名>[@快照] <挂载点> [--data 目录] [--type sys|fs]
             [--volume 卷名] [--cache-mb MB]
      只读挂载一个备份集快照。缺省挂整个集的最新快照，每卷一个子目录
      （lv-root/、boot/、esp/）；--volume 只挂单个卷。挂载期间快照受
      保护：服务器拒绝删除它，保留策略跳过它，GC 不回收它的块。
      挂载在前台运行，Ctrl+C 或 SIGTERM 干净卸载并释放保护。

  altmount prepare <集名>[@快照] [--data 目录] [--type sys|fs] [--volume 卷名]
      显式生成挂载索引（全卷扫描，写入快照目录旁的缓存）。没有目录
      索引、或索引不可靠时，mount 会拒绝并提示先跑本命令；文件集
      不需要预生成索引。

  altmount pins [--data 目录]
      列出全部挂载保护 pin（活动/残留状态）。

  altmount release <pin-id> [--data 目录] [--force]
      手动释放一个 pin（用于 kill -9 等残留场景）。活动的 pin 缺省
      拒绝释放，--force 可强制。

  altmount -V | --version    显示版本
  altmount -h | --help       显示本帮助

说明：
  - 只挂服务器数据目录中的集/快照；挂载只读（ro,nodev,nosuid,noexec），
    仅挂载者可见（不开 allow_other），全部修改按只读拒绝。
  - v1 不拼可 chroot 的完整根目录；符号链接目标保持原文。
  - 整流 gzip 卷（本地/blob 模式）没有随机访问索引，v1 明确拒绝挂载。
  - 挂载可读不等于元数据可完整还原：ACL/xattr 不通过挂载呈现，
    用 rsync -aHAX 从挂载点拷贝不能承诺完整还原全部元数据。
`)
}

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	args := os.Args[1:]
	if len(args) == 0 {
		usage()
		os.Exit(2)
	}
	switch args[0] {
	case "-h", "--help", "help":
		usage()
	case "-V", "--version":
		fmt.Printf("altmount %s\n", version)
	case "mount":
		mountCmd(args[1:])
	case "prepare":
		prepareCmd(args[1:])
	case "pins":
		pinsCmd(args[1:])
	case "release":
		releaseCmd(args[1:])
	default:
		fmt.Fprintf(os.Stderr, "未知命令 %q（用 -h 看帮助）\n", args[0])
		os.Exit(2)
	}
}

// splitSet parses "name[@snapshot]".
func splitSet(s string) (name, snapshot string, err error) {
	if s == "" {
		return "", "", fmt.Errorf("集名不能为空")
	}
	if i := strings.Index(s, "@"); i >= 0 {
		name, snapshot = s[:i], s[i+1:]
	} else {
		name = s
	}
	if name == "" {
		return "", "", fmt.Errorf("集名不能为空")
	}
	return name, snapshot, nil
}

// alreadyMounted reports whether mountpoint is already a
// mountpoint (per /proc/mounts).
func alreadyMounted(mountpoint string) bool {
	return altmount.MountpointMounted(mountpoint)
}

func mountCmd(args []string) {
	fs := flag.NewFlagSet("mount", flag.ExitOnError)
	data := fs.String("data", defaultDataDir, "服务器数据目录")
	kind := fs.String("type", "", "集类型：sys（整盘）| fs（文件集），缺省自动判断")
	volume := fs.String("volume", "", "只挂单个卷（lv-root、boot、esp 或 payload 文件名）")
	cacheMB := fs.Int("cache-mb", 64, "解压块缓存上限（MiB）")
	flagArgs, rest := splitArgs(args, map[string]bool{"h": true, "help": true})
	_ = fs.Parse(flagArgs)
	if len(rest) != 2 {
		fmt.Fprintln(os.Stderr, "用法: altmount mount <集名>[@快照] <挂载点> [选项]")
		os.Exit(2)
	}
	name, snapshot, err := splitSet(rest[0])
	if err != nil {
		fatal(err)
	}
	mountpoint, err := filepath.Abs(rest[1])
	if err != nil {
		fatal(err)
	}
	if *cacheMB < 1 || *cacheMB > 4096 {
		fatal(fmt.Errorf("--cache-mb 须在 1..4096 之间"))
	}
	runMount(*data, name, snapshot, *kind, *volume, mountpoint, int64(*cacheMB)<<20)
}

func runMount(data, name, snapshot, kind, volume, mountpoint string, cacheBytes int64) {
	logf := func(format string, args ...any) {
		log.Printf(format, args...)
	}
	// Mountpoint checks.
	fi, err := os.Stat(mountpoint)
	if err != nil {
		fatal(fmt.Errorf("挂载点不可用: %v", err))
	}
	if !fi.IsDir() {
		fatal(fmt.Errorf("挂载点不是目录: %s", mountpoint))
	}
	if alreadyMounted(mountpoint) {
		fatal(fmt.Errorf("挂载点 %s 上已有文件系统，请先卸载或换个目录", mountpoint))
	}
	if entries, _ := os.ReadDir(mountpoint); len(entries) > 0 {
		log.Printf("警告：挂载点 %s 非空，挂载后原内容将被遮挡", mountpoint)
	}
	if _, err := os.Stat("/dev/fuse"); err != nil {
		fatal(fmt.Errorf("本机无 /dev/fuse，无法挂载（需要 FUSE 内核支持与挂载权限）: %v", err))
	}

	// Resolve to a fixed snapshot ID, then pin it, then read.
	rs, err := altmount.ResolveSet(data, name, snapshot, kind)
	if err != nil {
		fatal(err)
	}
	pin := backup.NewMountPin(rs.Kind, rs.Set, rs.Snapshot, mountpoint, os.Getpid())
	if err := backup.WritePin(data, pin); err != nil {
		fatal(fmt.Errorf("取挂载保护失败: %v", err))
	}
	releasePin := func() {
		if err := backup.RemovePin(data, pin.ID); err != nil {
			log.Printf("释放 pin 失败（请用 altmount release %s 手工释放）: %v", pin.ID, err)
		}
	}

	store := altmount.NewChunkStore(data)
	cache := altmount.NewBlockCache(cacheBytes, 0)
	metrics := &altmount.Metrics{}

	var volTrees map[string]*altmount.Node
	var single string
	nextIno := uint64(2)
	if rs.Kind == "fs" {
		if volume != "" {
			releasePin()
			fatal(fmt.Errorf("文件集没有卷的概念，--volume 只适用于整盘集"))
		}
		idx, _, err := altmount.LoadFsIndex(data, rs)
		if err != nil {
			releasePin()
			fatal(err)
		}
		tree, err := altmount.BuildVolumeTree(idx, func(ie *altmount.IndexEntry) (altmount.FileContent, error) {
			return altmount.NewFsContent(store, cache, ie.Chunks, ie.Size, metrics), nil
		}, &nextIno)
		if err != nil {
			releasePin()
			fatal(fmt.Errorf("建文件集视图失败: %v", err))
		}
		// File sets attach directly under the mount root
		// (no per-volume subdirs): use the single-tree path.
		volTrees = map[string]*altmount.Node{"fs": tree}
		single = "fs"
	} else {
		vols, err := altmount.LoadSysVolumes(data, rs, store, cache, metrics, logf, volume)
		if err != nil {
			releasePin()
			fatal(err)
		}
		if volume != "" {
			v, err := altmount.MatchVolume(vols, volume)
			if err != nil {
				releasePin()
				fatal(err)
			}
			vols = []*altmount.Volume{v}
			single = v.Display
		}
		volTrees = map[string]*altmount.Node{}
		for _, v := range vols {
			stream := v.Stream
			tree, err := altmount.BuildVolumeTree(v.Index, func(ie *altmount.IndexEntry) (altmount.FileContent, error) {
				return altmount.NewCasContent(stream, ie.DataOff, ie.Fragments, ie.Size, metrics), nil
			}, &nextIno)
			if err != nil {
				releasePin()
				fatal(fmt.Errorf("卷 %s 建视图失败: %v", v.Display, err))
			}
			volTrees[v.Display] = tree
		}
	}

	root := altmount.AssembleMountRoot(volTrees, single)
	server, fuseFS, err := altmount.Mount(mountpoint, root, metrics, logf)
	if err != nil {
		releasePin()
		fatal(fmt.Errorf("挂载失败: %v", err))
	}
	log.Printf("已挂载 %s@%s 到 %s（pin %s，卸载后自动释放）", rs.Set, rs.Snapshot, mountpoint, pin.ID)

	// Clean unmount on signals; the session's true end
	// (server.Wait) is what releases the pin, so a lazy
	// unmount by another process also ends correctly.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		<-sigCh
		log.Printf("收到退出信号，正在卸载")
		server.Unmount()
	}()
	server.Wait()

	// Drain in-flight reads before releasing the pin: the
	// session has ended, but a read already dispatched must
	// finish first, or GC could sweep its chunks mid-read.
	drained := 0
	for fuseFS.InflightCount() > 0 {
		time.Sleep(100 * time.Millisecond)
		drained++
		if drained%100 == 0 {
			log.Printf("等待 %d 个在途读完成…", fuseFS.InflightCount())
		}
	}
	releasePin()
	log.Printf("已卸载 %s，pin 已释放。%s", mountpoint, metrics.String())
}

func prepareCmd(args []string) {
	fs := flag.NewFlagSet("prepare", flag.ExitOnError)
	data := fs.String("data", defaultDataDir, "服务器数据目录")
	kind := fs.String("type", "", "集类型：sys（整盘）| fs（文件集），缺省自动判断")
	volume := fs.String("volume", "", "只准备单个卷（lv-root、boot、esp 或 payload 文件名）")
	flagArgs, rest := splitArgs(args, map[string]bool{"h": true, "help": true})
	_ = fs.Parse(flagArgs)
	if len(rest) != 1 {
		fmt.Fprintln(os.Stderr, "用法: altmount prepare <集名>[@快照] [选项]")
		os.Exit(2)
	}
	name, snapshot, err := splitSet(rest[0])
	if err != nil {
		fatal(err)
	}
	rs, err := altmount.ResolveSet(*data, name, snapshot, *kind)
	if err != nil {
		fatal(err)
	}
	if rs.Kind == "fs" {
		fmt.Println("文件集不需要预生成索引（清单本身就是索引），无需 prepare")
		return
	}
	store := altmount.NewChunkStore(*data)
	cache := altmount.NewBlockCache(0, 0)
	metrics := &altmount.Metrics{}
	// Resolve the volume list from the manifest (prepare
	// builds by scan, so it needs no catalog).
	vols, err := altmount.PrepareSysVolumes(*data, rs, *volume, store, cache, metrics)
	if err != nil {
		fatal(err)
	}
	for _, v := range vols {
		if v.Sidecar == "" {
			fmt.Printf("卷 %s：索引已生成（%d 条目，未落盘：旧快照无快照目录）\n", v.Display, v.Entries)
		} else {
			fmt.Printf("卷 %s：索引已生成（%d 条目）-> %s\n", v.Display, v.Entries, v.Sidecar)
		}
	}
}

func pinsCmd(args []string) {
	fs := flag.NewFlagSet("pins", flag.ExitOnError)
	data := fs.String("data", defaultDataDir, "服务器数据目录")
	flagArgs, _ := splitArgs(args, map[string]bool{"h": true, "help": true})
	_ = fs.Parse(flagArgs)
	pins := backup.ListPins(*data)
	if len(pins) == 0 {
		fmt.Println("无挂载保护 pin")
		return
	}
	fmt.Printf("%-34s %-4s %-24s %-20s %-8s %-20s %s\n", "PIN", "类型", "集", "快照", "PID", "挂载点", "状态")
	for _, p := range pins {
		var status string
		switch altmount.PinState(p) {
		case altmount.PinStale:
			status = "残留（进程已不存在，可 release）"
		case altmount.PinLingering:
			status = "残留挂载点（进程已死或无法确认，须先 umount 再 release）"
		default:
			status = "活动"
		}
		fmt.Printf("%-34s %-4s %-24s %-20s %-8d %-20s %s\n",
			p.ID, p.Kind, p.Set, p.Snapshot, p.PID, p.Mountpoint, status)
	}
}

func releaseCmd(args []string) {
	fs := flag.NewFlagSet("release", flag.ExitOnError)
	data := fs.String("data", defaultDataDir, "服务器数据目录")
	force := fs.Bool("force", false, "强制释放活动的 pin")
	flagArgs, rest := splitArgs(args, map[string]bool{"h": true, "help": true, "force": true})
	_ = fs.Parse(flagArgs)
	if len(rest) != 1 {
		fmt.Fprintln(os.Stderr, "用法: altmount release <pin-id> [选项]")
		os.Exit(2)
	}
	id := rest[0]
	p, ok := backup.FindPin(*data, id)
	if !ok {
		fatal(fmt.Errorf("pin %q 不存在", id))
	}
	if !*force {
		switch altmount.PinState(p) {
		case altmount.PinActive:
			fatal(fmt.Errorf("pin %q 仍活动（进程 %d 在运行，挂载点 %s）；确认已失效请用 --force", id, p.PID, p.Mountpoint))
		case altmount.PinLingering:
			fatal(fmt.Errorf("pin %q 的挂载点 %s 仍存在（进程 %d 已死或无法确认）；请先 umount 该挂载点再 release，确认后也可用 --force", id, p.Mountpoint, p.PID))
		}
	}
	if err := backup.RemovePin(*data, id); err != nil {
		fatal(err)
	}
	fmt.Printf("pin %q 已释放（集 %s，快照 %s）\n", id, p.Set, p.Snapshot)
}

// splitArgs partitions a subcommand's arguments into flag
// tokens and positional tokens, so flags may appear before,
// between, or after positionals (Go's flag package stops
// at the first positional, which would reject the natural
// form `mount SET POINT --data DIR`). boolFlags names the
// flags that take no value (including -h/-help); every
// other flag consumes the following token unless it uses
// the --flag=value form.
func splitArgs(args []string, boolFlags map[string]bool) (flags, pos []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") || a == "-" {
			pos = append(pos, a)
			continue
		}
		flags = append(flags, a)
		name := strings.TrimLeft(a, "-")
		if idx := strings.Index(name, "="); idx >= 0 {
			continue
		}
		if !boolFlags[name] && i+1 < len(args) {
			i++
			flags = append(flags, args[i])
		}
	}
	return flags, pos
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "altmount:", err)
	os.Exit(1)
}
