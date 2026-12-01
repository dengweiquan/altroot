package main

// restore.go: `altroot restore` — rebuild a system from a network
// backup held by altserver onto a target disk. The target-side
// machinery (disk preparation, LV sizing, fstab rewrite, initramfs
// and GRUB installation) is shared with the whole-disk clone; only
// the content source differs (downloaded tar.gz payloads instead of
// a live source disk). See docs/altserver-design.md.

import (
	"fmt"
	"os"
	"strings"

	"github.com/dengweiquan/altroot/internal/backup"
	"github.com/dengweiquan/altroot/internal/diskbackup"
	"github.com/dengweiquan/altroot/internal/run"
)

// parseFstabUUIDs extracts UUID= filesystem references from fstab
// content as a map of mountpoint -> UUID. Swap entries (mountpoint
// "none" or "swap") are keyed "swap". Pure function.
func parseFstabUUIDs(content string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 2 || !strings.HasPrefix(f[0], "UUID=") {
			continue
		}
		uuid := strings.TrimPrefix(f[0], "UUID=")
		mp := f[1]
		if mp == "none" || mp == "swap" {
			mp = "swap"
		}
		out[mp] = uuid
	}
	return out
}

func cmdRestore(args []string) {
	run.NeedRoot()
	var (
		nf         netFlags
		target     string
		newVG      string
		bootMode   string
		lvSizeArgs []string
		snapshot   string
	)
	for i := 0; i < len(args); i++ {
		a := args[i]
		next := func() string {
			if i+1 >= len(args) {
				run.Die("参数 %s 缺少取值", a)
			}
			i++
			return args[i]
		}
		switch {
		case a == "--server":
			nf.server = next()
		case a == "--from":
			nf.from = next()
		case a == "--name":
			nf.name = next()
		case a == "--snapshot":
			snapshot = next()
		case strings.HasPrefix(a, "--snapshot="):
			snapshot = strings.TrimPrefix(a, "--snapshot=")
		case a == "--token":
			nf.token = next()
		case a == "--pin":
			nf.pin = next()
		case a == "--spool-dir":
			nf.spoolDir = next()
		case strings.HasPrefix(a, "--spool-dir="):
			nf.spoolDir = strings.TrimPrefix(a, "--spool-dir=")
		case a == "--insecure":
			nf.insecure = true
		case a == "--vg-name":
			newVG = next()
		case a == "--boot-mode":
			bootMode = next()
		case strings.HasPrefix(a, "--boot-mode="):
			bootMode = strings.TrimPrefix(a, "--boot-mode=")
		case a == "--lv-size":
			lvSizeArgs = append(lvSizeArgs, next())
		case strings.HasPrefix(a, "--lv-size="):
			lvSizeArgs = append(lvSizeArgs, strings.TrimPrefix(a, "--lv-size="))
		case a == "-y":
			nf.yes = true
		case strings.HasPrefix(a, "/dev/"):
			target = a
		default:
			run.Die("未知参数: %s", a)
		}
	}
	if target == "" {
		run.Die("用法: altroot restore --server URL --name NAME /dev/sdX [--vg-name X] [--boot-mode auto|uefi|bios] [--lv-size LV=大小]... [--snapshot 快照 ID] [--spool-dir 目录]，或 --from DIR 代替 --server URL")
	}
	if bootMode == "" {
		bootMode = "auto"
	}
	switch bootMode {
	case "auto", "uefi", "bios":
	default:
		run.Die("--boot-mode 只能是 auto|uefi|bios（收到 %q）", bootMode)
	}
	// Tool preflight (precheck.go): the mode-explicit half runs
	// now, before the manifest is fetched; the full check runs in
	// each restore branch once the target mode is resolved — in
	// both cases before the target disk is touched.
	precheckEarly(bootMode, false)
	// Content source: exactly one of --server and --from (a local
	// backup directory with the server's layout).
	if nf.server != "" && nf.from != "" {
		run.Die("--server 与 --from 不能同时指定")
	}
	if nf.server == "" && nf.from == "" {
		run.Die("必须指定 --server 或 --from（本地备份目录）")
	}
	if nf.name == "" {
		run.Die("必须指定 --name（备份名，先用 altroot backups 查看）")
	}
	yes := nf.yes || os.Getenv("ALTROOT_YES") == "1"
	nf.yes = yes // dialServer must not prompt for a pin under -y either

	var psrc payloadSource
	var man *backup.Manifest
	if nf.from != "" {
		if snapshot != "" {
			run.Die("集快照是 altserver 的功能，本地目录模式的备份集没有快照；去掉 --snapshot 恢复本地集")
		}
		store, err := openLocalStore(nf.from)
		if err != nil {
			run.Die("本地备份目录不合法: %v", err)
		}
		m, err := store.getManifest(nf.name)
		if err != nil {
			run.Die("读取备份清单失败: %v", err)
		}
		man, psrc = m, store
	} else {
		if nf.token == "" {
			nf.token = os.Getenv("ALTROOT_TOKEN")
		}
		if nf.token == "" {
			run.Die("需要访问令牌：--token 或环境变量 ALTROOT_TOKEN")
		}
		cli := nf.dial()
		cli.spoolDir = nf.spoolDir
		var m *backup.Manifest
		var err error
		if snapshot != "" {
			// Point-in-time restore (phase 3): fetch the
			// snapshot's manifest and pin payload downloads to
			// it. Chunked payloads ignore the pin (their chunks
			// are content-addressed in the pool).
			if !backup.ValidSnapshotID(snapshot) {
				run.Die("快照 ID 不合法: %q", snapshot)
			}
			cli.snapshot = snapshot
			m, err = cli.getManifestSnapshot(nf.name, snapshot)
			if err != nil {
				run.Die("读取备份 %q 的快照 %q 清单失败: %v", nf.name, snapshot, err)
			}
			run.Info("恢复点：备份 %s 的快照 %s（创建于 %s）", nf.name, snapshot, m.CreatedAt)
		} else {
			m, err = cli.getManifest(nf.name)
			if err != nil {
				run.Die("读取备份清单失败: %v", err)
			}
		}
		man, psrc = m, cli
	}
	if err := man.Validate(); err != nil {
		run.Die("备份清单校验失败: %v", err)
	}
	if man.LayoutKind() == backup.LayoutPartitions {
		cmdRestoreParts(psrc, man, target, bootMode, lvSizeArgs, yes)
		return
	}

	tgtBytes := checkTarget(target)
	if newVG == "" {
		newVG = man.SourceVG
	}
	// The new VG's name must be free, or belong to a VG lying wholly
	// on the target disk (which the wipe removes anyway).
	if out, err := run.Out("vgs", "--noheadings", "-o", "vg_name", newVG); err == nil && strings.TrimSpace(out) == newVG {
		contained, _ := scanTargetVGs(target)
		found := false
		for _, vg := range contained {
			if vg == newVG {
				found = true
			}
		}
		if !found {
			run.Die("已存在 VG %s 且不完全位于目标盘上，拒绝使用该名字；请用 --vg-name 指定其他名字", newVG)
		}
	}

	tgtBios := resolveTargetBios(bootMode, man.BootMode == "bios")
	// Full tool preflight (precheck.go) before the plan and the wipe.
	precheckInstall(tgtBios, manifestFsTypes(man.LVs, man.BootFSType, false), true)
	tgtP1MiB := uint64(1)
	if !tgtBios {
		tgtP1MiB = man.EspMiB
		if tgtP1MiB == 0 {
			tgtP1MiB = defaultEspMiB
		}
	}
	bootMiB := man.BootMiB
	if bootMiB == 0 {
		bootMiB = 512
	}

	// LV list from the manifest, sized by the same rules as a clone.
	lvs := make([]lvClone, len(man.LVs))
	for i, lv := range man.LVs {
		lvs[i] = lvClone{
			name: lv.Name, lvPath: "/dev/" + man.SourceVG + "/" + lv.Name,
			fstype: lv.FSType, mount: lv.Mount,
			used: lv.UsedBytes, srcSize: lv.SizeBytes, oldUUID: lv.UUID,
			oldLVUUID: lv.LVUUID,
		}
	}
	slack := uint64(64 << 20)
	tgtVG := tgtBytes
	if ov := ((tgtP1MiB + bootMiB) << 20) + slack; tgtVG > ov {
		tgtVG -= ov
	}
	fixedNeed := ((tgtP1MiB + bootMiB) << 20) + slack
	ovr, err := parseLVSizeFlags(lvSizeArgs)
	if err != nil {
		run.Die("%v", err)
	}
	sizes, err := planLVSizes(lvs, tgtVG, ovr)
	if err != nil {
		run.Die("%v", err)
	}
	plans := make([]plan, len(lvs))
	applySizes := func() {
		for i := range lvs {
			lvs[i].tgtSize = fmt.Sprintf("%dB", sizes[i])
			plans[i] = plan{lvs[i], sizes[i]}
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
	need := fixedNeed + totalLV()
	printPlan := func() {
		fmt.Printf("备份: %s（主机 %s，%s，源 VG %s，%s 模式）\n",
			man.Name, man.Hostname, man.CreatedAt, man.SourceVG, man.BootMode)
		fmt.Printf("目标盘: %s (%dG)，新 VG: %s，/boot: %dM\n", target, tgtBytes>>30, newVG, bootMiB)
		fmt.Println("LV 规划:")
		for _, p := range plans {
			if p.lc.isSwap() {
				fmt.Printf("  %-10s swap  %s\n", p.lc.name, diskbackup.Human(p.bytes))
			} else {
				fmt.Printf("  %-10s %-6s 已用 %-8s -> %s\n", p.lc.name, p.lc.fstype,
					diskbackup.Human(p.lc.used), diskbackup.Human(p.bytes))
			}
		}
		fmt.Printf("共需约 %dG，目标盘 %dG\n", (need+(1<<30)-1)>>30, tgtBytes>>30)
	}
	if !yes && len(lvSizeArgs) == 0 {
		printPlan()
		if need > tgtBytes || run.Confirm("ALTROOT_YES", "是否调整各 LV 大小？") {
			editLVSizes(lvs, sizes, tgtVG)
			applySizes()
			need = fixedNeed + totalLV()
			printPlan()
		}
	}
	if need > tgtBytes {
		run.Die("目标盘空间不足: 共需约 %dG，目标盘 %dG（可用 --lv-size 缩小 LV，或在交互模式里编辑）",
			(need+(1<<30)-1)>>30, tgtBytes>>30)
	}
	if yes {
		printPlan()
	}
	if !run.Confirm("ALTROOT_YES", fmt.Sprintf(run.Tr("将清空 %s 并从备份 %s 恢复，继续？"), target, man.Name)) {
		run.Die("已取消")
	}

	// Payload lookup by role.
	var bootFile, espFile *backup.FileInfo
	lvFiles := map[string]*backup.FileInfo{}
	for i := range man.Files {
		f := &man.Files[i]
		switch f.Kind {
		case "boot":
			bootFile = f
		case "esp":
			espFile = f
		case "lv":
			lvFiles[f.LV] = f
		}
	}
	if bootFile == nil {
		run.Die("备份 %s 缺少 /boot 数据文件，无法恢复", man.Name)
	}

	// 1. Wipe + partition (shared with the clone).
	tgtP1, tgtBoot, tgtPV := prepareTargetDisk(target, newVG, tgtBios, tgtP1MiB, bootMiB, tgtBytes)

	// 2. Filesystems on ESP and /boot.
	newEspUUID := ""
	if !tgtBios {
		if err := run.Live("mkfs.vfat", "-F32", "-n", "ESP-ALT", tgtP1); err != nil {
			run.Die("mkfs.vfat 失败: %v", err)
		}
		newEspUUID, _ = run.Out("blkid", "-s", "UUID", "-o", "value", tgtP1)
	}
	mkfsBoot(tgtBoot, man.BootFSType)
	newBootUUID, _ := run.Out("blkid", "-s", "UUID", "-o", "value", tgtBoot)

	// 3. Populate ESP and /boot from the backup.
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
	run.Info(pickText(psrc.isLocal(), "下载并解包 /boot...", "解包 /boot..."))
	dstBoot := mountTmp(tgtBoot)
	if err := psrc.extract(man.Name, *bootFile, dstBoot, false); err != nil {
		umountDir(dstBoot)
		run.Die("恢复 /boot 失败: %v", err)
	}
	umountDir(dstBoot)

	// 4. LVM + per-LV download/extract.
	run.Info("建 LVM (VG %s)...", newVG)
	run.Live("wipefs", "-a", tgtPV)
	if err := lvmLive("pvcreate", "-ff", "-y", tgtPV); err != nil {
		run.Die("pvcreate 失败: %v", err)
	}
	if err := lvmLive("vgcreate", newVG, tgtPV); err != nil {
		run.Die("vgcreate 失败: %v", err)
	}
	newLV := map[string]string{}
	for i := range plans {
		lc := &plans[i].lc
		dev := "/dev/" + newVG + "/" + lc.name
		newLV[lc.name] = dev
		run.Info("建 LV %s (%s)...", dev, lc.tgtSize)
		// -W y as in disk.go: a reused target disk's extents can
		// carry stale filesystem signatures that abort lvcreate
		// non-interactively; the restore wipe was confirmed up
		// front, so answering LVM's wipe prompt is safe.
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
		fi := lvFiles[lc.name]
		if fi == nil {
			run.Die("备份缺少 LV %s 的数据文件，无法恢复", lc.name)
		}
		dst := mountTmp(dev)
		run.Info(pickText(psrc.isLocal(), "下载并解包 LV %s (%s)...", "解包 LV %s (%s)..."), lc.name, lc.mount)
		if err := psrc.extract(man.Name, *fi, dst, false); err != nil {
			umountDir(dst)
			run.Die("恢复 LV %s 失败: %v", lc.name, err)
		}
		// D-3: the extracted stream may carry no labels, so
		// relabel the tree from its own policy before unmount,
		// with the same guards as the clone/sync path (a tree
		// without etc/selinux policy — /boot, ESP, non-SELinux
		// systems — is silently skipped by relabelTree itself).
		if relabelTree(dst) {
			run.Info("恢复 %s 后按目标系统策略重贴 SELinux 标签", lc.mount)
		}
		umountDir(dst)
	}
	run.Info("所有文件系统内容恢复完成")

	// 5. Old UUIDs: prefer the manifest; for backups made before the
	// manifest carried UUIDs, harvest them from the restored fstab.
	bootUUID, espUUID := man.BootUUID, man.EspUUID
	needHarvest := bootUUID == "" || (!tgtBios && espUUID == "")
	if !needHarvest {
		for i := range plans {
			if plans[i].lc.oldUUID == "" {
				needHarvest = true
			}
		}
	}
	if needHarvest {
		for i := range plans {
			if plans[i].lc.mount != "/" {
				continue
			}
			rootMnt := mountTmp(newLV[plans[i].lc.name])
			data, err := os.ReadFile(rootMnt + "/etc/fstab")
			umountDir(rootMnt)
			if err != nil {
				run.Die("读取恢复出的 /etc/fstab 失败: %v", err)
			}
			byMount := parseFstabUUIDs(string(data))
			for j := range plans {
				lc := &plans[j].lc
				if lc.oldUUID != "" {
					continue
				}
				if lc.isSwap() {
					lc.oldUUID = byMount["swap"]
				} else {
					lc.oldUUID = byMount[lc.mount]
				}
			}
			if bootUUID == "" {
				bootUUID = byMount["/boot"]
			}
			if espUUID == "" {
				espUUID = byMount["/boot/efi"]
			}
			break
		}
	}

	src := diskSrc{
		vg: man.SourceVG, vgUUID: man.SourceVGUUID, disk: man.SourceDisk,
		bios: man.BootMode == "bios", espUUID: espUUID, bootUUID: bootUUID,
		bootFSType: man.BootFSType,
	}
	finalizeInstall(src, target, newVG, tgtBios, plans, newLV, tgtP1, tgtBoot, newEspUUID, newBootUUID, srcEfiDir)
	rootLV := ""
	for _, p := range plans {
		if p.lc.mount == "/" {
			rootLV = p.lc.name
		}
	}
	run.Info("整盘恢复完成：备份 %s -> %s（新 VG %s）", man.Name, target, newVG)
	if !printCrossModeRunbook(target, tgtBios, lvmRootSpec(newVG, rootLV)) && !tgtBios {
		run.Info("用 'altboot -p %s' 切换启动盘，或 'altboot' 查看", target)
	}
}
