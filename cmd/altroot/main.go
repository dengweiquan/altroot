// Command altroot manages a bootable LVM clone of the root filesystem
// (inspired by HP-UX DRD).
//
//	altroot clone -t /dev/sdX       clone the running system disk to another disk
//	altroot snapshot create         build the same-disk snapshot
//	altroot snapshot sync           incrementally sync the snapshot
//	altroot snapshot status         show snapshot status
//	altroot snapshot mount [dir]    mount the snapshot for inspection
//	altroot snapshot unmount [dir]  unmount a snapshot mounted by snapshot mount
//	altroot snapshot activate       make the snapshot the default GRUB entry
//	altroot snapshot deactivate     switch default boot back to the original system
//	altroot snapshot remove         delete the snapshot
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/dengweiquan/altroot/internal/config"
	"github.com/dengweiquan/altroot/internal/diskbackup"
	"github.com/dengweiquan/altroot/internal/distro"
	"github.com/dengweiquan/altroot/internal/grub"
	"github.com/dengweiquan/altroot/internal/license"
	"github.com/dengweiquan/altroot/internal/run"
)

const version = "1.11.0"

const (
	markerBegin = "### ALTROOT BEGIN ###"
	markerEnd   = "### ALTROOT END ###"
	grubCustom  = "/etc/grub.d/40_custom"
)

// Config file locations. The canonical home is the per-suite
// directory /etc/altroot/ (shared with the license file); the
// flat /etc/altroot.conf shipped before 1.8 remains a permanent
// fallback so existing installs are never stranded by the move.
const (
	confPathNew = "/etc/altroot/altroot.conf"
	confPathOld = "/etc/altroot.conf"
)

// pickConfPath resolves which config file to read: the new path
// whenever it exists, else the legacy path when present, else
// the new path (the canonical location named in help and docs
// when no config exists yet).
func pickConfPath(newPath, oldPath string) string {
	if _, err := os.Stat(newPath); err == nil {
		return newPath
	}
	if _, err := os.Stat(oldPath); err == nil {
		return oldPath
	}
	return newPath
}

// confPath is the resolved config file for this process.
var confPath = pickConfPath(confPathNew, confPathOld)

func usage() {
	if run.English {
		fmt.Printf(`Usage: altroot <command> [options]

Whole-disk clone (copy this system onto another disk):
  altroot clone -t /dev/sdX [--vg-name NAME] [--boot-mode=auto|uefi|bios] [--lv-size LV=SIZE]...
      Clone the current system disk to the target disk (an independently bootable copy).
  altroot clone -t /dev/sdX --sync [--vg-name NAME]
      Incrementally re-sync an existing clone on the target disk (the clone's
      fingerprint must match this system; a presync snapshot of the target is
      taken first as a rollback point).

Snapshot (clone / inside the current VG, for fast rollback):
  altroot snapshot create [--with-var]  Create the snapshot: LV + full copy, rewrite fstab, add GRUB entry (--with-var also clones /var when it is a separate LV in the same VG)
  altroot snapshot sync                 Incrementally sync the snapshot to the latest state
  altroot snapshot status               Show the snapshot status
  altroot snapshot mount [DIR]          Mount the snapshot at DIR (default: the configured mount point) to inspect its contents
  altroot snapshot unmount [DIR]        Unmount a snapshot previously mounted with snapshot mount
  altroot snapshot activate             Point the GRUB default boot at the snapshot (takes effect on reboot; confirmation required)
  altroot snapshot deactivate           Point the GRUB default boot back at the original system
  altroot snapshot remove               Delete the snapshot (LV, GRUB entry and state; confirmation required)

Network backup (with altserver) and local backup:
  altroot backup --server URL [--name NAME] [--force] [--spool-dir DIR]
  altroot backup --to DIR [--name NAME] [--force]
      Pack the current system and upload it to the server, or write it
      to a local directory (same layout as the server's data directory)
      (--spool-dir stages server-mode chunk uploads locally and needs
      free space on the order of the largest volume; default is
      /var/tmp/altroot-restore or the ALTROOT_SPOOL_DIR env variable)
  altroot backups --server URL | --to DIR
      List the backups on the server / in the local directory
  altroot backups --server URL --snapshots NAME
      List a backup's snapshots (every backup keeps one per commit;
      pre-snapshot sets show their single legacy snapshot)
  altroot rm-backup --server URL --name NAME | --to DIR --name NAME
      Delete a backup from the server / the local directory
      (server only: --snapshot ID deletes just that snapshot)
  altroot restore --server URL --name NAME /dev/sdX [--vg-name NAME] [--boot-mode ...] [--lv-size ...] [--snapshot ID] [--spool-dir DIR]
  altroot restore --from DIR --name NAME /dev/sdX [same options]
      Restore a backup onto a target disk (the target is wiped); the VG name
      defaults to the one recorded in the backup; --snapshot restores that
      snapshot instead of the latest (server mode only)
      (--spool-dir stages server-mode reassembled payloads locally and needs
      free space on the order of the payload; default is
      /var/tmp/altroot-restore or the ALTROOT_SPOOL_DIR env variable)

Machine identity (license binding):
  altroot machine-id [show]    Show this machine's hardware anchors, host id, and license binding state

Common options:
  -y, --yes       Skip confirmation prompts
  -h, --help      Show this help
  -V, --version   Show version

Config: %s (built-in defaults apply when the file does not exist)
Backup token: --token or the ALTROOT_TOKEN environment variable
See man altroot for details
`, confPath)
		return
	}
	fmt.Printf(`用法: altroot <命令> [选项]

整盘克隆（把当前系统复制到另一块盘）:
  altroot clone -t /dev/sdX [--vg-name NAME] [--boot-mode=auto|uefi|bios] [--lv-size LV=大小]...
      把当前系统盘克隆到目标盘（成为可独立启动的副本）
  altroot clone -t /dev/sdX --sync [--vg-name NAME]
      把目标盘上既有的克隆增量再同步到当前状态（克隆指纹须与本机相符；
      同步前先给目标 LV 建 presync 快照作为回退点）

快照（snapshot，在当前 VG 里克隆 /，改坏系统时快速退回）:
  altroot snapshot create [--with-var]  建立快照：建 LV 并全量拷贝、改 fstab、加 GRUB 菜单项（--with-var：/var 为同 VG 独立 LV 时一并克隆）
  altroot snapshot sync                  增量同步快照到最新
  altroot snapshot status                显示快照状态
  altroot snapshot mount [目录]          把快照挂载到目录（缺省为配置里的挂载点），便于检查内容
  altroot snapshot unmount [目录]        卸载之前用 snapshot mount 挂上的快照
  altroot snapshot activate              把 GRUB 默认启动切到快照（重启后生效，需二次确认）
  altroot snapshot deactivate            把 GRUB 默认启动切回原系统
  altroot snapshot remove                删除快照（LV、GRUB 菜单项与状态，需二次确认）

网络备份（配合 altserver）与本地备份:
  altroot backup --server URL [--name NAME] [--force] [--spool-dir DIR]
  altroot backup --to DIR [--name NAME] [--force]
      把当前系统打包上传到服务器，或写入本地目录（布局与服务器数据目录相同）
      （--spool-dir 为服务器模式块上传的本地暂存目录，需要约最大卷大小的
      可用空间，缺省 /var/tmp/altroot-restore 或环境变量 ALTROOT_SPOOL_DIR）
  altroot backups --server URL | --to DIR
      列出服务器上 / 本地目录中的备份
  altroot backups --server URL --snapshots NAME
      列出某个备份的全部快照（每次备份留一份；旧备份显示其唯一的 legacy 快照）
  altroot rm-backup --server URL --name NAME | --to DIR --name NAME
      删除服务器上 / 本地目录中的备份（仅服务器：加 --snapshot ID 只删该快照）
  altroot restore --server URL --name NAME /dev/sdX [--vg-name NAME] [--boot-mode ...] [--lv-size ...] [--snapshot ID] [--spool-dir DIR]
  altroot restore --from DIR --name NAME /dev/sdX [其余参数同上]
      把备份整盘恢复到目标盘（目标盘将被清空）；VG 名默认用备份里的原名；
      --snapshot ID 恢复该快照而非最新（仅服务器模式）
      （--spool-dir 为服务器模式重组载荷的本地暂存目录，需要约载荷大小的
      可用空间，缺省 /var/tmp/altroot-restore 或环境变量 ALTROOT_SPOOL_DIR）

主机标识（许可证绑定）:
  altroot machine-id [show]    显示本机硬件锚点、主机标识与许可证绑定状态

通用选项:
  -y, --yes       跳过二次确认
  -h, --help      显示本帮助
  -V, --version   显示版本

配置: %s（不存在则用内置默认）
备份令牌: --token 或环境变量 ALTROOT_TOKEN
详细说明见 man altroot
`, confPath)
}

