package main

// precheck.go: external-tool preflight for whole-disk installs
// (clone and restore). The clone/restore paths drive a long chain
// of external tools (mkfs.*, LVM, GRUB, efibootmgr, ...) and the
// target disk is wiped early in that chain, so a tool that is only
// missed at the step that needs it is discovered far too late —
// the 2026-10-23 .57 incident: a BIOS->UEFI clone wiped and
// partitioned the target, then died at mkfs.vfat because the
// minimal install had no dosfstools. The preflight therefore runs
// before anything touches the target disk:
//
//   - precheckEarly: right after argument parsing, with only the
//     explicitly requested --boot-mode (an explicit "uefi" is
//     checkable before the target disk is even validated);
//   - precheckInstall: once the source layout is known (resolved
//     target boot mode, filesystem types to create), still before
//     the plan confirmation and long before prepareTargetDisk.
//
// Requirements come in two grades. Hard requirements abort with
// the full missing list plus per-distro install commands. Soft
// requirements only warn: the operation has a fallback (rsync ->
// tar) or the tool is only used opportunistically (the GRUB config
// tools are re-probed inside the chroot; efibootmgr is never
// invoked when the running system booted via BIOS — finalizeInstall
// skips NVRAM there and relies on the EFI/BOOT fallback — so on a
// BIOS-booted host it must not block a UEFI-target install).
//
// sgdisk/gdisk is deliberately NOT required: GPTs are read and
// written natively (gpt.go), which removed the gdisk dependency
// entirely (stock EL7 minimal installs ship no gdisk at all).

import (
	"fmt"
	"os/exec"
	"strings"

	"github.com/dengweiquan/altroot/internal/backup"
	"github.com/dengweiquan/altroot/internal/distro"
	"github.com/dengweiquan/altroot/internal/run"
)

// toolReq is one external-tool requirement. Any one of Names
// satisfies it (e.g. grub-install vs grub2-install). DebPkg/RpmPkg
// name the package providing the tool for the missing-list message
// and the install hint; RpmPkg doubles as the display value for the
// non-Debian families, whose package names coincide here.
type toolReq struct {
	names  []string
	debPkg string
	rpmPkg string
	hard   bool
	note   string // soft requirements: why missing it is survivable
}

func (r toolReq) display() string { return strings.Join(r.names, " / ") }

func (r toolReq) pkg(fam distro.Family) string {
	if fam == distro.Debian {
		return r.debPkg
	}
	return r.rpmPkg
}

// baseToolReqs are the requirements every whole-disk install has,
// regardless of layout or boot mode.
func baseToolReqs() []toolReq {
	return []toolReq{
		{names: []string{"wipefs"}, debPkg: "util-linux", rpmPkg: "util-linux", hard: true},
		{names: []string{"mkswap"}, debPkg: "util-linux", rpmPkg: "util-linux", hard: true},
		// grub-install runs on every path that does not reuse a
		// signed chain verbatim, and both modes reach it; the
		// either-name probe mirrors distro.GrubInstallBin.
		{names: []string{"grub-install", "grub2-install"}, debPkg: "grub-pc / grub-efi-amd64", rpmPkg: "grub2-tools", hard: true},
		{names: []string{"update-grub", "grub2-mkconfig", "grub-mkconfig"}, debPkg: "grub-common", rpmPkg: "grub2-common",
			note: "在 chroot 内重生成 grub.cfg 时按克隆内工具再探测，宿主机缺失仅提示"},
		{names: []string{"rsync"}, debPkg: "rsync", rpmPkg: "rsync",
			note: "缺失时文件拷贝改用 tar 兜底（源端已删除的文件不会从目标清掉）"},
		{names: []string{"partprobe", "partx"}, debPkg: "parted / util-linux", rpmPkg: "parted / util-linux",
			note: "分区表重读工具，缺失时靠内核重读分区，可能需重启后才见新分区"},
	}
}

// lvmToolReqs are the requirements of the LVM target layout.
func lvmToolReqs() []toolReq {
	return []toolReq{
		{names: []string{"pvcreate"}, debPkg: "lvm2", rpmPkg: "lvm2", hard: true},
		{names: []string{"vgcreate"}, debPkg: "lvm2", rpmPkg: "lvm2", hard: true},
		{names: []string{"lvcreate"}, debPkg: "lvm2", rpmPkg: "lvm2", hard: true},
	}
}

