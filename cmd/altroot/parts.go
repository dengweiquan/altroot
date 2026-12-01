package main

// parts.go: whole-disk clone for non-LVM source layouts — / lives
// on a plain partition instead of an LV.
//
// The clone unit is a partition: every mounted local partition of
// the source disk plus its swap partitions is copied file-wise to
// a fresh partition on the target (GPT, as always). ESP and /boot
// keep the infrastructure handling of the LVM path; an unmounted
// partition is skipped and reported, never silently dropped. The
// tail (fstab rewrite, initramfs, GRUB, UEFI entries) is the shared
// finalizeInstall — only the layout-specific pieces live here.
//
// Sizing mirrors the LV rules (sizing.go): swap keeps its source
// size, data partitions keep theirs when they fit (never scaled
// up) and shrink proportionally otherwise (floor used*1.2); the
// surplus stays unallocated on the target. --lv-size keys in this
// layout are the partition key (p3), its mountpoint (/home) or
// "swap".

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/dengweiquan/altroot/internal/config"
	"github.com/dengweiquan/altroot/internal/diskbackup"
	"github.com/dengweiquan/altroot/internal/run"
)

// partRole classifies one source partition for the clone.
type partRole int

const (
	roleSkip partRole = iota
	roleESP
	roleBIOSBoot
	roleBoot
	roleSwap
	roleData
)

// swapfileInfo is one active swapfile from /proc/swaps.
type swapfileInfo struct {
	path string
	size uint64 // bytes
}

// partUnitNum extracts the partition number from a partition-layout
// unit name ("p3" -> 3).
func partUnitNum(name string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimPrefix(name, "p"))
	if err != nil || n < 1 || name != fmt.Sprintf("p%d", n) {
		return 0, false
	}
	return n, true
}

// unitLabel renders a clone unit for plan listings and errors:
// "p4 (/home)" for data units, "p5 (swap)" for swap.
func unitLabel(lc lvClone) string {
	if lc.isSwap() {
		return lc.name + " (swap)"
	}
	return fmt.Sprintf("%s (%s)", lc.name, lc.mount)
}

// resolvePartSizeOverrides translates --lv-size keys of the
// partition layout (partition key p<N>, mountpoint, or "swap" when
// there is exactly one swap partition) into the unit-name keys
// planLVSizes understands.
func resolvePartSizeOverrides(units []lvClone, ovr map[string]uint64) (map[string]uint64, error) {
	if len(ovr) == 0 {
		return ovr, nil
	}
	byKey := map[string]string{}
	var swapNames []string
	for _, u := range units {
		byKey[u.name] = u.name
		if u.isSwap() {
			swapNames = append(swapNames, u.name)
		} else {
			byKey[u.mount] = u.name
		}
	}
	if len(swapNames) == 1 {
		byKey["swap"] = swapNames[0]
	}
	out := map[string]uint64{}
	for k, v := range ovr {
		name, ok := byKey[k]
		if !ok {
			labels := make([]string, 0, len(units))
			for _, u := range units {
				labels = append(labels, unitLabel(u))
			}
			return nil, fmt.Errorf(run.Tr("--lv-size 指定的分区 %q 不存在，可用的分区: %s（可用分区号、挂载点或 swap 指代）"),
				k, strings.Join(labels, ", "))
		}
		out[name] = v
	}
	return out, nil
}