// ---------- 探测 ----------

// detectVG returns the VG containing /.
func detectVG(cfg config.Config) string {
	if cfg.VGName != "" {
		return cfg.VGName
	}
	src, err := run.Out("findmnt", "-no", "SOURCE", "/")
	if err != nil {
		run.Die("无法确定 / 的设备: %v", err)
	}
	lv, err := run.Out("lvs", "--noheadings", "-o", "lv_path", src)
	if err != nil {
		run.Die("/ 位于 %s，不是 LVM 逻辑卷：快照（snapshot create/sync/status 等）需要 / 在 LVM LV 上，当前布局不支持（%v）", strings.Fields(src)[0], err)
	}
	lv = strings.Fields(lv)[0]
	vg, err := run.Out("lvs", "--noheadings", "-o", "vg_name", lv)
	if err != nil {
		run.Die("无法确定 VG: %v", err)
	}
	return strings.Fields(vg)[0]
}

func dmEscape(s string) string { return strings.ReplaceAll(s, "-", "--") }

// cloneLVDev returns /dev/mapper/<vg>-<lv> with dm escaping.
func cloneLVDev(vg, name string) string {
	return "/dev/mapper/" + dmEscape(vg) + "-" + dmEscape(name)
}

// cloneDev returns the root clone LV's device path.
func cloneDev(cfg config.Config, vg string) string {
	return cloneLVDev(vg, cfg.CloneLV)
}

func lvExists(vg, lv string) bool {
	_, err := run.Out("lvs", "--noheadings", "-o", "lv_name", vg+"/"+lv)
	return err == nil
}

// ---------- 状态文件 ----------

func stateGet(cfg config.Config, key string) string {
	data, err := os.ReadFile(cfg.StateFile)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok && k == key {
			return v
		}
	}
	return ""
}

func stateSet(cfg config.Config, key, val string) {
	if err := os.MkdirAll(filepath.Dir(cfg.StateFile), 0755); err != nil {
		run.Die("写状态文件失败: %v", err)
	}
	var lines []string
	found := false
	if data, err := os.ReadFile(cfg.StateFile); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if k, _, ok := strings.Cut(line, "="); ok && k == key {
				lines = append(lines, key+"="+val)
				found = true
				continue
			}
			if strings.TrimSpace(line) != "" {
				lines = append(lines, line)
			}
		}
	}
	if !found {
		lines = append(lines, key+"="+val)
	}
	if err := os.WriteFile(cfg.StateFile, []byte(strings.Join(lines, "\n")+"\n"), 0644); err != nil {
		run.Die("写状态文件失败: %v", err)
	}
}

func utcNow() string { return time.Now().UTC().Format("2006-01-02T15:04:05Z") }

// ---------- 挂载 ----------

func ensureMountedAt(dev, mp string) {
	if err := os.MkdirAll(mp, 0755); err != nil {
		run.Die("建挂载点失败: %v", err)
	}
	if _, err := run.Out("mountpoint", "-q", mp); err == nil {
		return
	}
	if err := run.Live("mount", dev, mp); err != nil {
		run.Die("挂载 %s 失败: %v", dev, err)
	}
}

func ensureMounted(cfg config.Config, dev string) {
	ensureMountedAt(dev, cfg.MountPoint)
}

// ensureVarMounted mounts the clone's /var LV under the already
// mounted clone root (a --with-var clone's second tree).
func ensureVarMounted(cfg config.Config, varDev string) {
	ensureMountedAt(varDev, filepath.Join(cfg.MountPoint, "var"))
}

func ensureUnmounted(cfg config.Config) {
	unmountAt(cfg.MountPoint)
}

// unmountAt tears down the clone tree rooted at dir: the /var
// submount (with-var form) comes down before dir itself. Points
// that are not mounted are skipped; a failing umount is fatal
// (never retried lazily or forced — a busy mount is the caller's
// problem to resolve).
func unmountAt(dir string) {
	varMp := filepath.Join(dir, "var")
	if _, err := run.Out("mountpoint", "-q", varMp); err == nil {
		if err := run.Live("umount", varMp); err != nil {
			run.Die("卸载失败: %v", err)
		}
	}
	if _, err := run.Out("mountpoint", "-q", dir); err == nil {
		if err := run.Live("umount", dir); err != nil {
			run.Die("卸载失败: %v", err)
		}
	}
}

// isMountpoint reports whether dir is currently a mount point.
func isMountpoint(dir string) bool {
	_, err := run.Out("mountpoint", "-q", dir)
	return err == nil
}

// mountedSource returns the source device mounted at dir, or ""
// when dir is not a mount point.
func mountedSource(dir string) string {
	if !isMountpoint(dir) {
		return ""
	}
	out, err := run.Out("findmnt", "-no", "SOURCE", dir)
	if err != nil {
		return ""
	}
	if f := strings.Fields(out); len(f) > 0 {
		return f[0]
	}
	return ""
}

// ---------- clone 形态（单 LV / --with-var） ----------

// cloneForm describes the shape of a same-disk clone: just the
// root LV, or root + a separate /var LV (snapshot create --with-var).
type cloneForm struct {
	WithVar  bool
	VarLV    string // clone-side /var LV name (WithVar only)
	SrcVarLV string // source /var LV name (create-time resolution)
}

// formFromState reads the clone's recorded form. Clones created
// before --with-var existed carry no WITH_VAR marker and read
// back as the single-LV form — the historical behaviour.
func formFromState(cfg config.Config) cloneForm {
	f := cloneForm{}
	if stateGet(cfg, "WITH_VAR") == "1" {
		f.WithVar = true
		f.VarLV = stateGet(cfg, "CLONE_VAR_LV")
		if f.VarLV == "" {
			f.VarLV = cfg.CloneLV + "-var"
		}
	}
	return f
}

// varInfo describes how /var is mounted on the running system.
type varInfo struct {
	Separate bool   // /var is its own mount, on a different device than /
	Dev      string // /var's source device (Separate only)
	LVPath   string // /var's LV path ("" when /var is not an LV)
	LVName   string
	VG       string
}

