// disk.go: altroot clone -t /dev/sdX — whole-disk clone.
//
// Clones the running system disk to a target disk:
//
//	UEFI: sgdisk new GPT (ESP + /boot + LVM PV) -> fresh filesystems ->
//	      new VG (<src>-alt) -> per-LV rsync -> fstab rewrite ->
//	      chroot grub-install -> efibootmgr boot entry + EFI/BOOT fallback
//	BIOS: sgdisk new GPT (BIOS boot EF02 1M + /boot + LVM PV) ->
//	      same LV clone -> chroot grub-install --target=i386-pc
//	      (no ESP, no UEFI boot entry)
//
// The target boot mode follows the source layout by default
// (--boot-mode=auto) and can be forced to uefi|bios for cross-mode
// clones; missing GRUB modules for the target mode trigger an
// install prompt inside the chroot.
//
// Sizing: swap keeps its source size; data LVs keep their source
// size when the target fits them (never scaled up) and shrink
// proportionally (floor used*1.2) only when it does not. --lv-size
// and the interactive editor can override individual LV sizes.
// ESP//boot keep the source sizes. The target disk only needs to
// fit the used space, so cloning to a smaller disk works.
package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/dengweiquan/altroot/internal/config"
	"github.com/dengweiquan/altroot/internal/diskbackup"
	"github.com/dengweiquan/altroot/internal/distro"
	"github.com/dengweiquan/altroot/internal/run"
)

type lvClone struct {
	name    string // root
	lvPath  string // /dev/debian-vg/root
	fstype  string // ext4, xfs, swap
	mount   string // / ("" if not mounted)
	used    uint64 // bytes of filesystem usage (0 for swap)
	srcSize uint64 // source LV size in bytes
	tgtSize string // e.g. "3G"
	oldUUID string // source filesystem UUID ("" if unknown)
	newUUID string // target filesystem UUID after mkfs ("" until created)
	// LVM UUIDs of the LV itself, in raw (dashless) form as
	// embedded in /dev/disk/by-id/dm-uuid-LVM-… strings; these
	// are a different identifier from the filesystem UUIDs
	// above and are case-sensitive.
	oldLVUUID string // source LV UUID ("" if unknown)
	newLVUUID string // target LV UUID ("" until created)
}

type diskSrc struct {
	disk         string // /dev/sda
	diskBytes    uint64 // source disk size in bytes
	bios         bool   // running under legacy BIOS (no /sys/firmware/efi)
	espDev       string // /dev/sda1 (UEFI only)
	espMiB       uint64 // (UEFI only)
	espUUID      string // (UEFI only)
	biosBootPart string // /dev/sda1 BIOS boot partition, "" if none (BIOS only)
	mbr          bool   // source disk uses a DOS/MBR table (legacy BIOS only)
	bootDev      string // /dev/sda2
	bootMiB      uint64
	bootUUID     string
	bootFSType   string // source /boot filesystem type (ext4, xfs, ...)
	vg           string // debian-vg
	vgUUID       string // source VG UUID, raw (dashless) form
	lvs          []lvClone

	// Non-LVM (plain partition) layout — discoverSourceParts fills
	// these; the LVM path leaves them zero. In this layout vg is ""
	// and lvs holds one unit per cloned partition (name "p<N>",
	// lvPath = source partition device).
	parts        bool     // / is a plain partition, not an LV
	bootInRoot   bool     // /boot lives inside the root filesystem (no bootDev)
	skippedParts []string // unmounted partitions that were not cloned (for the report)
	swapfilePath string   // active swapfile inside a cloned unit ("" if none)
	swapfileSize uint64   // its size in bytes
}

func (lc lvClone) isSwap() bool { return lc.fstype == "swap" }

// checkTarget validates the target disk and returns its size in bytes.
func checkTarget(target string) uint64 {
	t, err := run.Out("lsblk", "-rno", "TYPE", target)
	if err != nil || strings.Fields(t)[0] != "disk" {
		run.Die("%s 不是磁盘设备", target)
	}
	out, _ := run.Out("lsblk", "-rno", "MOUNTPOINT", target)
	for _, m := range strings.Fields(out) {
		if m != "" {
			run.Die("%s 上有已挂载的分区，拒绝操作", target)
		}
	}
	// A target disk that is only one leg of a multi-disk VG must be
	// refused outright: wiping it would corrupt a VG whose other
	// legs live on other disks. (VGs lying wholly on the target are
	// fine — they are removed at wipe time, see cmdDiskClone.)
	if _, spanned := scanTargetVGs(target); len(spanned) > 0 {
		run.Die("%s 是 VG %s 的一部分，但该 VG 还横跨其他磁盘，擦除会破坏该 VG，拒绝操作",
			target, strings.Join(spanned, ", "))
	}
	sz, err := run.Out("blockdev", "--getsize64", target)
	if err != nil {
		run.Die("读 %s 大小失败: %v", target, err)
	}
	n, _ := strconv.ParseUint(strings.Fields(sz)[0], 10, 64)
	return n
}

