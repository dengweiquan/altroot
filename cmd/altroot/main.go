// Command altroot manages a bootable LVM clone of the root filesystem
// (inspired by HP-UX DRD).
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

const version = "1.12.1"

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
		fmt.Printf(`Usage: altroot <option> [arguments]

The command line is HP-UX style: one single-letter option per action,
switches may cluster (-cuy). Write each option value separately,
place operands after all options, and use -- to end option scanning.

Actions:
  -c DEV            Clone the running system disk to DEV (an
                    independently bootable copy); with -u, re-sync an
                    existing clone on DEV. -g VG names the clone's VG,
                    -B MODE picks auto|uefi|bios (default auto), and
                    -L LV SIZE (repeatable) sizes its LVs.
  -C                Create the same-disk snapshot: LV + full copy,
                    rewrite fstab, add a GRUB entry; -w also clones
                    /var when it is a separate LV in the same VG
  -U                Incrementally sync the snapshot
  -q                Show the snapshot status
  -m [DIR]          Mount the snapshot at DIR (default: the configured
                    mount point) to inspect its contents
  -M [DIR]          Unmount a snapshot mounted with -m
  -a                Make the snapshot the default GRUB entry
                    (confirmation required)
  -A                Switch GRUB's default boot back to the original
  -x                Delete the snapshot (LV, GRUB entry and state;
                    confirmation required)
  -I                Show this machine's hardware anchors, host id and
                    license binding state
  -b [-n NAME]           Back up this system to the server (-s URL) or to a
                    local directory (-d DIR); -f overwrites an
                    existing backup of that name
  -l                List backups; -l -n NAME lists a backup's snapshots
  -r -n NAME        Delete a backup (with -S ID: just that snapshot,
                    server only)
  -R -n NAME DEV  Restore a backup onto disk DEV (whole disk wiped);
                    -g, -B, -L as for -c; -S ID restores that snapshot
                    (server only)

Backup destination (-b, -l, -r, -R):
  -s URL            altroot backup server; -t TOKEN (or ALTROOT_TOKEN),
                    -P PIN (TLS fingerprint), -i (allow HTTP or unverified TLS)
  -d DIR            local directory with the server's layout
  -o DIR            spool directory (default ALTROOT_SPOOL_DIR or
                    /var/tmp/altroot-restore)

Common:
  -y                Skip confirmation prompts (same as ALTROOT_YES=1)
  -h, --help        Show this help
  -V                Show version

Config: %s (built-in defaults apply when the file does not exist)
See man altroot for details
`, confPath)
		return
	}
	fmt.Printf(`用法: altroot <选项> [参数]

命令行采用 HP-UX 风格的单字母选项：每个操作一个字母，开关选项可连写
（-cuy）。选项值另写，位置参数放在选项之后，-- 结束选项区。

操作:
  -c 设备           把当前系统盘整盘克隆到设备（成为可独立启动的副本）；
                    加 -u 则把设备上既有的克隆增量再同步。-g VG 指定克隆的
                    VG 名，-B auto|uefi|bios 指定启动模式（缺省 auto），
                    -L LV 大小（可重复）指定各 LV 大小
  -C                建立同盘快照：建 LV 并全量拷贝、改 fstab、加 GRUB 菜单项；
                    -w：/var 为同 VG 独立 LV 时一并克隆
  -U                增量同步快照
  -q                显示快照状态
  -m [目录]         把快照挂载到目录（缺省为配置里的挂载点），便于检查内容
  -M [目录]         卸载之前用 -m 挂上的快照
  -a                把 GRUB 默认启动切到快照（重启后生效，需二次确认）
  -A                把 GRUB 默认启动切回原系统
  -x                删除快照（LV、GRUB 菜单项与状态，需二次确认）
  -I                显示本机硬件锚点、主机标识与许可证绑定状态
  -b [-n 名称]           把当前系统备份到服务器（-s URL）或本地目录（-d 目录）；
                    -f 覆盖已有同名备份
  -l                列出备份；-l -n 名称 列出该备份的全部快照
  -r -n 名称        删除备份（加 -S 快照ID 只删该快照，仅服务器）
  -R -n 名称 设备 把备份整盘恢复到设备（目标盘将被清空）；-g、-B、-L 同 -c；
                    -S 快照ID 恢复该快照而非最新（仅服务器模式）

备份位置（-b、-l、-r、-R）:
  -s URL            备份服务器；-t 令牌（或环境变量 ALTROOT_TOKEN），
                    -P 指纹（TLS 证书指纹），-i 允许 HTTP 或不验证 TLS
  -d 目录           布局与服务器数据目录相同的本地目录
  -o 目录           暂存目录（缺省环境变量 ALTROOT_SPOOL_DIR 或
                    /var/tmp/altroot-restore）

通用:
  -y                跳过二次确认（等同 ALTROOT_YES=1）
  -h, --help        显示本帮助
  -V                显示版本

配置: %s（不存在则用内置默认）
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
		run.Die("快照 LV 容量 %.1fG 小于源根已用 %.1fG：请调大 CLONE_SIZE（或先 altroot -x 再以更大尺寸 altroot -C）", float64(cloneBytes)/1e9, float64(usedBytes)/1e9)
	}
	run.Die("快照 /var LV 容量 %.1fG 小于源 /var 已用 %.1fG：请先 altroot -x 再以更大尺寸 altroot -C", float64(cloneBytes)/1e9, float64(usedBytes)/1e9)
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
		run.Info("%s 已有文件系统，跳过 mkfs（如需重建请先 altroot -x）", dev)
		existing, _ := run.Out("blkid", "-s", "TYPE", "-o", "value", dev)
		existing = strings.TrimSpace(existing)
		if warnMismatch {
			if fam := distro.Detect().Family; (fam == distro.RHEL || fam == distro.SUSE) && existing != "" && !sameFSType(existing, srcFSType) {
				run.Warn("快照文件系统是 %s、源根是 %s：两者共用 /boot 里的 initramfs，它可能没有 %s 驱动，快照将无法启动；建议 altroot -x 后重新 altroot -C（会按源根类型重建）", existing, srcFSType, existing)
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
	run.Warn("/var 未纳入快照、与源系统共享：在快照里安装/升级软件会改动源系统的 /var（rpm/dpkg 等软件数据库也在 /var 里），切回源后可能不一致；要隔离 /var，请 altroot -x 后改用 altroot -Cw")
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
			run.Die("已有单 LV 形态的快照（未含独立 /var）；要改用 --with-var 请先 altroot -x 再 altroot -C")
		}
		run.Die("已有 --with-var 形态的快照（含独立 /var LV %s）；本次未加 --with-var，请先 altroot -x 再 altroot -C，或加 --with-var 沿用", stateGet(cfg, "CLONE_VAR_LV"))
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
	run.Info("提示: 用 'altboot -N \"%s\"' 可只重启一次进快照验证", cfg.GrubTitle)
}

// ---------- sync ----------

func cmdSync(cfg config.Config) {
	vg := detectVG(cfg)
	if !lvExists(vg, cfg.CloneLV) {
		run.Die("快照 LV 不存在，请先 altroot -C")
	}
	form := formFromState(cfg)
	varDev := ""
	if form.WithVar {
		if !lvExists(vg, form.VarLV) {
			run.Die("状态记录为 --with-var 形态，但快照 /var LV %s 不存在；请 altroot -x 后重新 altroot -C", form.VarLV)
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
		run.Die("快照 LV 不存在，请先 altroot -C")
	}
	form := formFromState(cfg)
	dev := cloneDev(cfg, vg)
	varDev := ""
	if form.WithVar {
		if !lvExists(vg, form.VarLV) {
			run.Die("状态记录为 --with-var 形态，但快照 /var LV %s 不存在；请 altroot -x 后重新 altroot -C", form.VarLV)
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
		run.Die("快照 LV 不存在，请先 altroot -C")
	}
	if !altrootEntryPresent() {
		run.Die("GRUB 菜单项不存在，请先 altroot -C")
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

// cloneArgs stays the carrier cmdDiskClone and cmdCloneSync read, so
// those helpers keep their signatures; Parse fills it.
type cloneArgs struct {
	target   string
	newVG    string
	bootMode string
	lvSizes  []string
	sync     bool
}

func main() {
	o, err := Parse(os.Args[1:])
	if err != nil {
		run.Die("%v", err)
	}
	if o.Help {
		usage()
		return
	}
	if o.Version {
		run.PrintVersion("altroot", version)
		return
	}
	if o.Yes {
		os.Setenv("ALTROOT_YES", "1")
	}
	cfg := config.Load(confPath)
	run.InitLog(cfg.LogFile)
	yes := os.Getenv("ALTROOT_YES") == "1"
	ca := cloneArgs{target: o.Target, newVG: o.VG, bootMode: o.Boot, sync: o.Sync}
	for _, lv := range o.LVs {
		ca.lvSizes = append(ca.lvSizes, lv.LV+"="+lv.Size)
	}

	switch o.Op {
	case 'c':
		run.NeedRoot()
		enforceLicense(license.OpProducing)
		if o.Sync {
			run.Die("clone --sync 是企业版功能，开源客户端不包含；请联系 sales@xmweixun.com 了解企业版")
		} else {
			cmdDiskClone(cfg, ca.target, ca.newVG, yes, ca.bootMode, ca.lvSizes)
		}
	case 'C':
		run.NeedRoot()
		enforceLicense(license.OpProducing)
		cmdCreate(cfg, o.WithVar)
	case 'U':
		run.NeedRoot()
		enforceLicense(license.OpProducing)
		cmdSync(cfg)
	case 'q':
		cmdStatus(cfg)
	case 'm':
		run.NeedRoot()
		cmdMount(cfg, o.Operands)
	case 'M':
		run.NeedRoot()
		cmdUnmount(cfg, o.Operands)
	case 'a':
		run.NeedRoot()
		cmdActivate(cfg)
	case 'A':
		run.NeedRoot()
		cmdDeactivate(cfg)
	case 'x':
		run.NeedRoot()
		cmdRemove(cfg)
	case 'I':
		cmdMachineID()
	case 'b':
		enforceLicense(license.OpProducing)
		cmdBackup(o)
	case 'l':
		cmdBackups(o)
	case 'r':
		cmdRmBackup(o)
	case 'R':
		cmdRestore(o)
	default:
		run.Die("未知操作 -%c（用 -h 查看用法）", o.Op)
	}
}