// detectVar inspects /var's mount: whether it is separate from
// /, and if so whether it is an LV (and in which VG).
func detectVar() varInfo {
	rootSrc, err := run.Out("findmnt", "-no", "SOURCE", "/")
	if err != nil {
		return varInfo{}
	}
	out, err := run.Out("findmnt", "-rno", "TARGET,SOURCE", "-T", "/var")
	if err != nil {
		return varInfo{}
	}
	f := strings.Fields(out)
	if len(f) < 2 || f[0] != "/var" || f[1] == strings.Fields(rootSrc)[0] {
		return varInfo{} // inside /, or a bind of the root device
	}
	vi := varInfo{Separate: true, Dev: f[1]}
	lvPath, err := run.Out("lvs", "--noheadings", "-o", "lv_path", f[1])
	if err != nil {
		return vi // separate mount, but not an LV (partition, NFS, ...)
	}
	vi.LVPath = strings.Fields(lvPath)[0]
	if name, err := run.Out("lvs", "--noheadings", "-o", "lv_name", vi.LVPath); err == nil {
		vi.LVName = strings.Fields(name)[0]
	}
	if v, err := run.Out("lvs", "--noheadings", "-o", "vg_name", vi.LVPath); err == nil {
		vi.VG = strings.Fields(v)[0]
	}
	return vi
}

// lvSizeBytesOf returns an LV's size in bytes.
func lvSizeBytesOf(lvPath string) (uint64, bool) {
	out, err := run.Out("lvs", "--noheadings", "--units", "b", "-o", "lv_size", lvPath)
	if err != nil {
		return 0, false
	}
	f := strings.Fields(out)
	if len(f) == 0 {
		return 0, false
	}
	return diskbackup.ParseLVBytes(f[0]), true
}

// vgFreeBytes returns a VG's free space in bytes.
func vgFreeBytes(vg string) (uint64, bool) {
	out, err := run.Out("vgs", "--noheadings", "--units", "b", "-o", "vg_free", vg)
	if err != nil {
		return 0, false
	}
	f := strings.Fields(out)
	if len(f) == 0 {
		return 0, false
	}
	return diskbackup.ParseLVBytes(f[0]), true
}

// parseSizeBytes parses an lvcreate-style size ("10.00g", "512M",
// "2T") into bytes, using binary multiples like lvcreate does.
// A bare number counts as bytes. Unparseable input yields 0.
func parseSizeBytes(s string) uint64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	mult := uint64(1)
	switch s[len(s)-1] {
	case 'b', 'B':
		s = s[:len(s)-1]
	case 'k', 'K':
		mult, s = 1<<10, s[:len(s)-1]
	case 'm', 'M':
		mult, s = 1<<20, s[:len(s)-1]
	case 'g', 'G':
		mult, s = 1<<30, s[:len(s)-1]
	case 't', 'T':
		mult, s = 1<<40, s[:len(s)-1]
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || f < 0 {
		return 0
	}
	return uint64(f * float64(mult))
}

// rootCloneSize resolves the root clone LV's size: the config's
// CLONE_SIZE, else the source root LV's own size.
func rootCloneSize(cfg config.Config) string {
	if cfg.CloneSize != "" {
		return cfg.CloneSize
	}
	src, _ := run.Out("findmnt", "-no", "SOURCE", "/")
	lv, _ := run.Out("lvs", "--noheadings", "-o", "lv_path", src)
	lv = strings.Fields(lv)[0]
	size, _ := run.Out("lvs", "--noheadings", "--units", "g", "-o", "lv_size", lv)
	size = strings.Fields(size)[0]
	if size == "" {
		run.Die("无法确定 root LV 大小，请在配置里指定 CLONE_SIZE")
	}
	return size
}

// srcLVSizeString returns an LV's size in the --units g form
// lvcreate accepts as -L.
func srcLVSizeString(lvPath string) string {
	size, _ := run.Out("lvs", "--noheadings", "--units", "g", "-o", "lv_size", lvPath)
	return strings.Fields(size)[0]
}

// checkCloneCapacity refuses when the clone LV cannot hold the
// source mountpoint's used bytes, instead of dying halfway
// through the copy with a raw rsync ENOSPC (found on Ubuntu
// 24.04: CLONE_SIZE=4G against a 4.5G root). Unavailable numbers
// skip the check, as before.
func checkCloneCapacity(dev, srcMount string) {
	cloneBytes, ok := lvSizeBytesOf(dev)
	if !ok {
		return
	}
	var st syscall.Statfs_t
	if syscall.Statfs(srcMount, &st) != nil {
		return
	}
	usedBytes := int64(st.Blocks-st.Bfree) * int64(st.Bsize)
	if int64(cloneBytes) >= usedBytes {
		return
	}
	if srcMount == "/" {
		run.Die("快照 LV 容量 %.1fG 小于源根已用 %.1fG：请调大 CLONE_SIZE（或先 altroot snapshot remove 再以更大尺寸 altroot snapshot create）", float64(cloneBytes)/1e9, float64(usedBytes)/1e9)
	}
	run.Die("快照 /var LV 容量 %.1fG 小于源 /var 已用 %.1fG：请先 altroot snapshot remove 再以更大尺寸 altroot snapshot create", float64(cloneBytes)/1e9, float64(usedBytes)/1e9)
}

// provisionCloneLV creates the clone LV for one source
// mountpoint (reusing an existing LV), formats it following the
// source filesystem type when it has none, and applies the
// capacity guard. It returns the clone device path.
// warnMismatch is set for the root LV only: the clone root boots
// from the shared /boot initramfs, which may lack a driver for a
// filesystem type differing from the source root's.
func provisionCloneLV(vg, name, srcMount, size string, warnMismatch bool) string {
	dev := cloneLVDev(vg, name)
	if !lvExists(vg, name) {
		if !run.Confirm("ALTROOT_YES", fmt.Sprintf(run.Tr("创建 LV %s/%s（%s）？"), vg, name, size)) {
			run.Die("已取消")
		}
		// -y -W y: answer LVM's own signature-wipe prompt.
		// After a remove, the freed extents still carry the old
		// clone's filesystem signature; a plain lvcreate landing
		// on them aborts non-interactively with "Failed to wipe
		// signatures" (hit on Ubuntu 22.04, lvm 2.03), breaking
		// the basic remove -> create cycle. The user already
		// confirmed the LV creation just above, so letting LVM
		// wipe a stale signature on the new LV is safe.
		if err := lvmLive("lvcreate", "-y", "-W", "y", "-L", size, "-n", name, vg); err != nil {
			run.Die("lvcreate 失败: %v", err)
		}
	} else {
		run.Info("LV %s/%s 已存在，直接使用", vg, name)
	}

	srcFSType, _ := run.Out("findmnt", "-no", "FSTYPE", srcMount)
	srcFSType = strings.TrimSpace(srcFSType)
	mkfsTool, mkfsArgs, cloneFS := cloneFSTool(srcFSType)
	if _, err := run.Out("blkid", dev); err != nil {
		if !run.Confirm("ALTROOT_YES", fmt.Sprintf(run.Tr("在 %s 上建 %s 文件系统（会清空该 LV）？"), dev, cloneFS)) {
			run.Die("已取消")
		}
		if err := run.Live(mkfsTool, append(mkfsArgs, dev)...); err != nil {
			run.Die("mkfs 失败: %v", err)
		}
	} else {
		run.Info("%s 已有文件系统，跳过 mkfs（如需重建请先 altroot snapshot remove）", dev)
		existing, _ := run.Out("blkid", "-s", "TYPE", "-o", "value", dev)
		existing = strings.TrimSpace(existing)
		if warnMismatch {
			if fam := distro.Detect().Family; (fam == distro.RHEL || fam == distro.SUSE) && existing != "" && !sameFSType(existing, srcFSType) {
				run.Warn("快照文件系统是 %s、源根是 %s：两者共用 /boot 里的 initramfs，它可能没有 %s 驱动，快照将无法启动；建议 altroot snapshot remove 后重新 altroot snapshot create（会按源根类型重建）", existing, srcFSType, existing)
			}
		}
	}

	checkCloneCapacity(dev, srcMount)
	return dev
}

