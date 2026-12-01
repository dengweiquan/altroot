package main

// restoreparts.go: `altroot restore` for partition-layout backups
// (manifest layout "partitions") — the target-side twin of the
// partition disk clone (parts.go): GPT layout via
// prepareTargetParts, per-partition mkfs + payload extraction,
// fstab/UUID remapping and boot installation via the shared
// finalizeInstall. Only the content source differs from the clone
// (downloaded tar.gz payloads instead of a live source disk), and
// the units' identity (source device paths, old UUIDs) is rebuilt
// from the manifest instead of a running system.

import (
	"fmt"

	"github.com/dengweiquan/altroot/internal/backup"
	"github.com/dengweiquan/altroot/internal/diskbackup"
	"github.com/dengweiquan/altroot/internal/run"
)

// planPartRestore computes the restore plan of a partitions-layout
// backup: the clone units (source device paths rebuilt from the
// manifest's disk and partition numbers) and each unit's target
// size for space usable bytes, with --lv-size overrides resolved
// by partition key, mountpoint or "swap" (the clone's rules).
// Pure function.
func planPartRestore(man *backup.Manifest, space uint64, ovrRaw map[string]uint64) ([]lvClone, []uint64, error) {
	units := make([]lvClone, len(man.LVs))
	for i, lv := range man.LVs {
		num, ok := partUnitNum(lv.Name)
		if !ok {
			return nil, nil, fmt.Errorf(run.Tr("备份清单中分区名 %q 不合法（应为 p<分区号>）"), lv.Name)
		}
		units[i] = lvClone{
			name: lv.Name, lvPath: diskbackup.PartDevPath(man.SourceDisk, num),
			fstype: lv.FSType, mount: lv.Mount,
			used: lv.UsedBytes, srcSize: lv.SizeBytes, oldUUID: lv.UUID,
		}
	}
	ovr, err := resolvePartSizeOverrides(units, ovrRaw)
	if err != nil {
		return nil, nil, err
	}
	sizes, err := planLVSizes(units, space, ovr)
	if err != nil {
		return nil, nil, err
	}
	return units, sizes, nil
}