// efiLoaderDir returns the EFI/<dir> component holding the bootloader on
// the mounted ESP (e.g. "debian", "redhat"), falling back to "debian".
func efiLoaderDir(espMount string) string {
	if loader := distro.FindEfiLoader(espMount); loader != "" {
		if p := strings.Split(loader, `\`); len(p) >= 3 {
			return p[2]
		}
	}
	return "debian"
}

// mountTmp mounts dev at a temp dir and returns the dir (caller unmounts).
func mountTmp(dev string) string {
	d, err := os.MkdirTemp("", "altroot-")
	if err != nil {
		run.Die("建临时挂载点失败: %v", err)
	}
	if err := run.Live("mount", dev, d); err != nil {
		os.Remove(d)
		run.Die("挂载 %s 失败: %v", dev, err)
	}
	return d
}

func umountDir(d string) {
	run.Live("umount", d)
	os.Remove(d)
}

// mkfsBoot formats the standalone /boot partition, preserving the
// source filesystem type: EL systems use an xfs /boot, Debian ext4.
// (Hardcoding ext4 — the old behaviour — silently changed the type
// on EL clones/restores.) Unknown types fall back to ext4 with a
// warning. Returns the type actually created.
func mkfsBoot(dev, fstype string) string {
	if fstype == "xfs" {
		if err := run.Live("mkfs.xfs", "-f", "-L", "boot-alt", dev); err != nil {
			run.Die("mkfs.xfs (/boot) 失败: %v", err)
		}
		return "xfs"
	}
	if fstype != "" && fstype != "ext4" {
		run.Warn("/boot 源文件系统为 %s（不支持原样重建），改用 ext4", fstype)
	}
	if err := run.Live("mkfs.ext4", "-F", "-L", "boot-alt", dev); err != nil {
		run.Die("mkfs.ext4 (/boot) 失败: %v", err)
	}
	return "ext4"
}

// treeMounts returns the mount points equal to or under root found
// in /proc/self/mounts content, deepest first (children before
// parents), so a whole mount tree can be torn down in order.
func treeMounts(mounts, root string) []string {
	var out []string
	for _, line := range strings.Split(mounts, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		mp := strings.ReplaceAll(f[1], `\040`, " ")
		if mp == root || strings.HasPrefix(mp, root+"/") {
			out = append(out, mp)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		di, dj := strings.Count(out[i], "/"), strings.Count(out[j], "/")
		if di != dj {
			return di > dj
		}
		return len(out[i]) > len(out[j])
	})
	return out
}

// umountTree unmounts everything mounted at or under root, deepest
// first, consulting the live mount table. Tools run inside the
// chroot (dracut, grub2-mkconfig/os-prober) can add their own
// submounts (e.g. fusectl under sys/) after our defers were
// registered, so a fixed unmount list leaves the tree behind on
// the source system; the live table is the only reliable list.
func umountTree(root string) {
	data, err := os.ReadFile("/proc/self/mounts")
	if err != nil {
		umountDir(root)
		return
	}
	for _, mp := range treeMounts(string(data), root) {
		run.Live("umount", mp)
	}
	// Anything still holding the root itself gets a lazy detach as
	// the last resort: the clone is finished by now, and leaving a
	// mounted clone tree on the source system is worse.
	if data, err := os.ReadFile("/proc/self/mounts"); err == nil {
		for _, mp := range treeMounts(string(data), root) {
			if mp == root {
				run.Warn("%s 卸载失败，改用 lazy 卸载", root)
				run.Live("umount", "-l", root)
			}
		}
	}
}

// resolveTargetBios decides the target disk's boot mode:
// "auto" follows the source layout, "uefi"/"bios" force it.
func resolveTargetBios(bootMode string, srcBios bool) bool {
	switch bootMode {
	case "bios":
		return true
	case "uefi":
		return false
	default: // "auto"
		return srcBios
	}
}

// defaultEspMiB is the ESP size used when the target is UEFI but the
// source disk has no ESP to copy the size from (e.g. BIOS source).
const defaultEspMiB = 512

// grubModulesPkg maps distro family + target mode to the package that
// provides the GRUB modules ("" when unknown). Only the payload *-bin
// packages are used: they carry /usr/lib/grub/<target> modules and
// never touch the bootloader config of the system they install into.
func grubModulesPkg(fam distro.Family, bios bool) string {
	switch fam {
	case distro.Debian:
		if bios {
			return "grub-pc-bin"
		}
		return "grub-efi-amd64-bin"
	case distro.RHEL:
		if bios {
			return "grub2-pc-modules"
		}
		return "grub2-efi-x64-modules"
	case distro.SUSE:
		if bios {
			return "grub2-i386-pc"
		}
		return "grub2-x86_64-efi"
	case distro.Arch:
		return "grub" // ships all platforms
	}
	return ""
}

// installCmdFor returns the package install command for the family.
func installCmdFor(fam distro.Family, pkg string) []string {
	switch fam {
	case distro.Debian:
		return []string{"sh", "-c", "apt-get update && apt-get install -y " + pkg}
	case distro.RHEL:
		if _, err := run.Out("sh", "-c", "command -v dnf"); err == nil {
			return []string{"dnf", "install", "-y", pkg}
		}
		return []string{"yum", "install", "-y", pkg}
	case distro.SUSE:
		return []string{"zypper", "install", "-y", pkg}
	case distro.Arch:
		return []string{"pacman", "-S", "--noconfirm", pkg}
	}
	return nil
}

// ensureGrubModules makes sure the chroot at rootMnt has the GRUB modules
// for the target boot mode (/usr/lib/grub/i386-pc or x86_64-efi). The
// clone tree is a copy of the source system, so a cross-mode clone
// (e.g. UEFI source -> BIOS target) is usually missing them. When they
// are missing the payload package is installed inside the chroot
// directly, with a notice — it is a hard prerequisite for installing
// GRUB for the target mode (declining could only abort the clone) and
// it lands in the clone tree only, never on the running host.
func ensureGrubModules(rootMnt string, tgtBios bool) {
	modDir := "/usr/lib/grub/x86_64-efi"
	modeName := "UEFI"
	if tgtBios {
		modDir = "/usr/lib/grub/i386-pc"
		modeName = "BIOS"
	}
	check := func() bool {
		return run.Live("chroot", rootMnt, "test", "-f", modDir+"/normal.mod") == nil
	}
	if check() {
		return
	}
	fam := distro.Detect().Family
	pkg := grubModulesPkg(fam, tgtBios)
	if pkg == "" {
		run.Die("clone 目标是 %s 模式，但 clone 内缺少 GRUB %s 模块（%s），且无法判断发行版的安装包名；请手工安装后重跑",
			modeName, modeName, modDir)
	}
	cmd := installCmdFor(fam, pkg)
	if cmd == nil {
		run.Die("clone 目标是 %s 模式，但 clone 内缺少 GRUB 模块（%s）；请在 clone 系统内安装 %s 后重跑",
			modeName, modDir, pkg)
	}
	run.Info("clone 内缺少 %s 模式的 GRUB 模块（%s 未安装），直接在 clone 内安装 %s ...", modeName, pkg, pkg)
	installArgs := append([]string{"chroot", rootMnt}, cmd...)
	if err := run.Live(installArgs[0], installArgs[1:]...); err != nil {
		run.Die("安装 %s 失败: %v；请检查网络/软件源后手工安装再重跑", pkg, err)
	}
	if !check() {
		run.Die("安装了 %s 但 %s 仍缺失，请手工处理后重跑", pkg, modDir)
	}
	run.Info("已装好 %s 模式的 GRUB 模块", modeName)
}

// cmdDiskClone implements: altroot clone -t /dev/sdX [-y] [--vg-name NAME] [--boot-mode=auto|uefi|bios] [--lv-size LV=SIZE]...
// The layout of / decides the path: an LV root takes the LVM clone
// below; a plain-partition root takes cmdDiskCloneParts (parts.go).
func cmdDiskClone(cfg config.Config, target string, newVG string, yes bool, bootMode string, lvSizeFlags []string) {
	if yes {
		os.Setenv("ALTROOT_YES", "1")
	}
	// Tool preflight before anything else — in particular before
	// the target disk is validated, let alone wiped (precheck.go).
	precheckEarly(bootMode, diskbackup.RootOnLVM())
	tgtBytes := checkTarget(target)
	if !diskbackup.RootOnLVM() {
		cmdDiskCloneParts(cfg, target, newVG, yes, bootMode, lvSizeFlags, tgtBytes)
		return
	}
	libSrc, err := diskbackup.Discover(bootMode)
	if err != nil {
		run.Die("%v", err)
	}
	src := diskSrcFrom(libSrc)
	if newVG == "" {
		newVG = src.vg + "-alt"
	}
	// Safety: the clone VG must never be the source VG.
	if newVG == src.vg {
		run.Die("目标 VG 名 %q 与源 VG 相同，拒绝执行", newVG)
	}

	// Target boot mode: "auto" follows the source layout, "uefi"/"bios"
	// force the target disk's layout (cross-mode clone).
	tgtBios := resolveTargetBios(bootMode, src.bios)
	// Target partition-1 size: 1M BIOS boot partition, or the ESP size
	// (copied from source; 512M default when the source has no ESP).
	tgtP1MiB := uint64(1)
	if !tgtBios {
		tgtP1MiB = src.espMiB
		if tgtP1MiB == 0 {
			tgtP1MiB = defaultEspMiB
		}
	}
	if tgtBios && !src.bios {
		run.Info("目标启动模式: BIOS（源系统为 UEFI）")
	} else if !tgtBios && src.bios {
		run.Info("目标启动模式: UEFI（源系统为 BIOS）")
	}

	// Full preflight with the resolved mode and filesystem set,
	// still before the plan is shown or the target is touched.
	precheckInstall(tgtBios, unitFsTypes(src.lvs, src.bootFSType, true), true)

	// LV sizing (rules in sizing.go): swap keeps its source size; data
	// LVs keep their source size when the target VG fits them (never
	// scaled up) and shrink proportionally only when the target is
	// smaller. --lv-size overrides and the interactive editor can
	// adjust individual LVs on top of the defaults.
	ceilGiB := func(b uint64) uint64 { return (b + (1 << 30) - 1) >> 30 }
	// Space for the new VG: disk minus partition 1, /boot and GPT/LVM slack.
	slack := uint64(64 << 20)
	tgtVG := tgtBytes
	if ov := ((tgtP1MiB + src.bootMiB) << 20) + slack; tgtVG > ov {
		tgtVG -= ov
	}
	fixedNeed := ((tgtP1MiB + src.bootMiB) << 20) + slack

	ovr, err := parseLVSizeFlags(lvSizeFlags)
	if err != nil {
		run.Die("%v", err)
	}
	sizes, err := planLVSizes(src.lvs, tgtVG, ovr)
	if err != nil {
		run.Die("%v", err)
	}
	swapUserSet := false
	for _, lc := range src.lvs {
		if lc.isSwap() {
			if _, ok := ovr[lc.name]; ok {
				swapUserSet = true
			}
		}
	}

	plans := make([]plan, len(src.lvs))
	applySizes := func() {
		for i := range src.lvs {
			src.lvs[i].tgtSize = fmt.Sprintf("%dB", sizes[i])
			plans[i] = plan{src.lvs[i], sizes[i]}
		}
	}
	applySizes()
	totalLV := func() uint64 {
		var n uint64
		for _, s := range sizes {
			n += s
		}
		return n
	}
	calcNeed := func() uint64 { return fixedNeed + totalLV() }
	printPlan := func() {
		fmt.Printf(run.Tr("源盘: %s (VG %s)  ->  目标盘: %s (%dG)\n"), src.disk, src.vg, target, tgtBytes>>30)
		if tgtBios {
			fmt.Printf(run.Tr("新 VG: %s   BIOS boot: %dM   /boot: %dM\n"), newVG, tgtP1MiB, src.bootMiB)
		} else {
			fmt.Printf(run.Tr("新 VG: %s   ESP: %dM   /boot: %dM\n"), newVG, tgtP1MiB, src.bootMiB)
		}
		fmt.Println(run.Tr("LV 规划:"))
		for _, p := range plans {
			if p.lc.isSwap() {
				fmt.Printf(run.Tr("  %-10s swap  %s\n"), p.lc.name, diskbackup.Human(p.bytes))
			} else {
				fmt.Printf(run.Tr("  %-10s %-6s 已用 %-8s -> %s\n"), p.lc.name, p.lc.fstype,
					diskbackup.Human(p.lc.used), diskbackup.Human(p.bytes))
			}
		}
		fmt.Printf(run.Tr("共需约 %dG，目标盘 %dG\n"), ceilGiB(calcNeed()), tgtBytes>>30)
		if totalLV() <= tgtVG {
			if free := tgtVG - totalLV(); free >= 1<<30 {
				fmt.Printf(run.Tr("新 VG 尚余约 %dG 未分配（克隆后可用 lvextend 给任意 LV 扩容）\n"), free>>30)
			}
		}
	}

	need := calcNeed()
	planShown := false
	if !yes && len(lvSizeFlags) == 0 {
		// Interactive: show the default plan and offer per-LV editing.
		// When the defaults do not fit, go straight into the editor so
		// the user can shrink LVs themselves (swap included).
		printPlan()
		planShown = true
		edit := need > tgtBytes
		if edit {
			run.Info("默认规划超出目标盘空间，请在下面缩小 LV 大小（Ctrl+C 取消）")
		} else {
			edit = run.Confirm("ALTROOT_YES", "是否调整各 LV 大小？")
		}
		if edit {
			editLVSizes(src.lvs, sizes, tgtVG)
			swapUserSet = true
			applySizes()
			need = calcNeed()
			printPlan()
		}
	}
	if need > tgtBytes && !swapUserSet {
		// Offer to shrink swap to make it fit.
		swapIdx := -1
		for i := range src.lvs {
			if src.lvs[i].isSwap() {
				swapIdx = i
				break
			}
		}
		if swapIdx >= 0 {
			excess := need - tgtBytes
			var shrinkToGiB uint64
			if excess < sizes[swapIdx] {
				shrinkToGiB = (sizes[swapIdx] - excess) >> 30 // round down
			}
			if shrinkToGiB >= 1 {
				if !planShown {
					printPlan()
					planShown = true
				}
				if run.Confirm("ALTROOT_YES", fmt.Sprintf(run.Tr("目标盘空间不足（需约 %dG，目标盘 %dG）: 将 swap 从 %s 缩小到 %dG 即可装下，是否继续？"),
					ceilGiB(need), tgtBytes>>30, diskbackup.Human(sizes[swapIdx]), shrinkToGiB)) {
					sizes[swapIdx] = shrinkToGiB << 30
					applySizes()
					need = calcNeed()
				}
			}
		}
	}
	need = calcNeed()
	if need > tgtBytes {
		var swapBytes uint64
		for i := range src.lvs {
			if src.lvs[i].isSwap() {
				swapBytes += sizes[i]
			}
		}
		run.Die("目标盘空间不足: 共需约 %dG，目标盘 %dG（其中 swap 占 %s；数据 LV 下限为已用×1.2）",
			ceilGiB(need), tgtBytes>>30, diskbackup.Human(swapBytes))
	}
	if !planShown {
		printPlan()
	}
	if !run.Confirm("ALTROOT_YES", fmt.Sprintf(run.Tr("将清空 %s 并写入克隆，继续？"), target)) {
		run.Die("已取消")
	}

	tgtP1, tgtBoot, tgtPV := prepareTargetDisk(target, newVG, tgtBios, tgtP1MiB, src.bootMiB, tgtBytes)

	// 2. Filesystems on partition 1 (ESP only) and /boot.
	if tgtBios {
		run.Info("建文件系统 (/boot；p1 为 BIOS boot 分区，无文件系统)...")
	} else {
		run.Info("建文件系统 (ESP, /boot)...")
	}
	newEspUUID := ""
	if !tgtBios {
		if err := run.Live("mkfs.vfat", "-F32", "-n", "ESP-ALT", tgtP1); err != nil {
			run.Die("mkfs.vfat 失败: %v", err)
		}
		newEspUUID, _ = run.Out("blkid", "-s", "UUID", "-o", "value", tgtP1)
	}
	mkfsBoot(tgtBoot, src.bootFSType)
	newBootUUID, _ := run.Out("blkid", "-s", "UUID", "-o", "value", tgtBoot)

	// 3. Copy ESP (UEFI target, when the source has one) and /boot file trees.
	srcEfiDir := ""
	if tgtBios {
		run.Info("拷贝 /boot...")
	} else if src.espDev != "" {
		run.Info("拷贝 ESP 和 /boot...")
		srcESP := mountTmp(src.espDev)
		dstESP := mountTmp(tgtP1)
		if err := run.Live("cp", "-a", srcESP+"/.", dstESP+"/"); err != nil {
			umountDir(srcESP)
			umountDir(dstESP)
			run.Die("拷贝 ESP 失败: %v", err)
		}
		// Which EFI/<dir> holds the source bootloader (debian/redhat/...)?
		// Needed later to copy shim next to the new altroot loader.
		srcEfiDir = efiLoaderDir(srcESP)
		run.Info("源 ESP bootloader 目录: EFI/%s", srcEfiDir)
		umountDir(srcESP)
		// keep dstESP mounted for the shim copy later? unmount now, remount when needed.
		umountDir(dstESP)
	} else {
		run.Info("拷贝 /boot...（源盘无 ESP，目标 ESP 为空）")
	}

	srcBoot := mountTmp(src.bootDev)
	dstBoot := mountTmp(tgtBoot)
	if err := copyTree(srcBoot, dstBoot, copyOpts{hardlinks: false, oneFS: false}); err != nil {
		umountDir(srcBoot)
		umountDir(dstBoot)
		run.Die("拷贝 /boot 失败: %v", err)
	}
	umountDir(srcBoot)
	umountDir(dstBoot)

	// 4. LVM on target.
	run.Info("建 LVM (VG %s)...", newVG)
	// Erase any stale PV signature inside the partition (a previous
	// clone's LVM metadata survives whole-disk wipefs), then force-create.
	run.Live("wipefs", "-a", tgtPV)
	if err := lvmLive("pvcreate", "-ff", "-y", tgtPV); err != nil {
		run.Die("pvcreate 失败: %v", err)
	}
	if err := lvmLive("vgcreate", newVG, tgtPV); err != nil {
		run.Die("vgcreate 失败: %v", err)
	}
	newLV := map[string]string{} // lv name -> new /dev path
	for i := range plans {
		lc := &plans[i].lc
		dev := "/dev/" + newVG + "/" + lc.name
		newLV[lc.name] = dev
		run.Info("建 LV %s (%s)...", dev, lc.tgtSize)
		// -W y like the same-disk provision: the target disk may
		// have held filesystems before (re-clone), and stale
		// signatures on the fresh LVs' extents would otherwise
		// abort lvcreate non-interactively. The wipe itself was
		// confirmed up front, so answering LVM's wipe prompt is
		// safe.
		if err := lvmLive("lvcreate", "-y", "-W", "y", "-L", lc.tgtSize, "-n", lc.name, newVG); err != nil {
			run.Die("lvcreate %s 失败: %v", lc.name, err)
		}
		lc.newLVUUID = diskbackup.RawUUID(diskbackup.LvUUIDOf(dev))
		if lc.isSwap() {
			if err := run.Live("mkswap", dev); err != nil {
				run.Die("mkswap 失败: %v", err)
			}
			if u, err := run.Out("blkid", "-s", "UUID", "-o", "value", dev); err == nil {
				lc.newUUID = u
			}
			continue
		}
		mkfs := "mkfs.ext4"
		mkfsArgs := []string{"-F", dev}
		if lc.fstype == "xfs" {
			mkfs, mkfsArgs = "mkfs.xfs", []string{"-f", dev}
		}
		if err := run.Live(mkfs, mkfsArgs...); err != nil {
			run.Die("mkfs %s 失败: %v", dev, err)
		}
		if u, err := run.Out("blkid", "-s", "UUID", "-o", "value", dev); err == nil {
			lc.newUUID = u
		}
		// Copy content LV by LV.
		dst := mountTmp(dev)
		run.Info("拷贝 %s (%s) -> %s ...", lc.lvPath, lc.mount, dev)
		if err := copyTree(lc.mount, dst, copyOpts{hardlinks: true, oneFS: true}); err != nil {
			umountDir(dst)
			run.Die("拷贝 LV %s 失败: %v", lc.name, err)
		}
		umountDir(dst)
	}
	run.Info("LV 内容拷贝完成")

	finalizeInstall(src, target, newVG, tgtBios, plans, newLV, tgtP1, tgtBoot, newEspUUID, newBootUUID, srcEfiDir)

	// Record the clone fingerprint in the cloned root: clone
	// --sync will only ever sync a target carrying it, with a
	// source VG (name + UUID) matching the live system.
	for _, p := range plans {
		if p.lc.mount != "/" {
			continue
		}
		fp := &cloneFingerprint{
			Kind: cloneFPKind, ToolVersion: version,
			SourceVG: src.vg, SourceVGUUID: diskbackup.VgUUIDOf(src.vg), SourceDisk: src.disk,
			TargetVG: newVG, TargetDisk: target,
			CreatedAt: utcNow(),
		}
		mnt := mountTmp(newLV[p.lc.name])
		if err := fp.write(mnt); err != nil {
			umountDir(mnt)
			run.Die("写入克隆指纹失败: %v", err)
		}
		umountDir(mnt)
		run.Info("克隆指纹已写入（%s，日后可用 altroot clone -t %s --sync 增量同步）", cloneFPName, target)
	}

	rootLV := ""
	for _, p := range plans {
		if p.lc.mount == "/" {
			rootLV = p.lc.name
		}
	}
	run.Info("整盘克隆完成：%s -> %s（新 VG %s）", src.disk, target, newVG)
	if !printCrossModeRunbook(target, tgtBios, lvmRootSpec(newVG, rootLV)) && !tgtBios {
		run.Info("用 'altboot -p %s' 切换启动盘，或 'altboot' 查看", target)
	}
}

// prepareTargetDisk performs step 1 of a whole-disk install: remove
// VGs lying wholly on the target (refusing multi-disk VGs), wipe
// the disk and write the GPT layout (p1 = ESP or BIOS boot, p2 =
// /boot, p3 = LVM PV). Shared by the disk clone and network restore.
func prepareTargetDisk(target, newVG string, tgtBios bool, tgtP1MiB, bootMiB, tgtBytes uint64) (string, string, string) {
	// 1. Wipe + partition.
	run.Info("清空 %s 并分区...", target)
	// Re-scan the VGs touching the target (state may have changed
	// while the confirmation prompt was open): refuse multi-disk
	// VGs again, and remove VGs lying wholly on the target —
	// deactivation alone is not enough, because the VG stays in
	// LVM's view (and its PV label survives repartitioning at the
	// same offset), which makes the later pvcreate refuse the disk.
	// The same-name cleanup below remains as a fallback for VGs the
	// scan could not see (e.g. a transient pvs read failure).
	removeContainedVGs(target)
	// If a previous clone VG with the same name exists (e.g. re-cloning
	// to the same disk), remove it first so pvcreate/vgcreate succeed.
	// Only auto-remove when ALL its PVs live on the target disk (i.e. it
	// really is a previous clone of this disk); a same-named VG elsewhere
	// is never touched.
	if out, err := run.Out("vgs", "--noheadings", "-o", "vg_name", newVG); err == nil && strings.TrimSpace(out) == newVG {
		pvOut, _ := run.Out("pvs", "--noheadings", "-o", "pv_name", newVG)
		for _, pv := range strings.Fields(pvOut) {
			pvDisk, err := diskbackup.DiskOf(pv)
			if err != nil {
				run.Die("%v", err)
			}
			if pvDisk != target {
				run.Die("已存在名为 %s 的 VG，但其 PV %s 不在目标盘上，拒绝删除；请换个 --vg-name", newVG, pv)
			}
		}
		run.Info("发现旧 clone VG %s，先删除...", newVG)
		lvmLive("vgchange", "-an", newVG)
		if err := lvmLive("vgremove", "-f", newVG); err != nil {
			run.Die("删除旧 VG %s 失败: %v", newVG, err)
		}
	}
	// Clean up stale /dev/<vg> remnants from an interrupted activation
	// (orphan dm devices + half-created symlinks that block vgcreate even
	// though LVM no longer knows the VG).
	if st, err := os.Stat("/dev/" + newVG); err == nil && st.IsDir() {
		run.Info("发现残留的 /dev/%s，清理孤儿设备...", newVG)
		esc := strings.ReplaceAll(newVG, "-", "--")
		if out, err := run.Out("dmsetup", "ls"); err == nil {
			for _, line := range strings.Split(out, "\n") {
				name := strings.Fields(line)
				if len(name) > 0 && strings.HasPrefix(name[0], esc+"-") {
					run.Live("dmsetup", "remove", name[0])
				}
			}
		}
		os.RemoveAll("/dev/" + newVG)
	}
	if err := run.Live("wipefs", "-a", target); err != nil {
		run.Die("wipefs 失败: %v", err)
	}
	// Partition natively (writeGPT) — sgdisk/gdisk is no longer
	// required (it is missing from stock EL7 installs entirely).
	p1Type, p1Name := diskbackup.EspTypeGUID, "EFI System"
	if tgtBios {
		p1Type, p1Name = diskbackup.BiosBootTypeGUID, "biosboot"
	}
	specs := []gptPartSpec{
		{TypeGUID: p1Type, Name: p1Name, SizeBytes: tgtP1MiB << 20},
		{TypeGUID: linuxFsGUID, Name: "boot", SizeBytes: bootMiB << 20},
		{TypeGUID: linuxLVMGUID, Name: "lvm", SizeBytes: 0},
	}
	if err := writeGPT(target, logicalSectorSize(target), tgtBytes, specs); err != nil {
		run.Die("写入目标盘 GPT 失败: %v", err)
	}
	if err := run.Live("partprobe", target); err != nil {
		run.Live("partx", "-u", target)
	}
	run.Live("udevadm", "settle")
	tgtP1, tgtBoot, tgtPV := target+"1", target+"2", target+"3"
	// nvme/mmcblk style: /dev/nvme0n1p1
	if _, err := os.Stat(tgtP1); err != nil {
		tgtP1, tgtBoot, tgtPV = target+"p1", target+"p2", target+"p3"
	}

	return tgtP1, tgtBoot, tgtPV
}

// removeContainedVGs deletes the VGs lying wholly on the target
// disk, refusing (again) any VG that spans other disks. A stale VG
// left on the target would otherwise confuse both the LVM path
// (its PV label survives repartitioning at the same offset, making
// pvcreate refuse the disk) and the partition path (the running
// system keeps seeing the old VG's devices).
func removeContainedVGs(target string) {
	contained, spanned := scanTargetVGs(target)
	if len(spanned) > 0 {
		run.Die("%s 是 VG %s 的一部分，但该 VG 还横跨其他磁盘，擦除会破坏该 VG，拒绝操作",
			target, strings.Join(spanned, ", "))
	}
	for _, vg := range contained {
		run.Info("目标盘上的 VG %s 完全位于目标盘上，先删除...", vg)
		lvmLive("vgchange", "-an", vg)
		if err := lvmLive("vgremove", "-f", vg); err != nil {
			run.Die("删除目标盘上的 VG %s 失败（可能有 LV 正在被使用）: %v", vg, err)
		}
	}
}

// plan pairs a source LV with its planned target size in bytes.
type plan struct {
	lc    lvClone
	bytes uint64
}

// finalizeInstall performs the source-agnostic tail of a whole-disk
// install on an already-populated target disk: mount the new tree,
// rewrite its fstab, rebuild the initramfs, install GRUB and finish
// the UEFI boot setup. Used by both the disk clone (content copied
// from the running system) and network restore (content downloaded
// from an altserver backup). src carries the ORIGINAL system's
// identity (VG name, old UUIDs) for the fstab rewrite.
//
// Identity is deliberately NOT rewritten here: a license binds to
// hardware anchors, not to a file on the disk, so the rsync copy
// carrying the source's license file over is correct — the same
// host booting from its clone disk still matches its anchors,
// and a clone disk moved to another machine matches nothing
// there. (An earlier design regenerated a random machine secret
// on clone finalize; that misjudged the same host on its clone
// disk as a new machine and is gone with the secret itself.)
func finalizeInstall(src diskSrc, target, newVG string, tgtBios bool, plans []plan, newLV map[string]string, tgtP1, tgtBoot, newEspUUID, newBootUUID, srcEfiDir string) {
	// 5. Mount clone tree: root + /boot (+ ESP on UEFI targets).
	var rootMnt string
	for _, p := range plans {
		if p.lc.mount == "/" {
			rootMnt = mountTmp(newLV[p.lc.name])
		}
	}
	if rootMnt == "" {
		run.Die("内部错误：没找到 / 对应的新 LV")
	}
	// The whole target tree (LV mounts, /boot, ESP, chroot binds) is
	// torn down from the live mount table at exit: chroot tools can
	// add submounts of their own, which a fixed defer list misses.
	defer umountTree(rootMnt)
	bootMnt := filepath.Join(rootMnt, "boot")
	espMnt := ""
	if !tgtBios {
		espMnt = filepath.Join(bootMnt, "efi")
	}
	// tgtBoot == "" means /boot lives inside the root filesystem
	// (partition layout without a separate /boot): nothing to mount,
	// the directory is part of the root tree already.
	if tgtBoot != "" {
		if err := run.Live("mount", tgtBoot, bootMnt); err != nil {
			run.Die("挂载 clone /boot 失败: %v", err)
		}
	}
	if !tgtBios {
		// Create the ESP mountpoint AFTER /boot is mounted: a BIOS
		// source's /boot contains no efi/ directory (a UEFI source's
		// does, which masked this ordering bug until cross-mode clones).
		os.MkdirAll(espMnt, 0755)
		if err := run.Live("mount", tgtP1, espMnt); err != nil {
			run.Die("挂载 clone ESP 失败: %v", err)
		}
	}

	// 6. Rewrite clone fstab.
	// Build old->new UUID map: every cloned filesystem got a fresh UUID
	// from mkfs, so any UUID= reference in the clone's fstab must follow
	// (Debian's default fstab uses UUID= for / and swap).
	uuidMap := map[string]string{}
	addUUID := func(old, new string) {
		if old != "" && new != "" && old != new {
			uuidMap[strings.ToLower(old)] = new
		}
	}
	addUUID(src.espUUID, newEspUUID)
	addUUID(src.bootUUID, newBootUUID)
	for _, p := range plans {
		addUUID(p.lc.oldUUID, p.lc.newUUID)
	}
	fstab := filepath.Join(rootMnt, "etc", "fstab")
	// Build mountpoint -> fstype map for the NEW partitions/LVs
	// (fstab rewrite must use actual new types, not the source's)
	bootType := src.bootFSType
	if bootType != "xfs" {
		bootType = "ext4" // mkfsBoot's fallback for unknown types
	}
	fstypeMap := map[string]string{
		"/boot": bootType,
	}
	if !tgtBios {
		fstypeMap["/boot/efi"] = "vfat"
	}
	for _, p := range plans {
		if p.lc.isSwap() {
			fstypeMap[p.lc.mount] = "swap"
		} else if p.lc.fstype != "" {
			fstypeMap[p.lc.mount] = p.lc.fstype
		}
	}
	// Also query actual types via blkid as fallback (more reliable)
	if tgtBoot != "" {
		if t, _ := run.Out("blkid", "-s", "TYPE", "-o", "value", tgtBoot); t != "" {
			fstypeMap["/boot"] = strings.TrimSpace(t)
		}
	}
	if t, _ := run.Out("blkid", "-s", "TYPE", "-o", "value", tgtP1); t != "" && !tgtBios {
		fstypeMap["/boot/efi"] = strings.TrimSpace(t)
	}
	for _, p := range plans {
		if dev, ok := newLV[p.lc.name]; ok && !p.lc.isSwap() {
			if t, _ := run.Out("blkid", "-s", "TYPE", "-o", "value", dev); t != "" {
				fstypeMap[p.lc.mount] = strings.TrimSpace(t)
			}
		}
	}
	// Partition layout: fstab may name the source partitions by
	// device path (/dev/sda3); map each cloned source device to its
	// new UUID= spec. UUID= entries are covered by uuidMap.
	var devMap map[string]string
	if src.parts {
		devMap = map[string]string{}
		for _, p := range plans {
			if p.lc.newUUID != "" {
				devMap[p.lc.lvPath] = "UUID=" + p.lc.newUUID
			}
		}
		if src.bootDev != "" && newBootUUID != "" {
			devMap[src.bootDev] = "UUID=" + newBootUUID
		}
		if src.espDev != "" && newEspUUID != "" {
			devMap[src.espDev] = "UUID=" + newEspUUID
		}
	}
	// PARTUUID map: every cloned partition got a fresh unique GUID
	// when the target GPT was written, so a PARTUUID= reference in
	// the clone's fstab must follow it to the target partition. The
	// pairs are the partitions whose contents were cloned (ESP/BIOS
	// boot, /boot, and — partition layout — each cloned unit); the
	// PARTUUIDs themselves are read from the two partition tables
	// via blkid. A pair whose either side cannot be read (e.g. the
	// source disk is gone at restore time) simply drops out.
	partUUIDMap := map[string]string{}
	addPartUUID := func(srcDev, tgtDev string) {
		if srcDev == "" || tgtDev == "" {
			return
		}
		old, err1 := run.Out("blkid", "-s", "PARTUUID", "-o", "value", srcDev)
		new, err2 := run.Out("blkid", "-s", "PARTUUID", "-o", "value", tgtDev)
		old, new = strings.TrimSpace(old), strings.TrimSpace(new)
		if err1 == nil && err2 == nil && old != "" && new != "" && !strings.EqualFold(old, new) {
			partUUIDMap[strings.ToLower(old)] = new
		}
	}
	addPartUUID(src.espDev, tgtP1)
	addPartUUID(src.biosBootPart, tgtP1)
	addPartUUID(src.bootDev, tgtBoot)
	if src.parts {
		for _, p := range plans {
			addPartUUID(p.lc.lvPath, newLV[p.lc.name])
		}
	}
	dm := buildDMRemap(src, newVG, plans)
	rewriteFstab(fstab, src, newVG, uuidMap, fstypeMap, tgtBios, newEspUUID, devMap, partUUIDMap, dm)
	// The guard's keep-set: devices and UUIDs that exist in the clone.
	keep := fstabKeep{devices: map[string]bool{}, uuids: map[string]bool{}, partuuids: map[string]bool{}, lvUUIDs: map[string]bool{}}
	for _, p := range plans {
		if p.lc.newLVUUID != "" {
			keep.lvUUIDs[p.lc.newLVUUID] = true
		}
	}
	if dm != nil {
		keep.vgUUID = dm.newVGUUID
	}
	for _, np := range partUUIDMap {
		keep.partuuids[strings.ToLower(np)] = true
	}
	for _, nu := range uuidMap {
		keep.uuids[strings.ToLower(nu)] = true
	}
	if newEspUUID != "" {
		keep.uuids[strings.ToLower(newEspUUID)] = true
	}
	if newBootUUID != "" {
		keep.uuids[strings.ToLower(newBootUUID)] = true
	}
	if src.parts {
		for _, dev := range newLV {
			keep.devices[dev] = true
		}
		if tgtBoot != "" {
			keep.devices[tgtBoot] = true
		}
		if !tgtBios {
			keep.devices[tgtP1] = true
		}
	} else {
		for lv := range newLV {
			keep.devices["/dev/mapper/"+dmEscape(newVG)+"-"+dmEscape(lv)] = true
			keep.devices["/dev/"+newVG+"/"+lv] = true
		}
	}
	guardFstab(fstab, keep, uuidMap)

	// RHEL family: GRUB_CMDLINE_LINUX and BLS entries are copied from the
	// source; re-point their VG references at the new VG (see fixBootEntryVGs).
	// The rd.lvm.lv fixup needs the root LV's name and the set of LV
	// names the new VG will have — exactly the plan list.
	var oldSwapUUID, newSwapUUID, rootLV string
	targetLVs := map[string]bool{}
	for _, p := range plans {
		targetLVs[p.lc.name] = true
		if p.lc.mount == "/" {
			rootLV = p.lc.name
		}
		if p.lc.isSwap() {
			oldSwapUUID, newSwapUUID = p.lc.oldUUID, p.lc.newUUID
		}
	}
	fixBootEntryVGs(rootMnt, src.vg, newVG, rootLV, targetLVs, oldSwapUUID, newSwapUUID)
	if src.parts {
		// No VG references exist; boot entries instead carry the
		// source filesystems' UUIDs (root=UUID=..., resume=UUID=...),
		// which must follow the freshly created filesystems.
		fixBootEntryUUIDs(rootMnt, uuidMap)
	}

	// Point the clone's hibernate-resume config at the new swap UUID,
	// otherwise the rebuilt initramfs would resume from the source disk.
	for _, p := range plans {
		lc := p.lc
		if !lc.isSwap() || lc.oldUUID == "" || lc.newUUID == "" || lc.oldUUID == lc.newUUID {
			continue
		}
		resumePath := filepath.Join(rootMnt, "etc", "initramfs-tools", "conf.d", "resume")
		if data, err := os.ReadFile(resumePath); err == nil {
			newData := strings.ReplaceAll(string(data), lc.oldUUID, lc.newUUID)
			newData = strings.ReplaceAll(newData, strings.ToLower(lc.oldUUID), lc.newUUID)
			if newData != string(data) {
				if err := os.WriteFile(resumePath, []byte(newData), 0644); err != nil {
					run.Warn("更新 clone 的 resume 配置失败: %v", err)
				} else {
					run.Info("已更新 clone 的 resume UUID（swap %s -> %s）", lc.oldUUID, lc.newUUID)
				}
			}
		}
	}

	// 7. chroot: rebuild initramfs + grub-install + update-grub.
	// Mount the clone's other LVs (/var, /tmp, /home) into the chroot:
	// mkinitramfs needs writable /var/tmp and /tmp with real space,
	// not the nearly-full root LV.
	for _, p := range plans {
		mp := p.lc.mount
		if mp == "/" || mp == "" || p.lc.isSwap() {
			continue
		}
		mntPt := filepath.Join(rootMnt, mp)
		os.MkdirAll(mntPt, 0755)
		if err := run.Live("mount", newLV[p.lc.name], mntPt); err != nil {
			run.Die("挂载 clone %s 失败: %v", mp, err)
		}
	}
	for _, d := range []string{"proc", "sys", "dev", "run"} {
		os.MkdirAll(filepath.Join(rootMnt, d), 0755)
		if err := run.Live("mount", "--bind", "/"+d, filepath.Join(rootMnt, d)); err != nil {
			run.Die("bind 挂载 /%s 失败: %v", d, err)
		}
	}
	// A plain --bind of /dev does not carry the devpts mount with it,
	// so /dev/pts inside the chroot stays an empty directory and apt
	// cannot open a pty for its term log ("E: Can not write log (Is
	// /dev/pts mounted?)"). Bind it separately; purely cosmetic, so a
	// failure only warns.
	os.MkdirAll(filepath.Join(rootMnt, "dev", "pts"), 0755)
	if err := run.Live("mount", "--bind", "/dev/pts", filepath.Join(rootMnt, "dev", "pts")); err != nil {
		run.Warn("bind 挂载 /dev/pts 失败: %v（继续；chroot 内 apt 可能报 Can not write log）", err)
	}
	presentTargetFirmware(rootMnt, tgtBios)
	// The copied initramfs only knows the source VG/LVs; without a
	// rebuild the clone boots into emergency mode (new VG's LVs never
	// get activated). Rebuild first so update-grub below also picks up
	// the fresh initrd image.
	if newVG != "" {
		run.Info("chroot 重建 initramfs（写入新 VG %s 的 LVM 配置）...", newVG)
	} else {
		run.Info("chroot 重建 initramfs...")
	}
	// update-initramfs 需要 /var/tmp（mktemp 用）；clone 的 /var 是新 mkfs 的空盘，先建好
	if err := os.MkdirAll(filepath.Join(rootMnt, "var", "tmp"), 0o1777); err != nil {
		run.Die("建 chroot 内 /var/tmp 失败: %v", err)
	}
	if err := distro.RebuildInitramfs(rootMnt); err != nil {
		run.Die("chroot 内重建 initramfs 失败: %v", err)
	}
	// Signed-chain detection: the clone ESP (already populated
	// from the source) may carry the distro's Secure Boot chain —
	// signed shim + signed grub under EFI/<srcEfiDir>. The signed
	// grub's embedded config reads the grub.cfg stub in that same
	// directory (it hardcodes /EFI/<dir>), so the SB-compatible
	// install is: repoint the stub at the clone's /boot and aim
	// the boot entry at the distro shim. grub-install is skipped
	// entirely there: its images are unsigned and a Secure Boot
	// shim rejects them (verified on Rocky 9 with SB on), and the
	// module packages it needs may not even be installed.
	signedChain := false
	if !tgtBios && srcEfiDir != "" {
		d := filepath.Join(espMnt, "EFI", srcEfiDir)
		_, e1 := os.Stat(filepath.Join(d, "shimx64.efi"))
		_, e2 := os.Stat(filepath.Join(d, "grubx64.efi"))
		signedChain = e1 == nil && e2 == nil
	}
	// espFullRegen: the signed chain's ESP grub.cfg is a FULL
	// config (EL7, RHEL 8 family) whose entries still name the
	// source VG. It is regenerated right after update-grub below
	// produces /boot's copy, from the same fixed inputs.
	espFullRegen := false
	if signedChain {
		run.Info("复用发行版签名启动链（EFI/%s，Secure Boot 兼容）...", srcEfiDir)
		espCfgPath := filepath.Join(espMnt, "EFI", srcEfiDir, "grub.cfg")
		action := espFinalizeStubRewrite // unreadable: rewriteEspStub reports it
		if data, err := os.ReadFile(espCfgPath); err == nil {
			action = espFinalizeActionFor(string(data))
		}
		switch action {
		case espFinalizeRegenerate:
			espFullRegen = true
		case espFinalizeLeaveAlone:
			run.Info("ESP grub.cfg 布局无法识别（既非存根也非完整配置），保持原样：%s", espCfgPath)
		default:
			if newBootUUID != "" {
				rewriteEspStub(espCfgPath, src.bootUUID, newBootUUID)
			}
		}
	} else {
		grubBin, err := distro.GrubInstallBin()
		if err != nil {
			run.Die("%v", err)
		}
		// Cross-mode clone: the clone tree is a copy of the source system,
		// so it may lack the GRUB modules for the target mode (e.g. a UEFI
		// source has no i386-pc modules). Prompt to install them in the chroot.
		ensureGrubModules(rootMnt, tgtBios)
		run.Info("chroot 安装 GRUB 到 %s...", target)
		if tgtBios {
			// Legacy BIOS: grub-install --target=i386-pc embeds core.img
			// into the EF02 BIOS boot partition. Unlike the EFI loader,
			// the i386-pc core.img resolves the boot partition by UUID
			// search, so no hardcoded drive hint to fix (verified on KVM).
			if err := run.Live("chroot", rootMnt, grubBin,
				"--target=i386-pc", "--recheck", target); err != nil {
				run.Die("grub-install 失败: %v", err)
			}
		} else {
			grubArgs := []string{"--target=x86_64-efi", "--efi-directory=/boot/efi",
				"--bootloader-id=altroot", "--recheck", "--no-nvram"}
			// RHEL-family grub2-install refuses EFI installs outright
			// ("does not support UEFI Secure Boot ... invoke the
			// --force option"): RHEL's official chain uses prebuilt
			// signed binaries instead. --force is its documented
			// override; the image written is unsigned, like every
			// other GRUB image this tool produces. Decide from the
			// CLONE's os-release, not the running system's (a rescue
			// environment restoring an EL target runs Debian itself).
			if data, err := os.ReadFile(filepath.Join(rootMnt, "etc", "os-release")); err == nil &&
				distro.DetectFrom(string(data)).Family == distro.RHEL {
				grubArgs = append(grubArgs, "--force")
			}
			if err := run.Live("chroot", append([]string{rootMnt, grubBin}, grubArgs...)...); err != nil {
				run.Die("grub-install 失败: %v", err)
			}
			// Fix ESP's grub.cfg: grub-install hardcodes hdN,gptM hint which breaks
			// when disk order changes at boot. Use UUID-only search instead.
			if newBootUUID != "" {
				fixEspGrubCfg(espMnt, newBootUUID)
				// Also regenerate grubx64.efi with UUID-only embedded config
				// (the embedded config in grubx64.efi takes precedence over grub.cfg file)
				fixGrubEfiEmbedded(rootMnt, espMnt, newBootUUID)
			}
		}
	}
	if err := run.Live("chroot", rootMnt, "sh", "-c",
		"command -v update-grub >/dev/null && update-grub || "+
			"(command -v grub2-mkconfig >/dev/null && grub2-mkconfig -o /boot/grub2/grub.cfg || grub-mkconfig -o /boot/grub/grub.cfg)"); err != nil {
		run.Die("chroot 内 update-grub 失败: %v", err)
	}
	if espFullRegen {
		// /boot's grub.cfg is now correct, but on a full-config
		// ESP layout the firmware's signed grub never reads it —
		// regenerate the ESP copy from the same inputs.
		regenEspGrubCfgChroot(rootMnt, srcEfiDir,
			filepath.Join(espMnt, "EFI", srcEfiDir, "grub.cfg"))
	}
	scriptCheck := distro.GrubTool("script-check") // grub-script-check | grub2-script-check
	if _, err := exec.LookPath(scriptCheck); err != nil {
		run.Warn("未找到 %s，跳过 clone 的 grub.cfg 语法检查", scriptCheck)
	} else if _, err := run.Out(scriptCheck, filepath.Join(rootMnt, "boot", "grub", "grub.cfg")); err != nil {
		// RHEL layout fallback
		if _, err2 := run.Out(scriptCheck, filepath.Join(rootMnt, "boot", "grub2", "grub.cfg")); err2 != nil {
			run.Die("clone 的 grub.cfg 语法检查失败")
		}
	}
	run.Info("GRUB 安装完成")

	// 8. UEFI target: copy shim next to the altroot loader, install the
	// removable fallback, and (when currently booted in UEFI mode) create
	// the UEFI boot entry. BIOS target: nothing to do (MBR + EF02 carry
	// the loader).
	if !tgtBios {
		// chainDir holds the boot chain the NVRAM entry and the
		// removable fallback are built from: the distro dir on the
		// signed-chain path, EFI/altroot on the grub-install path.
		chainDir := "altroot"
		loader := `\EFI\altroot\shimx64.efi`
		if signedChain {
			chainDir = srcEfiDir
			loader = `\EFI\` + srcEfiDir + `\shimx64.efi`
		} else {
			// Copy the shim next to the grub-install-built loader.
			// The source bootloader dir is distro-specific (EFI/debian,
			// EFI/redhat, ...); it was detected while the source ESP was
			// mounted ("" when the source has no ESP, e.g. BIOS source).
			for _, f := range []string{"shimx64.efi", "mmx64.efi"} {
				if srcEfiDir == "" {
					continue
				}
				srcF := filepath.Join(espMnt, "EFI", srcEfiDir, f)
				if _, err := os.Stat(srcF); err == nil {
					run.Live("cp", "-a", srcF, filepath.Join(espMnt, "EFI", "altroot", f))
				}
			}
			if _, err := os.Stat(filepath.Join(espMnt, "EFI", "altroot", "shimx64.efi")); err != nil {
				loader = `\EFI\altroot\grubx64.efi`
			}
		}
		// Removable fallback \EFI\BOOT\BOOTX64.EFI: the disk stays
		// bootable even without an NVRAM entry (e.g. cloned while the
		// machine runs in BIOS mode, or NVRAM got wiped). Under Secure
		// Boot the fallback must be the shim.
		bootDir := filepath.Join(espMnt, "EFI", "BOOT")
		os.MkdirAll(bootDir, 0755)
		shimDst := filepath.Join(espMnt, "EFI", chainDir, "shimx64.efi")
		grubDst := filepath.Join(espMnt, "EFI", chainDir, "grubx64.efi")
		if _, err := os.Stat(shimDst); err == nil {
			run.Live("cp", "-a", shimDst, filepath.Join(bootDir, "BOOTX64.EFI"))
			run.Live("cp", "-a", grubDst, filepath.Join(bootDir, "grubx64.efi"))
			mmDst := filepath.Join(espMnt, "EFI", chainDir, "mmx64.efi")
			if _, err := os.Stat(mmDst); err == nil {
				run.Live("cp", "-a", mmDst, filepath.Join(bootDir, "mmx64.efi"))
			}
		} else {
			run.Live("cp", "-a", grubDst, filepath.Join(bootDir, "BOOTX64.EFI"))
		}
		run.Info("已安装 UEFI fallback (EFI/BOOT/BOOTX64.EFI)")
		if run.IsEFI() {
			// efibootmgr -c puts the new entry first in BootOrder; restore the
			// original order so the boot target only changes via an explicit
			// `altboot -p` (setboot workflow).
			origOrder := ""
			if out, err := run.Out("efibootmgr"); err == nil {
				if m := regexp.MustCompile(`(?m)^BootOrder:\s*(.*)$`).FindStringSubmatch(out); m != nil {
					origOrder = strings.TrimSpace(m[1])
				}
			}
			base := filepath.Base(target)
			if err := run.Live("efibootmgr", "-c", "-d", target, "-p", "1",
				"-L", "altroot-"+base, "-l", loader); err != nil {
				run.Die("创建 UEFI 启动项失败: %v", err)
			}
			if origOrder != "" {
				if err := run.Live("efibootmgr", "-o", origOrder); err != nil {
					run.Warn("恢复 BootOrder 失败: %v", err)
				} else {
					run.Info("BootOrder 已恢复原状，切换请用 'altboot -p %s'", target)
				}
			}
			run.Info("已创建 UEFI 启动项 (altroot-%s -> %s)", base, loader)
		} else {
			run.Warn("当前为 BIOS 启动，无法创建 UEFI 启动项；EFI/BOOT fallback 已装好，首次用 UEFI 从该盘启动后请用 'altboot -p %s' 建立启动项", target)
		}
	} else {
		run.Info("BIOS 模式：无 UEFI 启动项；切换启动盘请在 BIOS 里调整启动顺序")
	}

}

// buildDMRemap assembles the by-id dm remap for one finalize:
// LV UUID pairs from the plans, the VG UUIDs from the source
// record and a live query of the new VG, and the mountpoint
// fallback for pairs that are missing. Partition layouts (no
// VG) have no dm references to re-point and get nil.
func buildDMRemap(src diskSrc, newVG string, plans []plan) *dmRemap {
	if src.vg == "" || newVG == "" {
		return nil
	}
	dm := &dmRemap{
		srcVGName: src.vg, newVGName: newVG,
		srcVGUUID: src.vgUUID,
		newVGUUID: diskbackup.RawUUID(diskbackup.VgUUIDOf(newVG)),
		lvUUID:    map[string]string{},
		byMount:   map[string]string{},
	}
	var swaps []string
	for _, p := range plans {
		if p.lc.oldLVUUID != "" && p.lc.newLVUUID != "" {
			dm.lvUUID[p.lc.oldLVUUID] = p.lc.newLVUUID
		}
		spec := "/dev/" + newVG + "/" + p.lc.name
		if p.lc.isSwap() {
			swaps = append(swaps, spec)
		} else if p.lc.mount != "" {
			dm.byMount[p.lc.mount] = spec
		}
	}
	if len(swaps) == 1 {
		dm.swapSpec = swaps[0]
	}
	return dm
}

// rewriteFstab points the clone's fstab at the new VG and new UUIDs.
// uuidMap maps lowercase old filesystem UUIDs to the new ones; it is
// applied to every device field so UUID=-style entries (Debian default
// for / and swap) follow the clone instead of the source disk. devMap
// (partition layout only) maps a source device path to its full new
// device spec (UUID=<new>), for fstabs that name partitions by path.
// partUUIDMap maps lowercase old PARTUUIDs of the cloned partitions
// to their new PARTUUIDs on the target disk, so PARTUUID=-style
// entries follow the clone too; entries naming partitions that were
// not cloned keep the source PARTUUID and are left to the fstab
// guard. dm (LVM layouts only) re-points /dev/disk/by-id/dm-…
// references the same way; see dmRemap.
func rewriteFstab(path string, src diskSrc, newVG string, uuidMap map[string]string, fstypeMap map[string]string, tgtBios bool, newEspUUID string, devMap map[string]string, partUUIDMap map[string]string, dm *dmRemap) {
	data, err := os.ReadFile(path)
	if err != nil {
		run.Warn("clone 内没有 /etc/fstab，跳过")
		return
	}
	os.WriteFile(path+".altroot-bak", data, 0644)
	oldMapper := "/dev/mapper/" + dmEscape(src.vg) + "-"
	newMapper := "/dev/mapper/" + dmEscape(newVG) + "-"
	oldVGPath := "/dev/" + src.vg + "/"
	newVGPath := "/dev/" + newVG + "/"
	remapUUID := func(dev string) string {
		lower := strings.ToLower(dev)
		for old, new := range uuidMap {
			if strings.Contains(lower, old) {
				// Replace case-insensitively, keeping the new UUID as-is.
				re := regexp.MustCompile(`(?i)` + regexp.QuoteMeta(old))
				dev = re.ReplaceAllString(dev, new)
			}
		}
		return dev
	}
	var out []string
	seenEfi := false
	partUUIDRemapped := 0
	dmRemapped := 0
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			out = append(out, line)
			continue
		}
		f := strings.Fields(line)
		if len(f) < 2 {
			out = append(out, line)
			continue
		}
		if f[1] == "/boot/efi" || f[1] == "/efi" {
			seenEfi = true
			if tgtBios {
				// BIOS target has no ESP: drop the line (its UUID would
				// keep pointing at the source disk's ESP).
				continue
			}
		}
		if src.vg != "" {
			f[0] = strings.ReplaceAll(f[0], oldMapper, newMapper)
			f[0] = strings.ReplaceAll(f[0], oldVGPath, newVGPath)
		}
		if spec, ok := devMap[f[0]]; ok {
			f[0] = spec
		}
		if dm != nil {
			fstype := ""
			if len(f) >= 3 {
				fstype = f[2]
			}
			if nv := dm.remapSpec(f[0], f[1], fstype); nv != f[0] {
				f[0] = nv
				dmRemapped++
			}
		}
		f[0] = remapUUID(f[0])
		if nv := remapPartUUIDSpec(f[0], partUUIDMap); nv != f[0] {
			f[0] = nv
			partUUIDRemapped++
		}
		// Fix filesystem type to match the newly created partition/LV
		// (types are preserved where supported; where mkfs fell back,
		// e.g. an unsupported /boot type, this follows the fallback)
		if len(f) >= 3 {
			if newType, ok := fstypeMap[f[1]]; ok && newType != "" {
				// Don't override swap or special filesystems
				if f[2] != "swap" || newType == "swap" {
					f[2] = newType
				}
			}
		}
		out = append(out, strings.Join(f, " "))
	}
	// UEFI target from a BIOS source: the source fstab has no /boot/efi
	// line, so add one for the new ESP.
	if !tgtBios && !seenEfi && newEspUUID != "" {
		out = append(out, fmt.Sprintf("UUID=%s /boot/efi vfat umask=0077 0 1", newEspUUID))
	}
	if err := os.WriteFile(path, []byte(strings.Join(out, "\n")), 0644); err != nil {
		run.Die("写 fstab 失败: %v", err)
	}
	if src.vg != "" {
		run.Info("已重写 clone 内 /etc/fstab（VG %s -> %s，UUID 重映射 %d 项）", src.vg, newVG, len(uuidMap))
	} else {
		run.Info("已重写 clone 内 /etc/fstab（分区布局，UUID 重映射 %d 项）", len(uuidMap))
	}
	if partUUIDRemapped > 0 {
		run.Info("已重映射 fstab 中 %d 条 PARTUUID 引用（指向目标盘分区）", partUUIDRemapped)
	}
	if dmRemapped > 0 {
		run.Info("已重映射 fstab 中 %d 条 by-id 引用（指向新 VG 的 LV）", dmRemapped)
	}
}

// fixEspGrubCfg rewrites the ESP's grub.cfg to use UUID-only search,
// removing the hardcoded hdN,gptM hint that breaks when disk order
// changes between install time and boot time.
// rewriteEspStub repoints a distro ESP grub.cfg stub at the
// clone's /boot filesystem. The signed grub reads the stub in its
// own EFI/<distro> directory; the stub copied from the source ESP
// still searches for the SOURCE /boot UUID. Only the UUID token
// changes (plus stripping any hdN,gptM hint, whose disk order is
// not stable across boots): the stub's line shapes — search
// variants, the $dev/$root conventions — are the distro's own and
// survive verbatim. When the source UUID is unknown (backups made
// before it was recorded), the UUID on the search line is swapped
// instead.
func rewriteEspStub(cfgPath, oldUUID, newUUID string) {
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		run.Warn("读 ESP 存根 grub.cfg 失败，跳过改写: %v", err)
		return
	}
	out := espStubRewrite(string(data), oldUUID, newUUID)
	if out == string(data) {
		run.Warn("ESP 存根 grub.cfg 里没找到可改写的 /boot UUID，跳过")
		return
	}
	if err := os.WriteFile(cfgPath, []byte(out), 0644); err != nil {
		run.Warn("写 ESP 存根 grub.cfg 失败: %v", err)
		return
	}
	run.Info("已改写 ESP 存根 grub.cfg（/boot UUID -> %s）", newUUID)
}

var (
	uuidTokenRe = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	diskHintRe  = regexp.MustCompile(`\s+hd\d+,(gpt|msdos)\d+\s*$`)
)

// espStubRewrite is the pure core of rewriteEspStub.
func espStubRewrite(content, oldUUID, newUUID string) string {
	out := content
	if oldUUID != "" {
		re := regexp.MustCompile(`(?i)` + regexp.QuoteMeta(oldUUID))
		out = re.ReplaceAllString(out, newUUID)
	}
	if out == content {
		lines := strings.Split(out, "\n")
		for i, line := range lines {
			if strings.HasPrefix(strings.TrimSpace(line), "search") && uuidTokenRe.MatchString(line) {
				lines[i] = uuidTokenRe.ReplaceAllString(line, newUUID)
				break
			}
		}
		out = strings.Join(lines, "\n")
	}
	// Strip the hdN,gptM hint from search lines: it encodes the
	// disk order at the source's install time.
	lines := strings.Split(out, "\n")
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "search") {
			lines[i] = diskHintRe.ReplaceAllString(line, "")
		}
	}
	return strings.Join(lines, "\n")
}

func fixEspGrubCfg(espMnt, bootUUID string) {
	cfgPath := filepath.Join(espMnt, "EFI", "altroot", "grub.cfg")
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		run.Warn("读 ESP grub.cfg 失败，跳过修复: %v", err)
		return
	}
	content := string(data)
	// Replace the search line: remove hdN,gptM hint, use --set=root
	// Old: search.fs_uuid <uuid> root hd1,gpt2
	// New: search --no-floppy --fs-uuid --set=root <uuid>
	lines := strings.Split(content, "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "search.fs_uuid") || strings.HasPrefix(trimmed, "search ") {
			lines[i] = fmt.Sprintf("search --no-floppy --fs-uuid --set=root %s", bootUUID)
		}
	}
	newContent := strings.Join(lines, "\n")
	if newContent != content {
		if err := os.WriteFile(cfgPath, []byte(newContent), 0644); err != nil {
			run.Warn("写 ESP grub.cfg 失败: %v", err)
			return
		}
		run.Info("已修复 ESP grub.cfg（去掉 hdN 硬编码，用 UUID 搜索）")
	}
}

// grubEfiEmbeddedModules is the module set statically embedded
// into the regenerated grubx64.efi (see fixGrubEfiEmbedded).
// grub-mkimage links exactly the listed modules plus their
// dependencies; filesystem modules are NEVER pulled in
// automatically, so the set must itself cover every filesystem
// the tool can create for /boot (cloneFSTool: ext4, xfs, btrfs)
// plus fat for the ESP. Without the /boot filesystem's module,
// the embedded UUID search cannot even read that filesystem,
// the prefix never resolves, and the remaining modules — which
// live as files on that same /boot — are unreachable: the
// machine drops to a bare grub prompt with no way out (the .57
// BIOS->UEFI cross-mode failure: xfs /boot, image had no xfs).
var grubEfiEmbeddedModules = []string{
	"boot", "linux", "normal", "configfile",
	"part_gpt", "part_msdos",
	"fat", "ext2", "xfs", "btrfs",
	"search", "search_fs_uuid",
}

// grubDirForFamily is the GRUB directory name under /boot:
// grub2 on the RHEL family, grub everywhere else.
func grubDirForFamily(f distro.Family) string {
	if f == distro.RHEL {
		return "grub2"
	}
	return "grub"
}

// grubMkimageCmd builds the in-chroot grub-mkimage command
// that regenerates grubx64.efi with the embedded config at
// cfgInChroot (a path inside the chroot). grubDir is the
// family's GRUB directory under /boot (grub or grub2); the
// image's baked-in prefix must agree with the embedded config.
func grubMkimageCmd(cfgInChroot, grubDir string) string {
	return "MK=$(command -v grub-mkimage || command -v grub2-mkimage); " +
		"[ -n \"$MK\" ] || exit 127; " +
		"$MK -o /boot/efi/EFI/altroot/grubx64.efi -O x86_64-efi -p /" + grubDir + " -c " + cfgInChroot +
		" " + strings.Join(grubEfiEmbeddedModules, " ")
}

// presentTargetFirmware overlays the chroot's /sys/firmware so
// that boot-configuration generators running inside the chroot
// see the TARGET disk's boot mode instead of the running host's.
// The decisive consumer is grub-mkconfig: EL7's /etc/grub.d/
// 10_linux picks its kernel command by testing
// [ -d /sys/firmware/efi ] — linuxefi/initrdefi when present,
// linux16/initrd16 when not. A BIOS host cross-cloning a UEFI
// target (the binds above import the host's /sys verbatim)
// otherwise writes BIOS-only entries the target's EFI GRUB
// cannot boot; a UEFI host cloning a BIOS target has the
// mirror-image problem. When host and target modes agree the
// bind already presents the truth and this is a no-op. Call
// after /sys has been bind-mounted into rootMnt.
// firmwareOverlayNeeded reports whether the chroot's
// /sys/firmware must be overlaid: exactly when the target's
// boot mode differs from the running host's.
func firmwareOverlayNeeded(tgtBios, hostEFI bool) bool {
	return tgtBios == hostEFI
}

func presentTargetFirmware(rootMnt string, tgtBios bool) {
	if !firmwareOverlayNeeded(tgtBios, run.IsEFI()) {
		return
	}
	// Mount propagation on systemd hosts is shared: a mount
	// stacked onto the bind-mounted /sys would propagate back
	// onto the RUNNING host's real /sys (the tmpfs + efi dir
	// leak there and even flip later IsEFI() checks — observed
	// live). Make the chroot's /sys subtree rprivate first; if
	// that fails, stop rather than risk mutating the host.
	sysDir := filepath.Join(rootMnt, "sys")
	if err := run.Live("mount", "--make-rprivate", sysDir); err != nil {
		run.Die("把 chroot 内 /sys 设为私有传播失败，停止以免覆盖宿主 /sys: %v", err)
	}
	fwDir := filepath.Join(rootMnt, "sys", "firmware")
	if err := run.Live("mount", "-t", "tmpfs", "tmpfs", fwDir); err != nil {
		run.Warn("覆盖 chroot 内 /sys/firmware 失败（跨模式克隆的 GRUB 菜单条目可能按宿主模式生成）: %v", err)
		return
	}
	if !tgtBios {
		os.MkdirAll(filepath.Join(fwDir, "efi"), 0o755)
	}
}

// fixGrubEfiEmbedded regenerates grubx64.efi with a UUID-only embedded config.
// The embedded config in grubx64.efi takes precedence over the grub.cfg file
// on the ESP. grub-install hardcodes hdN which breaks when disk order changes.
//
// The image is generated with grub-mkimage INSIDE the chroot: the chroot
// always carries the target platform's modules (ensureGrubModules made
// sure), while the host may not (e.g. a BIOS host cloning a UEFI target:
// the host lacks /usr/lib/grub/x86_64-efi, generation fails and the stock
// image — with its install-time disk position baked in — slips through
// unbootable). Failure here is therefore fatal, never a silent warning.
func fixGrubEfiEmbedded(rootMnt, espMnt, bootUUID string) {
	efiDir := filepath.Join(espMnt, "EFI", "altroot")
	grubEfi := filepath.Join(efiDir, "grubx64.efi")
	if _, err := os.Stat(grubEfi); err != nil {
		return
	}
	// The GRUB directory under /boot is grub2 on the RHEL
	// family, grub elsewhere; the embedded prefix must name
	// the one the clone actually has, or the (now readable)
	// /boot still yields no config.
	grubDir := "grub"
	if data, err := os.ReadFile(filepath.Join(rootMnt, "etc", "os-release")); err == nil {
		grubDir = grubDirForFamily(distro.DetectFrom(string(data)).Family)
	}
	embeddedCfg := fmt.Sprintf("search --no-floppy --fs-uuid --set=root %s\nset prefix=($root)/%s\n", bootUUID, grubDir)
	// The embedded config file must be visible inside the chroot.
	cfgInChroot := "/tmp/altroot-grub-embedded.cfg"
	if err := os.WriteFile(filepath.Join(rootMnt, cfgInChroot), []byte(embeddedCfg), 0644); err != nil {
		run.Die("写内嵌 grub 配置失败: %v", err)
	}
	defer os.Remove(filepath.Join(rootMnt, cfgInChroot))

	// Backup original; restore it if generation or verification fails.
	os.Rename(grubEfi, grubEfi+".altroot-bak")
	mkimage := grubMkimageCmd(cfgInChroot, grubDir)
	if err := run.Live("chroot", rootMnt, "sh", "-c", mkimage); err != nil {
		os.Rename(grubEfi+".altroot-bak", grubEfi)
		run.Die("重生成 grubx64.efi 失败（内嵌 UUID 搜索）: %v", err)
	}
	// Verify the produced image really embeds the target /boot UUID.
	data, err := os.ReadFile(grubEfi)
	if err != nil || !bytes.Contains(data, []byte(bootUUID)) {
		os.Rename(grubEfi+".altroot-bak", grubEfi)
		run.Die("重生成的 grubx64.efi 未包含目标 /boot UUID %s，已回滚原文件", bootUUID)
	}
	os.Remove(grubEfi + ".altroot-bak")
	run.Info("已重生成 grubx64.efi（内嵌 UUID 搜索，去掉 hdN 硬编码）")
}