// precheckCloneSpace refuses — before any LV is created — when
// the VG's free space cannot hold the clone LVs a --with-var
// create is about to make.
func precheckCloneSpace(cfg config.Config, vg string, rootExists bool, form cloneForm) {
	var needRoot, needVar uint64
	if !rootExists {
		if cfg.CloneSize != "" {
			needRoot = parseSizeBytes(cfg.CloneSize)
		} else if src, err := run.Out("findmnt", "-no", "SOURCE", "/"); err == nil {
			if lv, err := run.Out("lvs", "--noheadings", "-o", "lv_path", src); err == nil {
				needRoot, _ = lvSizeBytesOf(strings.Fields(lv)[0])
			}
		}
	}
	if !lvExists(vg, form.VarLV) {
		needVar, _ = lvSizeBytesOf("/dev/" + vg + "/" + form.SrcVarLV)
	}
	if needRoot+needVar == 0 {
		return
	}
	free, ok := vgFreeBytes(vg)
	if !ok || free >= needRoot+needVar {
		return
	}
	run.Die("VG %s 空闲 %.1fG，装不下要新建的快照 LV（根 %.1fG + /var %.1fG，合计 %.1fG）：请先扩容 VG 或释放空间",
		vg, float64(free)/1e9, float64(needRoot)/1e9, float64(needVar)/1e9, float64(needRoot+needVar)/1e9)
}

// ---------- 快照覆盖范围告知 ----------

// lvMount is one LV of a VG with its filesystem type and current
// mountpoint ("" when unmounted).
type lvMount struct {
	LV     string
	Mount  string
	FSType string
}

// collectLVmounts lists the LVs of vg with their mountpoints.
func collectLVmounts(vg string) []lvMount {
	out, err := run.Out("lvs", "--noheadings", "-o", "lv_name", vg)
	if err != nil {
		return nil
	}
	var ms []lvMount
	for _, name := range strings.Fields(out) {
		lp := "/dev/" + vg + "/" + name
		m := lvMount{LV: name}
		if t, err := run.Out("blkid", "-s", "TYPE", "-o", "value", lp); err == nil {
			m.FSType = strings.TrimSpace(t)
		}
		if mnt, err := run.Out("findmnt", "-rno", "TARGET", "-S", lp); err == nil {
			if f := strings.Fields(mnt); len(f) > 0 {
				m.Mount = f[0]
			}
		}
		ms = append(ms, m)
	}
	return ms
}

// filterSharedMounts picks the mounted LVs of the root VG that a
// same-disk clone does NOT cover: everything mounted outside the
// cloned mountpoints. /boot and /boot/efi are excluded (the boot
// chain is shared by design and holds no user data), as are swap,
// unmounted LVs and the clone LVs themselves.
func filterSharedMounts(ms []lvMount, cloned map[string]bool, cloneLVs map[string]bool) []lvMount {
	var out []lvMount
	for _, m := range ms {
		switch {
		case m.Mount == "" || m.FSType == "swap":
		case cloned[m.Mount] || cloneLVs[m.LV]:
		case m.Mount == "/boot" || m.Mount == "/boot/efi":
		default:
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Mount < out[j].Mount })
	return out
}

const sharedMountsHeader = "以下挂载点不在快照内、与源系统共享（快照里对它们的修改会直接写到源系统）:"

// sharedMountLines formats the not-covered mounts of the root
// VG, one per line, for the current clone form.
func sharedMountLines(cfg config.Config, vg string, form cloneForm) []string {
	cloned := map[string]bool{"/": true}
	cloneLVs := map[string]bool{cfg.CloneLV: true}
	if form.WithVar {
		cloned["/var"] = true
		cloneLVs[form.VarLV] = true
	}
	var lines []string
	for _, m := range filterSharedMounts(collectLVmounts(vg), cloned, cloneLVs) {
		lines = append(lines, fmt.Sprintf(run.Tr("%s（LV %s）"), m.Mount, m.LV))
	}
	return lines
}

// warnVarShared warns when /var is a separate mount the clone
// does not cover: package databases live in /var, so working
// inside the clone would silently mutate the source system's
// /var and desync it from its own root.
func warnVarShared(form cloneForm) {
	if form.WithVar || !detectVar().Separate {
		return
	}
	run.Warn("/var 未纳入快照、与源系统共享：在快照里安装/升级软件会改动源系统的 /var（rpm/dpkg 等软件数据库也在 /var 里），切回源后可能不一致；要隔离 /var，请 altroot snapshot remove 后改用 altroot snapshot create --with-var")
}

// ---------- create ----------