func cmdRestoreParts(psrc payloadSource, man *backup.Manifest, target, bootMode string, lvSizeArgs []string, yes bool) {
	tgtBytes := checkTarget(target)

	tgtBios := resolveTargetBios(bootMode, man.BootMode == "bios")
	// Full tool preflight (precheck.go) before the plan and the wipe.
	precheckInstall(tgtBios, manifestFsTypes(man.LVs, man.BootFSType, man.BootInRoot), false)
	tgtP1MiB := uint64(1)
	if !tgtBios {
		tgtP1MiB = man.EspMiB
		if tgtP1MiB == 0 {
			tgtP1MiB = defaultEspMiB
		}
	}
	bootMiB := man.BootMiB // 0 when /boot lives inside the root filesystem

	// Sizing space, same accounting as the partition clone: the
	// target minus the infrastructure partitions and slack.
	slack := uint64(64 << 20)
	fixedNeed := ((tgtP1MiB + bootMiB) << 20) + slack
	space := uint64(0)
	if tgtBytes > fixedNeed {
		space = tgtBytes - fixedNeed
	}
	ovrRaw, err := parseLVSizeFlags(lvSizeArgs)
	if err != nil {
		run.Die("%v", err)
	}
	units, sizes, err := planPartRestore(man, space, ovrRaw)
	if err != nil {
		run.Die("%v", err)
	}
	plans := make([]plan, len(units))
	applySizes := func() {
		for i := range units {
			units[i].tgtSize = fmt.Sprintf("%dB", sizes[i])
			plans[i] = plan{units[i], sizes[i]}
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
	need := fixedNeed + totalUnits()
	printPlan := func() {
		fmt.Printf(run.Tr("备份: %s（主机 %s，%s，分区布局，%s 模式）\n"),
			man.Name, man.Hostname, man.CreatedAt, man.BootMode)
		if man.BootInRoot {
			fmt.Printf(run.Tr("目标盘: %s (%dG)，/boot 在根文件系统内\n"), target, tgtBytes>>30)
		} else {
			fmt.Printf(run.Tr("目标盘: %s (%dG)，/boot: %dM\n"), target, tgtBytes>>30, bootMiB)
		}
		fmt.Println(run.Tr("分区规划："))
		for _, p := range plans {
			if p.lc.isSwap() {
				fmt.Printf(run.Tr("  %-10s swap  %s\n"), p.lc.name, diskbackup.Human(p.bytes))
			} else {
				fmt.Printf(run.Tr("  %-10s %-12s %-6s 已用 %-8s -> %s\n"), p.lc.name, p.lc.mount, p.lc.fstype,
					diskbackup.Human(p.lc.used), diskbackup.Human(p.bytes))
			}
		}
		fmt.Printf(run.Tr("共需约 %dG，目标盘 %dG\n"), (need+(1<<30)-1)>>30, tgtBytes>>30)
	}
	if !yes && len(lvSizeArgs) == 0 {
		printPlan()
		if need > tgtBytes || run.Confirm("ALTROOT_YES", "是否调整各分区大小？") {
			editLVSizes(units, sizes, space)
			applySizes()
			need = fixedNeed + totalUnits()
			printPlan()
		}
	}
	if need > tgtBytes {
		run.Die("目标盘空间不足: 共需约 %dG，目标盘 %dG（可用 --lv-size 缩小分区，或在交互模式里编辑）",
			(need+(1<<30)-1)>>30, tgtBytes>>30)
	}
	if yes {
		printPlan()
	}
	if !run.Confirm("ALTROOT_YES", fmt.Sprintf(run.Tr("将清空 %s 并从备份 %s 恢复，继续？"), target, man.Name)) {
		run.Die("已取消")
	}

	// Payload lookup by role (units keep kind "lv", keyed by name).
	var bootFile, espFile *backup.FileInfo
	unitFiles := map[string]*backup.FileInfo{}
	for i := range man.Files {
		f := &man.Files[i]
		switch f.Kind {
		case "boot":
			bootFile = f
		case "esp":
			espFile = f
		case "lv":
			unitFiles[f.LV] = f
		}
	}
	if !man.BootInRoot && bootFile == nil {
		run.Die("备份 %s 缺少 /boot 数据文件，无法恢复", man.Name)
	}
	for i := range plans {
		if plans[i].lc.isSwap() {
			continue
		}
		if unitFiles[plans[i].lc.name] == nil {
			run.Die("备份缺少分区 %s 的数据文件，无法恢复", plans[i].lc.name)
		}
	}

	// The original system's identity for finalizeInstall: device
	// paths rebuilt from the recorded partition numbers, so fstab
	// entries naming /boot or the ESP by device path remap too.
	src := diskSrc{
		parts: true, disk: man.SourceDisk,
		bios: man.BootMode == "bios", bootInRoot: man.BootInRoot,
		espUUID: man.EspUUID, bootUUID: man.BootUUID, bootFSType: man.BootFSType,
	}
	if man.EspPart > 0 {
		src.espDev = diskbackup.PartDevPath(man.SourceDisk, man.EspPart)
	}
	if man.BootPart > 0 {
		src.bootDev = diskbackup.PartDevPath(man.SourceDisk, man.BootPart)
	}

	// 1. Wipe + partition (shared with the partition clone).
	tgtP1, tgtBoot, unitDev := prepareTargetParts(target, src, tgtBios, tgtP1MiB, tgtBytes, plans)

	// 2. Filesystems on the ESP and /boot partitions.
	newEspUUID := ""
	if !tgtBios {
		if err := run.Live("mkfs.vfat", "-F32", "-n", "ESP-ALT", tgtP1); err != nil {
			run.Die("mkfs.vfat 失败: %v", err)
		}
		newEspUUID, _ = run.Out("blkid", "-s", "UUID", "-o", "value", tgtP1)
	}
	newBootUUID := ""
	if tgtBoot != "" {
		mkfsBoot(tgtBoot, man.BootFSType)
		newBootUUID, _ = run.Out("blkid", "-s", "UUID", "-o", "value", tgtBoot)
	}

	// 3. Populate the ESP and /boot from the backup.
	srcEfiDir := ""
	if !tgtBios && espFile != nil {
		run.Info(pickText(psrc.isLocal(), "下载并解包 ESP...", "解包 ESP..."))
		dstESP := mountTmp(tgtP1)
		if err := psrc.extract(man.Name, *espFile, dstESP, true); err != nil {
			umountDir(dstESP)
			run.Die("恢复 ESP 失败: %v", err)
		}
		srcEfiDir = efiLoaderDir(dstESP)
		umountDir(dstESP)
	}
	if tgtBoot != "" {
		run.Info(pickText(psrc.isLocal(), "下载并解包 /boot...", "解包 /boot..."))
		dstBoot := mountTmp(tgtBoot)
		if err := psrc.extract(man.Name, *bootFile, dstBoot, false); err != nil {
			umountDir(dstBoot)
			run.Die("恢复 /boot 失败: %v", err)
		}
		umountDir(dstBoot)
	}

	// 4. Per-partition filesystems + download/extract.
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
		mkfs, mkfsArgs := "mkfs.ext4", []string{"-F", dev}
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
		run.Info(pickText(psrc.isLocal(), "下载并解包分区 %s (%s)...", "解包分区 %s (%s)..."), lc.name, lc.mount)
		if err := psrc.extract(man.Name, *unitFiles[lc.name], dst, false); err != nil {
			umountDir(dst)
			run.Die("恢复分区 %s 失败: %v", lc.name, err)
		}
		// The backup holds no swapfile content; recreate it empty.
		if man.SwapfilePath != "" {
			if rel, ok := diskbackup.SwapfileRel(lc.mount, man.SwapfilePath); ok {
				rebuildSwapfile(dst, rel, man.SwapfileSize)
			}
		}
		// D-3: same relabel as the LVM restore path, after the
		// swapfile rebuild so it too gets a policy label.
		if relabelTree(dst) {
			run.Info("恢复 %s 后按目标系统策略重贴 SELinux 标签", lc.mount)
		}
		umountDir(dst)
	}
	if man.BootInRoot {
		// finalizeInstall points the ESP stub at the filesystem
		// holding /boot — with /boot inside root, the root
		// partition's new UUID (same rule as the partition clone).
		for i := range plans {
			if plans[i].lc.mount == "/" {
				newBootUUID = plans[i].lc.newUUID
			}
		}
	}
	run.Info("所有文件系统内容恢复完成")

	// 5. fstab rewrite, initramfs, GRUB, UEFI entries (shared).
	finalizeInstall(src, target, "", tgtBios, plans, unitDev, tgtP1, tgtBoot, newEspUUID, newBootUUID, srcEfiDir)
	rootDev := ""
	for i := range plans {
		if plans[i].lc.mount == "/" {
			rootDev = unitDev[plans[i].lc.name]
		}
	}
	run.Info("整盘恢复完成：备份 %s -> %s（分区布局，无 LVM）", man.Name, target)
	if !printCrossModeRunbook(target, tgtBios, devRootSpec(rootDev)) && !tgtBios {
		run.Info("用 'altboot -p %s' 切换启动盘，或 'altboot' 查看", target)
	}
}
