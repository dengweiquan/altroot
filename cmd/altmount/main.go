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
// altmount is stale; `altmount -l` lists pins and
// `altmount -r` removes one (refusing live ones unless
// -f is given).
package main

import (
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/dengweiquan/altroot/internal/altmount"
	"github.com/dengweiquan/altroot/internal/backup"
	"github.com/dengweiquan/altroot/internal/cliopt"
)

// version is the tool version. It is set to the in-development
// 1.10.0 line; the release process finalizes it (like the
// other tools' version constants) at release time.
const version = "1.12.0"

const defaultDataDir = "/var/lib/altrootserver"

func usage() {
	fmt.Print(`用法:
  altmount -m -n NAME [-S ID] [-d DIR] [-T sys|fs] [-v VOL] [-c MB] MOUNTPOINT
  altmount -p -n NAME [-S ID] [-d DIR] [-T sys|fs] [-v VOL]
  altmount -l [-d DIR]
  altmount -r [-d DIR] [-f] PIN
  -h, --help   显示帮助；-V 显示版本。
  -m 只读挂载；-p 生成索引；-l 列出保护 pin；-r 释放 pin。
`)
}

var cliSpec = cliopt.Spec{Command: "altmount", ShortHelp: true, Arity: map[rune]int{'h': 0, 'V': 0, 'm': 0, 'p': 0, 'l': 0, 'r': 0, 'n': 1, 'S': 1, 'd': 1, 'T': 1, 'v': 1, 'c': 1, 'f': 0}}

func main() {
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	if len(os.Args) > 1 {
		if hint := map[string]string{"mount": "-m -n NAME MOUNTPOINT", "prepare": "-p -n NAME", "pins": "-l", "release": "-r PIN"}[os.Args[1]]; hint != "" {
			fatal(fmt.Errorf("use altmount %s", hint))
		}
	}
	args, err := cliSpec.Scan(os.Args[1:])
	if err != nil {
		fatal(err)
	}
	var action rune
	for _, r := range "hmplrV" {
		if args.Has(r) {
			if action != 0 {
				fatal(fmt.Errorf("只允许一个操作"))
			}
			action = r
		}
	}
	value := func(r rune) string { v, _ := args.One(r); return v }
	allowed := ""
	want := 0
	switch action {
	case 'h', 'V':
	case 'm':
		allowed = "nSdTvc"
		want = 1
	case 'p':
		allowed = "nSdTv"
	case 'l':
		allowed = "d"
	case 'r':
		allowed = "df"
		want = 1
	default:
		usage()
		os.Exit(2)
	}
	if len(args.Operands) != want || want == 1 && args.Operands[0] == "" {
		usage()
		os.Exit(2)
	}
	for _, opt := range args.Options {
		if opt.Rune == action {
			continue
		}
		ok := false
		for _, r := range allowed {
			if r == opt.Rune {
				ok = true
			}
		}
		if !ok {
			fatal(fmt.Errorf("选项 -%c 不适用于 -%c", opt.Rune, action))
		}
	}
	name, snapshot, kind, volume, data := value('n'), value('S'), value('T'), value('v'), value('d')
	if data == "" {
		data = defaultDataDir
	}
	if (action == 'm' || action == 'p') && !backup.ValidName(name) {
		fatal(fmt.Errorf("-n 需要有效集名"))
	}
	if args.Has('S') && !backup.ValidSnapshotID(snapshot) {
		fatal(fmt.Errorf("-S 需要有效快照 ID"))
	}
	switch action {
	case 'h':
		usage()
	case 'V':
		fmt.Printf("altmount %s\n", version)
	case 'm':
		cache := 64
		if args.Has('c') {
			cache, err = strconv.Atoi(value('c'))
			if err != nil || cache < 1 || cache > 4096 {
				fatal(fmt.Errorf("-c 须在 1..4096 之间"))
			}
		}
		point, err := filepath.Abs(args.Operands[0])
		if err != nil {
			fatal(err)
		}
		runMount(data, name, snapshot, kind, volume, point, int64(cache)<<20)
	case 'p':
		prepareCmd(data, name, snapshot, kind, volume)
	case 'l':
		pinsCmd(data)
	case 'r':
		releaseCmd(data, args.Operands[0], args.Has('f'))
	}
}

func alreadyMounted(mountpoint string) bool { return altmount.MountpointMounted(mountpoint) }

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
			log.Printf("释放 pin 失败（请用 altmount -r %s 手工释放）: %v", pin.ID, err)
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
			fatal(fmt.Errorf("文件集没有卷的概念，-v 只适用于整盘集"))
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

func prepareCmd(data, name, snapshot, kind, volume string) {
	rs, err := altmount.ResolveSet(data, name, snapshot, kind)
	if err != nil {
		fatal(err)
	}
	if rs.Kind == "fs" {
		fmt.Println("文件集不需要预生成索引（清单本身就是索引），无需 prepare")
		return
	}
	store := altmount.NewChunkStore(data)
	cache := altmount.NewBlockCache(0, 0)
	metrics := &altmount.Metrics{}
	// Resolve the volume list from the manifest (prepare
	// builds by scan, so it needs no catalog).
	vols, err := altmount.PrepareSysVolumes(data, rs, volume, store, cache, metrics)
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

func pinsCmd(data string) {
	pins := backup.ListPins(data)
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

func releaseCmd(data, id string, force bool) {
	p, ok := backup.FindPin(data, id)
	if !ok {
		fatal(fmt.Errorf("pin %q 不存在", id))
	}
	if !force {
		switch altmount.PinState(p) {
		case altmount.PinActive:
			fatal(fmt.Errorf("pin %q 仍活动（进程 %d 在运行，挂载点 %s）；确认已失效请用 -f", id, p.PID, p.Mountpoint))
		case altmount.PinLingering:
			fatal(fmt.Errorf("pin %q 的挂载点 %s 仍存在（进程 %d 已死或无法确认）；请先 umount 该挂载点再 release，确认后也可用 -f", id, p.Mountpoint, p.PID))
		}
	}
	if err := backup.RemovePin(data, id); err != nil {
		fatal(err)
	}
	fmt.Printf("pin %q 已释放（集 %s，快照 %s）\n", id, p.Set, p.Snapshot)
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "altmount:", err)
	os.Exit(1)
}
