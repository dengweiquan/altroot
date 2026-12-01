package main

// runbook.go: the cross-mode first-boot runbook printed when a
// whole-disk install (clone or restore) finishes.
//
// When the target disk's boot mode differs from the firmware
// mode the running system itself booted with, the usual one-line
// completion hint ("switch with altboot -p") is not enough: the
// user first has to flip the firmware mode and get the new disk
// booted once before altboot can even create its boot entry —
// the 2026-10-23 .57 incident, where a BIOS->UEFI clone finished
// cleanly but the user was left alone in front of a grub> prompt
// with no instructions. So cross-mode completions print a
// step-by-step runbook instead of the one-liner. Same-mode
// completions are unchanged.
//
// (hdX,gptN) in the grub> steps stays a placeholder on purpose:
// which disk/partition numbers the firmware assigns is only
// visible on the console at that moment, so the text tells the
// user how to find them with ls. Lines that are pure commands
// are kept ASCII-only and need no translation.

import (
	"github.com/dengweiquan/altroot/internal/run"
)

// Cross-mode kinds returned by crossModeKind.
const (
	crossSame   = iota
	crossToUEFI // running system booted via BIOS, target is UEFI
	crossToBIOS // running system booted via UEFI, target is BIOS
)

// crossModeKind classifies a finished install: tgtBios is the
// target disk's boot mode, runningEFI the firmware mode of the
// system performing the install (run.IsEFI()).
func crossModeKind(tgtBios, runningEFI bool) int {
	switch {
	case !tgtBios && !runningEFI:
		return crossToUEFI
	case tgtBios && runningEFI:
		return crossToBIOS
	}
	return crossSame
}

// lvmRootSpec renders the kernel root fragment for the manual
// grub> boot line of an LVM target: the /dev/mapper path uses
// device-mapper escaping, rd.lvm.lv takes the raw VG/LV names.
// "" when the root LV is unknown (the caller then degrades to
// the generic placeholder).
func lvmRootSpec(vg, rootLV string) string {
	if vg == "" || rootLV == "" {
		return ""
	}
	return "root=" + cloneLVDev(vg, rootLV) + " rd.lvm.lv=" + vg + "/" + rootLV
}

// devRootSpec renders the kernel root fragment for a partition
// target (a plain partition device), or a placeholder when the
// root partition device is unknown.
func devRootSpec(rootDev string) string {
	if rootDev == "" {
		return "root=<根分区设备，如 /dev/sdb3>"
	}
	return "root=" + rootDev
}

// rbLine is one runbook line: a Tr format string plus its args.
type rbLine struct {
	format string
	args   []any
}

// runbookFor returns the runbook lines for a cross-mode kind.
// target is the target disk; rootSpec the kernel root fragment
// for the manual-boot line.
func runbookFor(kind int, target, rootSpec string) []rbLine {
	switch kind {
	case crossToUEFI:
		return []rbLine{
			{"跨模式启动指引（本机以 BIOS 方式运行、目标盘 %s 为 UEFI 模式）：", []any{target}},
			{"  1. 在固件设置里把启动模式切换为 UEFI，并把 %s 设为启动盘（或在固件启动菜单里选它）；", []any{target}},
			{"  2. 固件里若没有该盘的启动项，用 Boot From File 选该盘 ESP 上的 EFI/altroot/grubx64.efi（或 fallback 的 EFI/BOOT/BOOTX64.EFI）；", nil},
			{"  3. 若停在 grub> 提示符：先 ls 找到 /boot 分区（能列出 vmlinuz-* 的那个），再 configfile (hdX,gptN)/grub2/grub.cfg 加载菜单并选第一项（Debian 系路径为 grub/grub.cfg）；", nil},
			{"     仍无菜单时手工引导（(hdX,gptN) 换成 ls 的结果，内核文件名在输完 /vmlinuz 后按 Tab 补全；initrd 文件名 RHEL 系为 /initramfs-<版本>.img、Debian 系为 /initrd.img-<版本>）：", nil},
			{"       set root=(hdX,gptN)", nil},
			{"       linux /vmlinuz-<version> %s ro", []any{rootSpec}},
			{"       initrd /initramfs-<version>.img", nil},
			{"       boot", nil},
			{"  4. 进入系统后运行 altboot -p %s 建立正式 UEFI 启动项，之后即可直接从该盘启动。", []any{target}},
		}
	case crossToBIOS:
		return []rbLine{
			{"跨模式启动指引（本机以 UEFI 方式运行、目标盘 %s 为传统 BIOS 模式）：", []any{target}},
			{"  1. 在固件设置里把启动模式切换为传统 BIOS / Legacy（开启 CSM），并把 %s 排到启动顺序第一位；", []any{target}},
			{"  2. BIOS 下固件直接从该盘的引导扇区启动，没有 UEFI 启动项一说；若停在 grub> 提示符，同样先 ls 找到 /boot 分区，再 configfile (hdX,gptN)/grub2/grub.cfg 加载菜单选第一项（Debian 系为 grub/grub.cfg），或手工 linux /vmlinuz-<version> %s ro + initrd + boot；", []any{rootSpec}},
			{"  3. 注意：BIOS 下 altboot 不能按磁盘切换启动目标（没有 BootOrder），换盘启动靠固件启动顺序；altboot 的 GRUB 菜单项形式（-p/--next 加编号或标题）照常可用。", nil},
		}
	}
	return nil
}

// printCrossModeRunbook prints the runbook when the finished
// install on target was cross-mode relative to the running
// firmware, and reports whether it printed (callers then skip
// the same-mode one-line hint). rootSpec is the kernel root
// fragment for the manual-boot line (see lvmRootSpec /
// devRootSpec); an empty rootSpec degrades to a placeholder.
func printCrossModeRunbook(target string, tgtBios bool, rootSpec string) bool {
	kind := crossModeKind(tgtBios, run.IsEFI())
	if kind == crossSame {
		return false
	}
	if rootSpec == "" {
		rootSpec = "root=<根设备>"
	}
	for _, l := range runbookFor(kind, target, rootSpec) {
		run.Info(l.format, l.args...)
	}
	return true
}