func cmdCreate(cfg config.Config, withVar bool) {
	warnStaleRdLvmLv()
	vg := detectVG(cfg)
	dev := cloneDev(cfg, vg)
	run.Info("VG=%s  CLONE_LV=%s", vg, cfg.CloneLV)

	// Resolve the clone's form: --with-var takes effect only
	// when /var is a separate LV in the same VG. A /var living
	// in the root filesystem is cloned along with / anyway; a
	// /var on another VG (or not an LV at all) cannot be cloned
	// by this mechanism and is refused rather than guessed at.
	form := cloneForm{}
	if withVar {
		vi := detectVar()
		switch {
		case !vi.Separate:
			run.Info("--with-var: /var 不是独立挂载（与 / 在同一个文件系统里），已随 / 一并克隆，按单 LV 形态继续")
		case vi.LVPath == "":
			run.Die("/var 位于 %s，不是根 VG %s 的逻辑卷；--with-var 只支持 /var 为同 VG 独立 LV 的布局", vi.Dev, vg)
		case vi.VG != vg:
			run.Die("/var 位于 VG %s 的 LV %s，与根 VG %s 不同；--with-var 只支持同 VG", vi.VG, vi.LVName, vg)
		default:
			form.WithVar = true
			form.VarLV = cfg.CloneLV + "-var"
			form.SrcVarLV = vi.LVName
			run.Info("--with-var: /var 是同 VG 的独立 LV %s/%s，将一并克隆到 %s", vg, vi.LVName, form.VarLV)
		}
	}

	// The form is part of the clone's identity: an existing
	// clone built in the other form must be removed first,
	// otherwise sync/remove/status would silently disagree
	// with what is actually on disk.
	rootExists := lvExists(vg, cfg.CloneLV)
	if recorded := stateGet(cfg, "WITH_VAR") == "1"; rootExists && recorded != form.WithVar {
		if form.WithVar {
			run.Die("已有单 LV 形态的快照（未含独立 /var）；要改用 --with-var 请先 altroot snapshot remove 再 altroot snapshot create")
		}
		run.Die("已有 --with-var 形态的快照（含独立 /var LV %s）；本次未加 --with-var，请先 altroot snapshot remove 再 altroot snapshot create，或加 --with-var 沿用", stateGet(cfg, "CLONE_VAR_LV"))
	}

	if form.WithVar {
		precheckCloneSpace(cfg, vg, rootExists, form)
	}

	rootSize := ""
	if !rootExists {
		rootSize = rootCloneSize(cfg)
	}
	dev = provisionCloneLV(vg, cfg.CloneLV, "/", rootSize, true)
	varDev := ""
	if form.WithVar {
		varDev = provisionCloneLV(vg, form.VarLV, "/var", srcLVSizeString("/dev/"+vg+"/"+form.SrcVarLV), false)
	}

	ensureMounted(cfg, dev)
	if form.WithVar {
		ensureVarMounted(cfg, varDev)
	}
	defer ensureUnmounted(cfg)
	if err := copySameDisk("/", cfg.MountPoint, false); err != nil {
		run.Die("拷贝失败: %v", err)
	}
	if form.WithVar {
		varDst := filepath.Join(cfg.MountPoint, "var")
		run.Info("拷贝 /var -> %s ...", varDst)
		if err := copySameDisk("/var", varDst, false); err != nil {
			run.Die("拷贝 /var 失败: %v", err)
		}
	}

	// 改 clone 内 fstab：/（及 /var）指向 clone LV
	fstabMap := map[string]string{"/": dev}
	if form.WithVar {
		fstabMap["/var"] = varDev
	}
	rewriteSameDiskFstab(cfg, fstabMap)

	// GRUB 菜单项
	uuid, err := run.Out("blkid", "-s", "UUID", "-o", "value", dev)
	if err != nil || uuid == "" {
		run.Die("取快照 UUID 失败: %v", err)
	}
	bootUUID, err := run.Out("findmnt", "-no", "UUID", "/boot")
	if err != nil || bootUUID == "" {
		src, _ := run.Out("findmnt", "-no", "SOURCE", "/boot")
		bootUUID, _ = run.Out("blkid", "-s", "UUID", "-o", "value", strings.Fields(src)[0])
	}
	entry := buildCloneBootEntry(cfg, vg, strings.TrimSpace(bootUUID), strings.TrimSpace(uuid))
	data, _ := os.ReadFile(grubCustom)
	newData, action := spliceAltrootBlock(string(data), entry)
	if action == "same" {
		run.Info("GRUB 菜单项已存在，跳过")
	} else {
		if err := os.WriteFile(grubCustom, []byte(newData), 0644); err != nil {
			run.Die("写 %s 失败: %v", grubCustom, err)
		}
		if err := os.Chmod(grubCustom, 0755); err != nil {
			run.Die("chmod %s 失败: %v", grubCustom, err)
		}
		if action == "added" {
			run.Info("已添加 GRUB 菜单项 '%s'", cfg.GrubTitle)
		} else {
			run.Info("已更新 GRUB 菜单项 '%s'", cfg.GrubTitle)
		}
	}

	if err := distro.UpdateGrub(); err != nil {
		run.Die("update-grub 失败: %v", err)
	}
	// Full-config ESP layout: the firmware loads the ESP
	// grub.cfg, so the entry must be regenerated into that file
	// too — unless UpdateGrub already wrote it (layouts where
	// /boot holds no grub.cfg at all, e.g. UOS UEFI, resolve
	// GrubCfgPath to the ESP file itself; regenerating the
	// same file twice would only waste a mkconfig run).
	// No-op on stub layouts.
	espCfg := ""
	if espPath, ok := distro.FullEspGrubCfg(); ok && espPath != distro.GrubCfgPath() {
		espCfg = syncEspGrub()
	}
	scriptCheck := distro.GrubTool("script-check") // grub-script-check | grub2-script-check
	if _, err := exec.LookPath(scriptCheck); err != nil {
		run.Warn("未找到 %s，跳过 grub.cfg 语法检查", scriptCheck)
	} else if _, err := run.Out(scriptCheck, distro.GrubCfgPath()); err != nil {
		run.Die("grub.cfg 语法检查失败: %v", err)
	} else {
		run.Info("update-grub 完成，grub.cfg 语法 OK")
	}
	if espCfg != "" {
		if _, err := exec.LookPath(scriptCheck); err == nil {
			if _, err := run.Out(scriptCheck, espCfg); err != nil {
				run.Die("ESP grub.cfg 语法检查失败: %v", err)
			}
			run.Info("ESP grub.cfg 语法 OK")
		}
	}

	stateSet(cfg, "CLONE_LV", cfg.CloneLV)
	stateSet(cfg, "CLONE_UUID", uuid)
	stateSet(cfg, "CREATED_AT", utcNow())
	stateSet(cfg, "LAST_SYNC", utcNow())
	stateSet(cfg, "GRUB_TITLE", cfg.GrubTitle)
	if form.WithVar {
		stateSet(cfg, "WITH_VAR", "1")
		stateSet(cfg, "CLONE_VAR_LV", form.VarLV)
		// The clone's own copy of the state file predates these
		// writes (it was copied with the root tree), so mirror
		// the form into it — commands run from inside the clone
		// (deactivate, status) must see the same form.
		mirrorStateToClone(cfg, "WITH_VAR", "1")
		mirrorStateToClone(cfg, "CLONE_VAR_LV", form.VarLV)
	}

	run.Info("create 完成。快照在 %s/%s，GRUB 里多了 '%s'（默认启动项未动）",
		vg, cfg.CloneLV, cfg.GrubTitle)
	if lines := sharedMountLines(cfg, vg, form); len(lines) > 0 {
		run.Info(sharedMountsHeader)
		for _, l := range lines {
			run.Info("  %s", l)
		}
	}
	warnVarShared(form)
	run.Info("提示: 用 'altboot --next \"%s\"' 可只重启一次进快照验证", cfg.GrubTitle)
}

// ---------- sync ----------

func cmdSync(cfg config.Config) {
	vg := detectVG(cfg)
	if !lvExists(vg, cfg.CloneLV) {
		run.Die("快照 LV 不存在，请先 altroot snapshot create")
	}
	form := formFromState(cfg)
	varDev := ""
	if form.WithVar {
		if !lvExists(vg, form.VarLV) {
			run.Die("状态记录为 --with-var 形态，但快照 /var LV %s 不存在；请 altroot snapshot remove 后重新 altroot snapshot create", form.VarLV)
		}
		varDev = cloneLVDev(vg, form.VarLV)
	}
	ensureMounted(cfg, cloneDev(cfg, vg))
	if form.WithVar {
		ensureVarMounted(cfg, varDev)
	}
	defer ensureUnmounted(cfg)
	run.Info("增量同步 / -> %s ...", cfg.MountPoint)
	if err := copySameDisk("/", cfg.MountPoint, true); err != nil {
		run.Die("拷贝失败: %v", err)
	}
	if form.WithVar {
		varDst := filepath.Join(cfg.MountPoint, "var")
		run.Info("增量同步 /var -> %s ...", varDst)
		if err := copySameDisk("/var", varDst, true); err != nil {
			run.Die("拷贝 /var 失败: %v", err)
		}
	}
	// The copy just overwrote the clone's /etc/fstab with the
	// source's (whose / points at the source root): re-apply the
	// rewrite, or the clone boots with a / entry it cannot match
	// and root stays read-only (found on Rocky 10, whose fstab
	// names / by the source's UUID).
	fstabMap := map[string]string{"/": cloneDev(cfg, vg)}
	if form.WithVar {
		fstabMap["/var"] = varDev
	}
	rewriteSameDiskFstab(cfg, fstabMap)
	// Heal a snapshot created before the full-config ESP fix:
	// regenerate the ESP grub.cfg if the entry never landed in
	// the file the firmware actually loads. No-op otherwise.
	healEspGrub()
	stateSet(cfg, "LAST_SYNC", utcNow())
	run.Info("sync 完成")
}

// ---------- mount / unmount ----------

// mountPointArg resolves the optional [目录] argument shared by
// mount and unmount: the configured mount point when omitted.
func mountPointArg(cfg config.Config, args []string) string {
	dir := cfg.MountPoint
	if len(args) > 0 {
		dir = args[0]
	}
	if len(args) > 1 {
		run.Die("未知参数 %s", args[1])
	}
	return dir
}

func cmdMount(cfg config.Config, args []string) {
	dir := mountPointArg(cfg, args)
	vg := detectVG(cfg)
	if !lvExists(vg, cfg.CloneLV) {
		run.Die("快照 LV 不存在，请先 altroot snapshot create")
	}
	form := formFromState(cfg)
	dev := cloneDev(cfg, vg)
	varDev := ""
	if form.WithVar {
		if !lvExists(vg, form.VarLV) {
			run.Die("状态记录为 --with-var 形态，但快照 /var LV %s 不存在；请 altroot snapshot remove 后重新 altroot snapshot create", form.VarLV)
		}
		varDev = cloneLVDev(vg, form.VarLV)
	}
	if src := mountedSource(dir); src != "" {
		if src != dev {
			run.Die("%s 已挂载了其他文件系统（%s），请先卸载或换个目录", dir, src)
		}
		// The clone root is already there; just make sure the
		// /var tree of a with-var clone is up too.
		if form.WithVar {
			ensureMountedAt(varDev, filepath.Join(dir, "var"))
		}
		run.Info("快照已挂载在 %s", dir)
		return
	}
	ensureMountedAt(dev, dir)
	if form.WithVar {
		ensureMountedAt(varDev, filepath.Join(dir, "var"))
		run.Info("已把快照挂载到 %s（/var 在 %s）；/boot 与 /boot/efi 不在快照内，与源系统共享",
			dir, filepath.Join(dir, "var"))
	} else {
		run.Info("已把快照挂载到 %s；/boot 与 /boot/efi 不在快照内，与源系统共享", dir)
	}
}