// uefiToolReqs are the extra requirements of a UEFI target.
// runningEFI mirrors run.IsEFI(): efibootmgr is only invoked when
// the running system itself booted via UEFI (finalizeInstall), so
// only then is it a hard requirement; on a BIOS-booted host its
// absence changes nothing (the target gets the EFI/BOOT fallback
// and a later `altboot -p` creates the entry).
func uefiToolReqs(runningEFI bool) []toolReq {
	return []toolReq{
		{names: []string{"mkfs.vfat"}, debPkg: "dosfstools", rpmPkg: "dosfstools", hard: true},
		{names: []string{"efibootmgr"}, debPkg: "efibootmgr", rpmPkg: "efibootmgr", hard: runningEFI,
			note: "当前为 BIOS 启动，本次不会创建 UEFI 启动项（靠 EFI/BOOT fallback），缺失不影响"},
	}
}

// mkfsPkg names the package providing mkfs.<fstype> ("" when the
// mapping is unknown; the message then shows the tool alone).
func mkfsPkg(fstype string) (deb, rpm string) {
	switch fstype {
	case "ext4", "ext3", "ext2":
		return "e2fsprogs", "e2fsprogs"
	case "xfs":
		return "xfsprogs", "xfsprogs"
	case "btrfs":
		return "btrfs-progs", "btrfs-progs"
	case "vfat":
		return "dosfstools", "dosfstools"
	}
	return "", ""
}

// installToolReqs assembles the full requirement list for a
// whole-disk install with a resolved target boot mode. fsTypes are
// the filesystem types that will be created on the target (payload
// units plus /boot); swap and empty entries are ignored (mkswap is
// a base requirement).
func installToolReqs(tgtBios bool, fsTypes []string, lvm bool, runningEFI bool) []toolReq {
	reqs := baseToolReqs()
	if lvm {
		reqs = append(reqs, lvmToolReqs()...)
	}
	if !tgtBios {
		reqs = append(reqs, uefiToolReqs(runningEFI)...)
	}
	seen := map[string]bool{}
	for _, t := range fsTypes {
		if t == "" || t == "swap" || seen[t] {
			continue
		}
		seen[t] = true
		deb, rpm := mkfsPkg(t)
		reqs = append(reqs, toolReq{
			names: []string{"mkfs." + t}, debPkg: deb, rpmPkg: rpm, hard: true,
		})
	}
	return reqs
}

// probeTools splits reqs into missing hard and missing soft
// requirements, using look as the presence probe (exec.LookPath
// in production, a stub in tests).
func probeTools(reqs []toolReq, look func(string) bool) (hardMissing, softMissing []toolReq) {
	for _, r := range reqs {
		found := false
		for _, n := range r.names {
			if look(n) {
				found = true
				break
			}
		}
		if found {
			continue
		}
		if r.hard {
			hardMissing = append(hardMissing, r)
		} else {
			softMissing = append(softMissing, r)
		}
	}
	return hardMissing, softMissing
}

// installHint builds the "install the missing packages" command
// for the detected distro family ("" when no package names are
// known). Package alternatives ("grub-pc / grub-efi-amd64")
// collapse to their first entry for the command line; the missing
// list itself shows all of them.
func installHint(missing []toolReq, fam distro.Family) string {
	seen := map[string]bool{}
	var pkgs []string
	for _, m := range missing {
		p := m.pkg(fam)
		if i := strings.Index(p, " / "); i >= 0 {
			p = p[:i]
		}
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		pkgs = append(pkgs, p)
	}
	if len(pkgs) == 0 {
		return ""
	}
	mgr := "dnf"
	switch fam {
	case distro.Debian:
		mgr = "apt-get"
	case distro.RHEL:
		if _, err := exec.LookPath("dnf"); err != nil {
			mgr = "yum" // EL7 has no dnf
		}
	case distro.SUSE:
		mgr = "zypper"
	case distro.Arch:
		mgr = "pacman -S"
	default:
		return "packages: " + strings.Join(pkgs, " ")
	}
	return mgr + " install -y " + strings.Join(pkgs, " ")
}