// cmdDiskCloneParts implements the whole-disk clone for a
// plain-partition source. newVG is accepted (and ignored, with a
// warning) for symmetry with the LVM command line.
func cmdDiskCloneParts(cfg config.Config, target, newVG string, yes bool, bootMode string, lvSizeFlags []string, tgtBytes uint64) {
	_ = cfg
	if newVG != "" {
		run.Warn("源盘不是 LVM 布局，--vg-name %s 不适用，已忽略", newVG)
	}
	libSrc, err := diskbackup.Discover(bootMode)
	if err != nil {
		run.Die("%v", err)
	}
	src := diskSrcFrom(libSrc)
	for _, skipped := range src.skippedParts {
		run.Info("未挂载分区 %s 未纳入克隆，已跳过", skipped)
	}
	if src.swapfilePath != "" {
		run.Info("检测到在用 swapfile %s（%s），clone 内将重建为空 swapfile，不拷贝在用数据", src.swapfilePath, diskbackup.Human(src.swapfileSize))
	}

	tgtBios := resolveTargetBios(bootMode, src.bios)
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

	// Full tool preflight (see precheck.go), before any sizing
	// prompt and long before the target disk is wiped.
	precheckInstall(tgtBios, unitFsTypes(src.lvs, src.bootFSType, !src.bootInRoot), false)

	// Sizing, same rules as the LVM path (planLVSizes): the space
	// available to the cloned partitions is the target minus the
	// infrastructure partitions and slack.
	ceilGiB := func(b uint64) uint64 { return (b + (1 << 30) - 1) >> 30 }
	slack := uint64(64 << 20)
	fixedNeed := ((tgtP1MiB + src.bootMiB) << 20) + slack
	space := uint64(0)
	if tgtBytes > fixedNeed {
		space = tgtBytes - fixedNeed
	}

	ovrRaw, err := parseLVSizeFlags(lvSizeFlags)
	if err != nil {
		run.Die("%v", err)
	}
	ovr, err := resolvePartSizeOverrides(src.lvs, ovrRaw)
	if err != nil {
		run.Die("%v", err)
	}
	sizes, err := planLVSizes(src.lvs, space, ovr)
	if err != nil {
		run.Die("%v", err)
	}
	swapUserSet := false
	for i := range src.lvs {
		if src.lvs[i].isSwap() {
			if _, ok := ovr[src.lvs[i].name]; ok {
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
	totalUnits := func() uint64 {
		var n uint64
		for _, s := range sizes {
			n += s
		}
		return n
	}
	calcNeed := func() uint64 { return fixedNeed + totalUnits() }
	printPlan := func() {
		fmt.Printf(run.Tr("源盘: %s (分区布局)  ->  目标盘: %s (%dG)\n"), src.disk, target, tgtBytes>>30)
		if src.bootInRoot {
			if tgtBios {
				fmt.Printf(run.Tr("目标布局: GPT 分区   BIOS boot: %dM   /boot 在根文件系统内\n"), tgtP1MiB)
			} else {
				fmt.Printf(run.Tr("目标布局: GPT 分区   ESP: %dM   /boot 在根文件系统内\n"), tgtP1MiB)
			}
		} else {
			if tgtBios {
				fmt.Printf(run.Tr("目标布局: GPT 分区   BIOS boot: %dM   /boot: %dM\n"), tgtP1MiB, src.bootMiB)
			} else {
				fmt.Printf(run.Tr("目标布局: GPT 分区   ESP: %dM   /boot: %dM\n"), tgtP1MiB, src.bootMiB)
			}
		}
		fmt.Println(run.Tr("分区规划:"))
		for _, p := range plans {
			if p.lc.isSwap() {
				fmt.Printf(run.Tr("  %-10s swap  %s\n"), p.lc.name, diskbackup.Human(p.bytes))
			} else {
				fmt.Printf(run.Tr("  %-10s %-12s %-6s 已用 %-8s -> %s\n"), p.lc.name, p.lc.mount, p.lc.fstype,
					diskbackup.Human(p.lc.used), diskbackup.Human(p.bytes))
			}
		}
		fmt.Printf(run.Tr("共需约 %dG，目标盘 %dG\n"), ceilGiB(calcNeed()), tgtBytes>>30)
		if totalUnits() <= space {
			if free := space - totalUnits(); free >= 1<<30 {
				fmt.Printf(run.Tr("目标盘尚余约 %dG 未分配\n"), free>>30)
			}
		}
	}

	need := calcNeed()
	planShown := false
	if !yes && len(lvSizeFlags) == 0 {
		printPlan()
		planShown = true
		edit := need > tgtBytes
		if edit {
			run.Info("默认规划超出目标盘空间，请在下面缩小分区大小（Ctrl+C 取消）")
		} else {
			edit = run.Confirm("ALTROOT_YES", "是否调整各分区大小？")
		}
		if edit {
			editLVSizes(src.lvs, sizes, space)
			swapUserSet = true
			applySizes()
			need = calcNeed()
			printPlan()
		}
	}
	if need > tgtBytes && !swapUserSet {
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
				shrinkToGiB = (sizes[swapIdx] - excess) >> 30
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
		run.Die("目标盘空间不足: 共需约 %dG，目标盘 %dG（其中 swap 占 %s；数据分区下限为已用×1.2）",
			ceilGiB(need), tgtBytes>>30, diskbackup.Human(swapBytes))
	}
	if !planShown {
		printPlan()
	}
	if !run.Confirm("ALTROOT_YES", fmt.Sprintf(run.Tr("将清空 %s 并写入克隆，继续？"), target)) {
		run.Die("已取消")
	}

	tgtP1, tgtBoot, unitDev := prepareTargetParts(target, src, tgtBios, tgtP1MiB, tgtBytes, plans)

	// Filesystems on partition 1 (ESP only) and /boot.
	if tgtBios {
		if src.bootInRoot {
			run.Info("建文件系统 (p1 为 BIOS boot 分区，无文件系统；/boot 在根分区内)...")
		} else {
			run.Info("建文件系统 (/boot；p1 为 BIOS boot 分区，无文件系统)...")
		}
	} else if src.bootInRoot {
		run.Info("建文件系统 (ESP；/boot 在根分区内)...")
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
	newBootUUID := ""
	if tgtBoot != "" {
		mkfsBoot(tgtBoot, src.bootFSType)
		newBootUUID, _ = run.Out("blkid", "-s", "UUID", "-o", "value", tgtBoot)
	}

	// Copy ESP (UEFI target, when the source has one) and /boot.
	srcEfiDir := ""
	if tgtBios {
		if !src.bootInRoot {
			run.Info("拷贝 /boot...")
		}
	} else if src.espDev != "" {
		run.Info("拷贝 ESP 和 /boot...")
		srcESP := mountTmp(src.espDev)
		dstESP := mountTmp(tgtP1)
		if err := run.Live("cp", "-a", srcESP+"/.", dstESP+"/"); err != nil {
			umountDir(srcESP)
			umountDir(dstESP)
			run.Die("拷贝 ESP 失败: %v", err)
		}
		srcEfiDir = efiLoaderDir(srcESP)
		run.Info("源 ESP bootloader 目录: EFI/%s", srcEfiDir)
		umountDir(srcESP)
		umountDir(dstESP)
	} else {
		run.Info("拷贝 /boot...（源盘无 ESP，目标 ESP 为空）")
	}
	if tgtBoot != "" {
		srcBoot := mountTmp(src.bootDev)
		dstBoot := mountTmp(tgtBoot)
		if err := copyTree(srcBoot, dstBoot, copyOpts{hardlinks: false, oneFS: false}); err != nil {
			umountDir(srcBoot)
			umountDir(dstBoot)
			run.Die("拷贝 /boot 失败: %v", err)
		}
		umountDir(srcBoot)
		umountDir(dstBoot)
	}

	// Per-partition filesystems + copies.
	for i := range plans {
		lc := &plans[i].lc
		dev := unitDev[lc.name]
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
		dst := mountTmp(dev)
		run.Info("拷贝 %s (%s) -> %s ...", lc.lvPath, lc.mount, dev)
		opts := copyOpts{hardlinks: true, oneFS: true}
		swapRel, hasSwapfile := "", false
		if src.swapfilePath != "" {
			swapRel, hasSwapfile = diskbackup.SwapfileRel(lc.mount, src.swapfilePath)
		}
		if hasSwapfile {
			opts.excludes = []string{swapRel}
		}
		if err := copyTree(lc.mount, dst, opts); err != nil {
			umountDir(dst)
			run.Die("拷贝分区 %s 失败: %v", lc.name, err)
		}
		if hasSwapfile {
			rebuildSwapfile(dst, swapRel, src.swapfileSize)
		}
		umountDir(dst)
	}
	if src.bootInRoot {
		// finalizeInstall searches the ESP stub for the filesystem
		// that holds /boot — with /boot inside root, that is the
		// root partition's new UUID.
		for i := range plans {
			if plans[i].lc.mount == "/" {
				newBootUUID = plans[i].lc.newUUID
			}
		}
	}
	run.Info("分区内容拷贝完成")

	finalizeInstall(src, target, "", tgtBios, plans, unitDev, tgtP1, tgtBoot, newEspUUID, newBootUUID, srcEfiDir)

	rootDev := ""
	for i := range plans {
		if plans[i].lc.mount == "/" {
			rootDev = unitDev[plans[i].lc.name]
		}
	}
	run.Info("整盘克隆完成：%s -> %s（分区布局，无 LVM）", src.disk, target)
	if !printCrossModeRunbook(target, tgtBios, devRootSpec(rootDev)) && !tgtBios {
		run.Info("用 'altboot -p %s' 切换启动盘，或 'altboot' 查看", target)
	}
}

// rebuildSwapfile creates a fresh, empty swapfile of the given size
// inside the just-copied clone tree and formats it with mkswap.
// Copying the source's live swapfile would carry over a torn swap
// header and in-flight pages; a new file is the only sane clone.
func rebuildSwapfile(mountDir, rel string, size uint64) {
	path := filepath.Join(mountDir, rel)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		run.Die("在 clone 内建 swapfile 失败: %v", err)
	}
	if err := f.Truncate(int64(size)); err != nil {
		f.Close()
		run.Die("设置 swapfile 大小失败: %v", err)
	}
	if err := f.Close(); err != nil {
		run.Die("写 swapfile 失败: %v", err)
	}
	if err := run.Live("mkswap", path); err != nil {
		run.Die("mkswap (swapfile) 失败: %v", err)
	}
	run.Info("已在 clone 内重建 swapfile %s（%s）", rel, diskbackup.Human(size))
}

// prepareTargetParts wipes the target and writes the GPT layout of
// a partition clone: p1 = ESP or BIOS boot, then /boot (when the
// source has one), then one partition per clone unit, in source
// order. Space beyond the planned partitions stays unallocated.
// It returns the p1 device, the /boot device ("" when /boot lives
// inside the root partition) and the unit name -> device map.
func prepareTargetParts(target string, src diskSrc, tgtBios bool, tgtP1MiB, tgtBytes uint64, plans []plan) (string, string, map[string]string) {
	run.Info("清空 %s 并分区...", target)
	removeContainedVGs(target)
	if err := run.Live("wipefs", "-a", target); err != nil {
		run.Die("wipefs 失败: %v", err)
	}
	p1Type, p1Name := diskbackup.EspTypeGUID, "EFI System"
	if tgtBios {
		p1Type, p1Name = diskbackup.BiosBootTypeGUID, "biosboot"
	}
	specs := []gptPartSpec{{TypeGUID: p1Type, Name: p1Name, SizeBytes: tgtP1MiB << 20}}
	if !src.bootInRoot {
		specs = append(specs, gptPartSpec{TypeGUID: linuxFsGUID, Name: "boot", SizeBytes: src.bootMiB << 20})
	}
	for _, p := range plans {
		if p.lc.isSwap() {
			specs = append(specs, gptPartSpec{TypeGUID: diskbackup.LinuxSwapGUID, Name: "swap", SizeBytes: alignMiB(p.bytes)})
		} else {
			name := strings.Trim(p.lc.mount, "/")
			if name == "" {
				name = "root"
			}
			name = strings.ReplaceAll(name, "/", "-")
			specs = append(specs, gptPartSpec{TypeGUID: linuxFsGUID, Name: name, SizeBytes: alignMiB(p.bytes)})
		}
	}
	if err := writeGPT(target, logicalSectorSize(target), tgtBytes, specs); err != nil {
		run.Die("写入目标盘 GPT 失败: %v", err)
	}
	if err := run.Live("partprobe", target); err != nil {
		run.Live("partx", "-u", target)
	}
	run.Live("udevadm", "settle")
	n := 1
	tgtP1 := diskbackup.PartDevPath(target, n)
	n++
	tgtBoot := ""
	if !src.bootInRoot {
		tgtBoot = diskbackup.PartDevPath(target, n)
		n++
	}
	unitDev := map[string]string{}
	for _, p := range plans {
		unitDev[p.lc.name] = diskbackup.PartDevPath(target, n)
		n++
	}
	return tgtP1, tgtBoot, unitDev
}

// fixBootEntryUUIDs re-points the clone's boot configuration at the
// new filesystems' UUIDs: without a VG to rewrite, a partition
// clone's /etc/default/grub and BLS entries still carry the SOURCE
// root/swap UUIDs (root=UUID=..., resume=UUID=...), and a standalone
// boot would go looking for the source disk.
func fixBootEntryUUIDs(rootMnt string, uuidMap map[string]string) {
	if len(uuidMap) == 0 {
		return
	}
	rewrite := func(path string) {
		data, err := os.ReadFile(path)
		if err != nil {
			return
		}
		fixed, changed := rewriteUUIDRefs(string(data), uuidMap)
		if !changed {
			return
		}
		if err := os.WriteFile(path, []byte(fixed), 0644); err != nil {
			run.Warn("更新 %s 失败: %v", path, err)
			return
		}
		run.Info("已更新 %s 的 UUID 引用（指向新分区）", path)
	}
	rewrite(filepath.Join(rootMnt, "etc", "default", "grub"))
	entriesDir := filepath.Join(rootMnt, "boot", "loader", "entries")
	entries, _ := os.ReadDir(entriesDir)
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".conf") {
			continue
		}
		rewrite(filepath.Join(entriesDir, e.Name()))
	}
}

// rewriteUUIDRefs replaces every old filesystem UUID in text with
// its new counterpart (uuidMap keys are lowercase; the uppercase
// form is replaced too, as boot files are not consistent about
// case). It returns the new text and whether anything changed.
func rewriteUUIDRefs(text string, uuidMap map[string]string) (string, bool) {
	changed := false
	out := text
	for old, new := range uuidMap {
		if old == "" || new == "" || old == new {
			continue
		}
		for _, form := range []string{old, strings.ToUpper(old)} {
			if o := strings.ReplaceAll(out, form, new); o != out {
				out, changed = o, true
			}
		}
	}
	return out, changed
}