func cmdUnmount(cfg config.Config, args []string) {
	dir := mountPointArg(cfg, args)
	vg := detectVG(cfg)
	form := formFromState(cfg)
	rootSrc := mountedSource(dir)
	varSrc := mountedSource(filepath.Join(dir, "var"))
	if rootSrc == "" && varSrc == "" {
		run.Info("%s 未挂载", dir)
		return
	}
	if rootSrc != "" && rootSrc != cloneDev(cfg, vg) {
		run.Die("%s 上挂载的是 %s，不是快照，未做卸载", dir, rootSrc)
	}
	if form.WithVar && varSrc != "" && varSrc != cloneLVDev(vg, form.VarLV) {
		run.Die("%s 上挂载的是 %s，不是快照的 /var，未做卸载", filepath.Join(dir, "var"), varSrc)
	}
	unmountAt(dir)
	run.Info("已卸载 %s", dir)
}

// mountStatus describes whether the clone currently sits at the
// configured mount point (the only place status reports on;
// ad-hoc mounts elsewhere are the user's own business).
func mountStatus(cfg config.Config, vg string, form cloneForm) string {
	dir := cfg.MountPoint
	if mountedSource(dir) != cloneDev(cfg, vg) {
		return run.Tr("未挂载")
	}
	s := fmt.Sprintf(run.Tr("已挂载在 %s"), dir)
	if form.WithVar {
		if mountedSource(filepath.Join(dir, "var")) == cloneLVDev(vg, form.VarLV) {
			s += run.Tr("（含 /var 子挂载）")
		} else {
			s += run.Tr("（/var 未挂载）")
		}
	}
	return s
}

// ---------- status ----------