// describeMissing renders one missing requirement for the report.
// The fragments go through run.Tr via the caller-visible format
// strings in enforceToolPrecheck; this helper only joins the raw
// parts (tool names and package names are not prose).
func describeMissing(r toolReq, fam distro.Family) string {
	if p := r.pkg(fam); p != "" {
		return fmt.Sprintf("%s (%s)", r.display(), p)
	}
	return r.display()
}

// enforceToolPrecheck probes reqs and reports the outcome: soft
// misses become warnings (suppressed when warnSoft is false — the
// early pass defers them to the full pass so they print once), and
// any hard miss aborts with the aggregated list and install hint,
// before the target disk has been touched.
func enforceToolPrecheck(reqs []toolReq, warnSoft bool) {
	look := func(name string) bool {
		_, err := exec.LookPath(name)
		return err == nil
	}
	hardMissing, softMissing := probeTools(reqs, look)
	if warnSoft {
		fam := distro.Detect().Family
		for _, m := range softMissing {
			if m.note != "" {
				run.Warn("预检：缺少 %s：%s", describeMissing(m, fam), run.Tr(m.note))
			} else {
				run.Warn("预检：缺少 %s（建议安装）", describeMissing(m, fam))
			}
		}
	}
	if len(hardMissing) == 0 {
		return
	}
	fam := distro.Detect().Family
	var b strings.Builder
	b.WriteString(run.Tr("整盘操作预检未通过：缺少必需工具，操作取消（目标盘未作任何改动）："))
	for _, m := range hardMissing {
		fmt.Fprintf(&b, "\n  - %s", describeMissing(m, fam))
	}
	if hint := installHint(hardMissing, fam); hint != "" {
		fmt.Fprintf(&b, "\n"+run.Tr("请先安装后重试：%s"), hint)
	}
	run.Die("%s", b.String())
}

// precheckEarly runs the checks that need no source discovery, as
// soon as the command line is parsed: the base requirements, the
// LVM tools when the layout is already known to need them, and —
// for an explicitly requested UEFI target — the UEFI requirements.
// With --boot-mode=auto the mode-specific half waits for
// precheckInstall, once the resolved mode is known. Only hard
// misses abort here; soft warnings are left to precheckInstall.
func precheckEarly(bootMode string, lvm bool) {
	reqs := baseToolReqs()
	if lvm {
		reqs = append(reqs, lvmToolReqs()...)
	}
	if bootMode == "uefi" {
		reqs = append(reqs, uefiToolReqs(run.IsEFI())...)
	}
	enforceToolPrecheck(reqs, false)
}

// precheckInstall runs the full requirement check for a whole-disk
// install whose target boot mode and filesystem set are resolved.
// It must be called before the plan confirmation — and in any case
// before prepareTargetDisk touches the target.
func precheckInstall(tgtBios bool, fsTypes []string, lvm bool) {
	enforceToolPrecheck(installToolReqs(tgtBios, fsTypes, lvm, run.IsEFI()), true)
}

// unitFsTypes collects the filesystem types that will be created
// for the given payload units plus the /boot filesystem ("" when
// /boot lives inside the root filesystem or its type is unknown;
// mkfsBoot then falls back to ext4, which is added in that case
// when a separate /boot exists — callers pass bootExists).
func unitFsTypes(units []lvClone, bootFSType string, bootExists bool) []string {
	var out []string
	for _, u := range units {
		out = append(out, u.fstype)
	}
	if bootExists {
		if bootFSType == "" {
			out = append(out, "ext4") // mkfsBoot fallback
		} else {
			out = append(out, bootFSType)
		}
	}
	return out
}

// manifestFsTypes collects the filesystem types a restore will
// create from a backup manifest: the payload units plus /boot
// (skipped when /boot lives inside the root filesystem; an unknown
// /boot type means mkfsBoot's ext4 fallback).
func manifestFsTypes(lvs []backup.LVInfo, bootFSType string, bootInRoot bool) []string {
	var out []string
	for _, lv := range lvs {
		out = append(out, lv.FSType)
	}
	if !bootInRoot {
		if bootFSType == "" {
			out = append(out, "ext4")
		} else {
			out = append(out, bootFSType)
		}
	}
	return out
}