func findAltboot() string {
	if p, err := exec.LookPath("altboot"); err == nil {
		return p
	}
	for _, p := range []string{"/usr/sbin/altboot", "/usr/local/sbin/altboot"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// altbootVersion runs "<path> -V" and parses the "altboot X.Y.Z"
// first line PrintVersion emits.
func altbootVersion(path string) (string, error) {
	out, err := exec.Command(path, "-V").Output()
	if err != nil {
		return "", err
	}
	line, _, _ := strings.Cut(string(out), "\n")
	f := strings.Fields(line)
	if len(f) < 2 || f[0] != "altboot" {
		return "", fmt.Errorf("无法识别 altboot 版本（首行 %q）", line)
	}
	return f[1], nil
}

// checkAltbootVersion refuses an altboot whose version differs
// from this altroot build. snapshot activate/deactivate exec an
// ambient altboot for the GRUB-layer switch, and LookPath-first
// resolution silently picks up a shadowing older install when
// one exists: on vm-uos-uefi (1102 matrix, 2026-10-29) it exec'd
// the guest's preinstalled /usr/local/bin/altboot 1.4.1 — which
// predates the ESP full-config grub path (91270fd) and falls
// back to the nonexistent /boot/grub/grub.cfg — so `altboot -p`
// reported 0 matches for 'UOS Server 20 (altroot)' while the
// ESP file held the entry (the read-only list diagnosis, run
// explicitly as the side-placed 1.10.2 altboot, showed it as
// entry 21). The same first-run failure had already occurred
// in the 2026-10-27 re-verification and was only cured there
// by a PATH correction in the scripts. A version mismatch must
// fail here, loudly and with both versions named, instead of
// running obsolete layout logic and surfacing its misleading
// 0-match error as if the entry were missing.
func checkAltbootVersion(path string) error {
	got, err := altbootVersion(path)
	if err != nil {
		return fmt.Errorf("读取 altboot 版本失败（%s）: %v", path, err)
	}
	if got != version {
		return fmt.Errorf("altboot 版本不一致：找到 %s（%s），当前 altroot 为 %s；请用与 altroot 同版本的 altboot（旁置部署时请把 altboot 放在 PATH 前位）", path, got, version)
	}
	return nil
}

func cmdStatus(cfg config.Config) {
	warnStaleRdLvmLv()
	vg := detectVG(cfg)
	fmt.Println("VG:           ", vg)
	exists := lvExists(vg, cfg.CloneLV)
	fmt.Printf(run.Tr("快照 LV: %s %s\n"), cfg.CloneLV, run.Tr(map[bool]string{true: "(存在)", false: "(不存在)"}[exists]))
	form := formFromState(cfg)
	if exists {
		if out, err := run.Out("lvs", "--noheadings", "-o", "lv_size,lv_path", vg+"/"+cfg.CloneLV); err == nil {
			fmt.Println("  " + strings.Join(strings.Fields(out), " "))
		}
		uuid, _ := run.Out("blkid", "-s", "UUID", "-o", "value", cloneDev(cfg, vg))
		fmt.Println("UUID:         ", uuid)
		if form.WithVar {
			vExists := lvExists(vg, form.VarLV)
			fmt.Printf(run.Tr("快照 /var LV: %s %s\n"), form.VarLV, run.Tr(map[bool]string{true: "(存在)", false: "(不存在)"}[vExists]))
			if vExists {
				if out, err := run.Out("lvs", "--noheadings", "-o", "lv_size,lv_path", vg+"/"+form.VarLV); err == nil {
					fmt.Println("  " + strings.Join(strings.Fields(out), " "))
				}
			}
		}
	}
	fmt.Println(run.Tr("创建时间:      "), nonEmpty(stateGet(cfg, "CREATED_AT"), "-"))
	fmt.Println(run.Tr("上次同步:      "), nonEmpty(stateGet(cfg, "LAST_SYNC"), "-"))
	if exists {
		fmt.Println(run.Tr("挂载状态:      "), mountStatus(cfg, vg, form))
		if lines := sharedMountLines(cfg, vg, form); len(lines) > 0 {
			fmt.Println(run.Tr(sharedMountsHeader))
			for _, l := range lines {
				fmt.Println("  " + l)
			}
		}
		warnVarShared(form)
	}
	if altrootEntryPresent() {
		fmt.Printf(run.Tr("GRUB 菜单项:   已添加 '%s'\n"), cfg.GrubTitle)
	} else {
		fmt.Println(run.Tr("GRUB 菜单项:   未添加"))
	}
	if path, ok := distro.FullEspGrubCfg(); ok {
		present := false
		if data, err := os.ReadFile(path); err == nil {
			present = espCfgEntryPresent(string(data))
		}
		// Report only when an entry exists on either side; with
		// no snapshot entry anywhere, absence from the ESP
		// config is simply the correct state.
		if present {
			fmt.Printf(run.Tr("ESP grub.cfg: 完整配置布局，菜单项已同步到 %s\n"), path)
		} else if altrootEntryPresent() {
			fmt.Printf(run.Tr("ESP grub.cfg: 完整配置布局，菜单项尚未同步到 %s（下次 create/sync 时补齐）\n"), path)
		}
	}
	if ab := findAltboot(); ab != "" {
		fmt.Println(run.Tr("当前默认启动:"))
		if out, err := run.Out(ab); err == nil {
			for _, line := range strings.Split(out, "\n") {
				for _, p := range []string{"BootCurrent", "BootOrder", "GRUB_DEFAULT", "saved_entry"} {
					if strings.HasPrefix(line, p) {
						fmt.Println("  " + line)
					}
				}
			}
		}
	}
}

func nonEmpty(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// ---------- activate / deactivate ----------

func cmdActivate(cfg config.Config) {
	vg := detectVG(cfg)
	if !lvExists(vg, cfg.CloneLV) {
		run.Die("快照 LV 不存在，请先 altroot snapshot create")
	}
	if !altrootEntryPresent() {
		run.Die("GRUB 菜单项不存在，请先 altroot snapshot create")
	}
	ab := findAltboot()
	if ab == "" {
		run.Die("没找到 altboot")
	}
	if err := checkAltbootVersion(ab); err != nil {
		run.Die("%v", err)
	}
	fmt.Printf(run.Tr("警告: 下次启动将默认进入快照（'%s'），原系统仍可从 GRUB 菜单选回。\n"), cfg.GrubTitle)
	if form := formFromState(cfg); form.WithVar {
		fmt.Printf(run.Tr("提示: 本快照含独立的 /var LV，在快照里对 /var 的写入不会回到源系统。\n"))
	} else if detectVar().Separate {
		fmt.Printf(run.Tr("注意: /var 与源系统共享，在快照里安装/升级软件会改动源系统的 /var（软件数据库也在 /var 里）。\n"))
	}
	if !run.Confirm("ALTROOT_YES", "继续？") {
		run.Die("已取消")
	}
	// Record the current default so deactivate can restore
	// exactly it. On BLS systems (Rocky 8+) the source's own
	// entries are not in grub.cfg at all, and the only other
	// titles there are os-prober's entries FOR the clone —
	// deactivate's old "first non-clone title" heuristic picked
	// one of those and booted the clone again (found on Rocky 8).
	if prev := currentSavedEntry(); prev != "" && prev != cfg.GrubTitle {
		stateSet(cfg, "PREV_DEFAULT", prev)
		mirrorStateToClone(cfg, "PREV_DEFAULT", prev)
	}
	c := exec.Command(ab, "-p", cfg.GrubTitle)
	c.Env = append(os.Environ(), "ALTBOOT_YES=1")
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := c.Run(); err != nil {
		run.Die("altboot 失败: %v", err)
	}
	run.Info("已切换。重启后将进入快照。")
}

func cmdDeactivate(cfg config.Config) {
	ab := findAltboot()
	if ab == "" {
		run.Die("没找到 altboot")
	}
	if err := checkAltbootVersion(ab); err != nil {
		run.Die("%v", err)
	}
	orig := stateGet(cfg, "PREV_DEFAULT")
	if orig == "" {
		orig = pickOriginalTitle(grub.BootTitles(distro.GrubCfgPath()), cfg.GrubTitle)
	}
	if orig == "" {
		run.Die("找不到原系统菜单项")
	}
	if !run.Confirm("ALTROOT_YES", fmt.Sprintf(run.Tr("把默认启动切回 '%s'？"), orig)) {
		run.Die("已取消")
	}
	c := exec.Command(ab, "-p", orig)
	c.Env = append(os.Environ(), "ALTBOOT_YES=1")
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := c.Run(); err != nil {
		run.Die("altboot 失败: %v", err)
	}
	run.Info("已切回原系统")
}

// ---------- remove ----------

func cmdRemove(cfg config.Config) {
	warnStaleRdLvmLv()
	vg := detectVG(cfg)
	if !lvExists(vg, cfg.CloneLV) {
		run.Die("快照 LV 不存在")
	}
	form := formFromState(cfg)
	lvNames := vg + "/" + cfg.CloneLV
	if form.WithVar {
		lvNames += "、" + vg + "/" + form.VarLV
	}
	fmt.Printf(run.Tr("将删除: LV %s、GRUB 菜单项 '%s'、状态记录。\n"), lvNames, cfg.GrubTitle)
	if !run.Confirm("ALTROOT_YES", "确定删除快照？") {
		run.Die("已取消")
	}
	ensureUnmounted(cfg)
	// Delete the LVs BEFORE touching GRUB: grub-mkconfig runs
	// os-prober, which writes boot entries for every OS it finds
	// — including the one on the snapshot LV. The old order
	// (regenerate first, lvremove after) baked os-prober entries
	// pointing at the snapshot into grub.cfg, and they went
	// stale the moment the LV disappeared (seen on OL7: three
	// orphaned entries for the deleted altroot-root LV). With
	// the LV gone first, os-prober finds nothing and the
	// regenerated grub.cfg has no reference to it.
	if err := lvmLive("lvremove", "-y", vg+"/"+cfg.CloneLV); err != nil {
		run.Die("lvremove 失败: %v", err)
	}
	if form.WithVar {
		if lvExists(vg, form.VarLV) {
			if err := lvmLive("lvremove", "-y", vg+"/"+form.VarLV); err != nil {
				run.Die("lvremove 失败: %v", err)
			}
		} else {
			run.Warn("快照 /var LV %s 已不存在，跳过", form.VarLV)
		}
	}
	if altrootEntryPresent() {
		data, err := os.ReadFile(grubCustom)
		if err != nil {
			run.Die("读 %s 失败: %v", grubCustom, err)
		}
		var out []string
		skip := false
		for _, line := range strings.Split(string(data), "\n") {
			if strings.Contains(line, markerBegin) {
				skip = true
				continue
			}
			if strings.Contains(line, markerEnd) {
				skip = false
				continue
			}
			if !skip {
				out = append(out, line)
			}
		}
		if err := os.WriteFile(grubCustom, []byte(strings.Join(out, "\n")), 0755); err != nil {
			run.Die("写 %s 失败: %v", grubCustom, err)
		}
		if err := distro.UpdateGrub(); err != nil {
			run.Die("update-grub 失败: %v", err)
		}
		// Full-config ESP layout: entry must vanish there too,
		// unless UpdateGrub already regenerated that very file
		// (layouts where /boot holds no grub.cfg; see create).
		if espPath, ok := distro.FullEspGrubCfg(); ok && espPath != distro.GrubCfgPath() {
			syncEspGrub()
		}
		run.Info("GRUB 菜单项已删除")
	}
	os.Remove(cfg.StateFile)
	run.Info("remove 完成")
}

// ---------- 主流程 ----------

// snapshotVerbs are the subcommands of the snapshot group, in
// help order.
var snapshotVerbs = []string{
	"create", "sync", "status", "mount",
	"unmount", "activate", "deactivate", "remove",
}

func isSnapshotVerb(s string) bool {
	for _, v := range snapshotVerbs {
		if s == v {
			return true
		}
	}
	return false
}

// movedHint maps a pre-restructure invocation to its new form:
// the bare device path became "clone -t <device>", and the bare
// snapshot verbs moved under "snapshot". It returns the full
// replacement command line and true when the invocation uses a
// removed form; new forms and unrelated commands return false.
// There is deliberately no dual dispatch: callers print the hint
// and exit non-zero.
func movedHint(rest []string) (string, bool) {
	if len(rest) == 0 {
		return "", false
	}
	if strings.HasPrefix(rest[0], "/dev/") {
		hint := "altroot clone -t " + rest[0]
		if len(rest) > 1 {
			hint += " " + strings.Join(rest[1:], " ")
		}
		return hint, true
	}
	if isSnapshotVerb(rest[0]) {
		return "altroot snapshot " + strings.Join(rest, " "), true
	}
	return "", false
}

// target is where an argv (after -y/--yes stripping) routes.
type target struct {
	cmd  string   // clone, snapshot, backup, backups, rm-backup, restore, machine-id, help, version, usage, moved, unknown
	verb string   // snapshot subcommand when cmd == "snapshot"
	args []string // arguments after the command (and after the verb for snapshot)
	hint string   // replacement command line when cmd == "moved"
}

// route classifies an argv without touching the system, so the
// dispatch shape is unit-testable.
func route(rest []string) target {
	if len(rest) == 0 {
		return target{cmd: "usage"}
	}
	if hint, ok := movedHint(rest); ok {
		return target{cmd: "moved", hint: hint}
	}
	switch rest[0] {
	case "clone":
		return target{cmd: "clone", args: rest[1:]}
	case "snapshot":
		if len(rest) == 1 || rest[1] == "-h" || rest[1] == "--help" {
			return target{cmd: "usage"}
		}
		return target{cmd: "snapshot", verb: rest[1], args: rest[2:]}
	case "backup", "backups", "rm-backup", "restore":
		return target{cmd: rest[0], args: rest[1:]}
	case "machine-id":
		return target{cmd: "machine-id", args: rest[1:]}
	case "-h", "--help":
		return target{cmd: "help"}
	case "-V", "--version":
		return target{cmd: "version"}
	}
	return target{cmd: "unknown", args: rest}
}

// cloneArgs is the parsed form of: altroot clone -t <target> [flags].
type cloneArgs struct {
	target   string
	newVG    string
	bootMode string
	lvSizes  []string
	sync     bool // --sync: incremental re-sync of an existing clone
}

// parseError carries a printf-style message for run.Die at the
// call site, so parse failures keep the exact messages (and
// translations) of the pre-restructure inline parser.
type parseError struct {
	format string
	args   []any
}

func (e *parseError) Error() string { return fmt.Sprintf(e.format, e.args...) }

// parseCloneArgs parses the arguments after "clone": the target
// device given with -t/--target, plus --vg-name / --boot-mode= /
// --lv-size flags in any order. A positional target (the removed
// form "altroot clone /dev/sdX") is rejected with a migration
// hint naming the new form with the user's device filled in;
// -t together with a positional is an ambiguity error. There is
// deliberately no dual form.
func parseCloneArgs(args []string) (cloneArgs, error) {
	ca := cloneArgs{bootMode: "auto"}
	targetSet := false
	posIdx := -1
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "-t" || args[i] == "--target":
			if i+1 >= len(args) {
				return ca, &parseError{format: "-t/--target 需要目标盘设备路径，如 -t /dev/sdb"}
			}
			ca.target = args[i+1]
			targetSet = true
			i++
		case strings.HasPrefix(args[i], "--target="):
			ca.target = strings.TrimPrefix(args[i], "--target=")
			targetSet = true
		case args[i] == "--vg-name" && i+1 < len(args):
			ca.newVG = args[i+1]
			i++
		case strings.HasPrefix(args[i], "--boot-mode="):
			ca.bootMode = strings.TrimPrefix(args[i], "--boot-mode=")
			switch ca.bootMode {
			case "auto", "uefi", "bios":
			default:
				return ca, &parseError{format: "--boot-mode 只能是 auto|uefi|bios（收到 %q）", args: []any{ca.bootMode}}
			}
		case args[i] == "--lv-size" && i+1 < len(args):
			ca.lvSizes = append(ca.lvSizes, args[i+1])
			i++
		case strings.HasPrefix(args[i], "--lv-size="):
			ca.lvSizes = append(ca.lvSizes, strings.TrimPrefix(args[i], "--lv-size="))
		case args[i] == "--sync":
			ca.sync = true
		case strings.HasPrefix(args[i], "-"):
			return ca, &parseError{format: "未知参数 %s", args: []any{args[i]}}
		default:
			// A bare token is a positional argument (the
			// removed target form); remember the first one
			// and judge it after the scan.
			if posIdx < 0 {
				posIdx = i
			}
		}
	}
	if posIdx >= 0 {
		if targetSet {
			return ca, &parseError{format: "clone 同时给了 -t 与位置参数 %s，目标盘请只用 -t 指定", args: []any{args[posIdx]}}
		}
		hint := "altroot clone -t " + args[posIdx]
		var restArgs []string
		for j, a := range args {
			if j != posIdx {
				restArgs = append(restArgs, a)
			}
		}
		if len(restArgs) > 0 {
			hint += " " + strings.Join(restArgs, " ")
		}
		return ca, &parseError{format: "clone 的位置参数已取消：请改用 '%s'", args: []any{hint}}
	}
	if !targetSet {
		return ca, &parseError{format: "clone 需要用 -t 指定目标盘，如 altroot clone -t /dev/sdX（用 -h 看帮助）"}
	}
	if !strings.HasPrefix(ca.target, "/dev/") {
		return ca, &parseError{format: "clone 的目标必须是磁盘设备路径（/dev/...），收到 %s", args: []any{ca.target}}
	}
	return ca, nil
}

func dieParse(err error) {
	if pe, ok := err.(*parseError); ok {
		run.Die(pe.format, pe.args...)
	}
	run.Die("%v", err)
}

// runSnapshot executes a snapshot subcommand. The per-verb
// bodies are unchanged from the pre-restructure dispatch
// (including which verbs require root: status does not).
func runSnapshot(cfg config.Config, t target) {
	switch t.verb {
	case "create":
		run.NeedRoot()
		enforceLicense(license.OpProducing)
		withVar := len(t.args) > 0 && t.args[0] == "--with-var"
		cmdCreate(cfg, withVar)
	case "sync":
		run.NeedRoot()
		enforceLicense(license.OpProducing)
		cmdSync(cfg)
	case "status":
		cmdStatus(cfg)
	case "mount":
		run.NeedRoot()
		cmdMount(cfg, t.args)
	case "unmount":
		run.NeedRoot()
		cmdUnmount(cfg, t.args)
	case "activate":
		run.NeedRoot()
		cmdActivate(cfg)
	case "deactivate":
		run.NeedRoot()
		cmdDeactivate(cfg)
	case "remove":
		run.NeedRoot()
		cmdRemove(cfg)
	default:
		run.Die("未知 snapshot 子命令 %s（用 -h 看帮助）", t.verb)
	}
}

func main() {
	cfg := config.Load(confPath)
	run.InitLog(cfg.LogFile)

	args := os.Args[1:]
	var rest []string
	for _, a := range args {
		if a == "-y" || a == "--yes" {
			os.Setenv("ALTROOT_YES", "1")
			continue
		}
		rest = append(rest, a)
	}
	t := route(rest)
	switch t.cmd {
	case "usage", "help":
		usage()
	case "version":
		run.PrintVersion("altroot", version)
	case "moved":
		run.Die("'altroot %s' 已迁移：请改用 '%s'", rest[0], t.hint)
	case "clone":
		run.NeedRoot()
		ca, err := parseCloneArgs(t.args)
		if err != nil {
			dieParse(err)
		}
		enforceLicense(license.OpProducing)
		if ca.sync {
			if len(ca.lvSizes) > 0 {
				run.Die("--sync 不接受 --lv-size（增量同步不调整 LV 大小）")
			}
			run.Die("clone --sync 是企业版功能，开源客户端不包含；请联系 sales@xmweixun.com 了解企业版")
		} else {
			cmdDiskClone(cfg, ca.target, ca.newVG, os.Getenv("ALTROOT_YES") == "1", ca.bootMode, ca.lvSizes)
		}
	case "snapshot":
		runSnapshot(cfg, t)
	case "backup":
		enforceLicense(license.OpProducing)
		cmdBackup(t.args)
	case "backups":
		cmdBackups(t.args)
	case "rm-backup":
		cmdRmBackup(t.args)
	case "restore":
		cmdRestore(t.args)
	case "machine-id":
		cmdMachineID(t.args)
	default:
		run.Die("未知命令 %s（用 -h 看帮助）", rest[0])
	}
}
