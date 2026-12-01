package main

import (
	"os"
	"strings"

	"github.com/dengweiquan/altroot/internal/distro"
	"github.com/dengweiquan/altroot/internal/run"
)

// espgrub.go: the two ESP grub.cfg layouts, and why snapshot GRUB
// operations must treat them differently.
//
// Most UEFI distros put a STUB on the ESP: EFI/<distro>/grub.cfg
// only searches for the /boot filesystem and jumps (configfile) to
// the real grub.cfg under /boot. On those systems the snapshot
// entry only has to land in /boot's grub.cfg, which is what
// create/remove have always regenerated.
//
// RHEL 8 (and its rebuilds, incl. Oracle Linux 8) instead keeps
// the FULL mkconfig-generated grub.cfg on the ESP — that file is
// what the firmware's GRUB actually loads (via EFI/redhat), and
// /boot/grub2/grub.cfg is never read at boot. A snapshot entry
// written only to /boot/grub2/grub.cfg therefore does not exist
// as far as the boot is concerned: activate points saved_entry
// at the snapshot title, the loaded config has no such entry,
// and GRUB falls back to the first BLS entry — the original
// system (found on vm-ol8-uefi, where the ESP copy carried zero
// altroot mentions while /boot/grub2/grub.cfg had them all).
//
// The fix is deliberately narrow: when — and only when — the
// ESP grub.cfg classifies as a full config, snapshot create and
// remove ALSO regenerate it, with the same native tool and the
// same inputs (/etc/grub.d, incl. 40_custom) that produced it,
// so the entry appears/disappears there exactly as in /boot's
// copy and repeats stay idempotent. Stub systems are untouched:
// their ESP file is never opened for writing.
//
// D-5 (UOS UEFI) showed the narrow fix is not enough on its
// own: there /boot holds no grub.cfg at all, so the /boot
// regeneration that runs before the ESP one died writing at a
// path whose directory does not exist, and every menu-title
// read matched zero entries. The boot-config resolution itself
// therefore moved into internal/distro: GrubCfgPath returns
// the full-config ESP file when /boot has none, so create and
// remove's UpdateGrub writes the ESP file directly on such
// systems (and the extra syncEspGrub call is skipped when it
// would rewrite the same file), while altboot's entry matching
// and grubenv reads land on the file the firmware loads.
// The classification itself lives in distro too — one
// implementation shared by both binaries, not two copies.

// espCfgEntryPresent reports whether generated content carries
// the snapshot entry: mkconfig copies 40_custom verbatim into
// the output, marker block included.
func espCfgEntryPresent(content string) bool {
	return strings.Contains(content, markerBegin)
}

// syncEspGrub regenerates the full-config ESP grub.cfg with the
// distro's mkconfig — the native path that produced it — and
// returns its path. On stub/no-ESP systems it is a no-op that
// returns "" and never touches the ESP.
func syncEspGrub() string {
	path, ok := distro.FullEspGrubCfg()
	if !ok {
		return ""
	}
	tool := distro.GrubTool("mkconfig") // grub2-mkconfig | grub-mkconfig
	if err := run.Live(tool, "-o", path); err != nil {
		run.Die("重新生成 ESP grub.cfg 失败: %v", err)
	}
	run.Info("ESP 上的 grub.cfg 为完整配置布局，已同步重新生成：%s", path)
	return path
}

// espFinalizeAction is what clone/restore finalize does with
// the ESP grub.cfg of a distro signed boot chain. The signed
// grub loads that file itself, so its treatment decides whether
// the clone boots at all.
type espFinalizeAction int

const (
	// Stub: repoint the search UUID at the clone's /boot, the
	// historic behaviour, byte-for-byte.
	espFinalizeStubRewrite espFinalizeAction = iota
	// Full config: the file carries the menu entries themselves
	// (EL7, RHEL 8 family) and they still name the source VG —
	// a UUID-only rewrite leaves the clone unbootable (found on
	// vm-ol7-uefi: dracut timed out on the source root device).
	// Regenerate it with mkconfig, like syncEspGrub does for
	// snapshots.
	espFinalizeRegenerate
	// Unknown: not a shape this tool knows — hands off.
	espFinalizeLeaveAlone
)

// espFinalizeActionFor maps ESP grub.cfg content to finalize's
// treatment of it, via the same fingerprint classification the
// snapshot path uses.
func espFinalizeActionFor(content string) espFinalizeAction {
	switch distro.ClassifyEspGrubCfg(content) {
	case distro.EspGrubFull:
		return espFinalizeRegenerate
	case distro.EspGrubStub:
		return espFinalizeStubRewrite
	}
	return espFinalizeLeaveAlone
}

// regenEspGrubCfgChroot regenerates a full-config ESP grub.cfg
// inside the clone chroot, with the clone's own mkconfig — the
// finalize counterpart of syncEspGrub (which runs on a live
// system). efiDir is the ESP's EFI/<distro> directory name;
// hostCfgPath is the same file as seen from the host, for the
// log line. The tool name is probed inside the chroot: the
// running environment may be a different distro (a rescue
// system restoring an EL target is Debian itself).
func regenEspGrubCfgChroot(rootMnt, efiDir, hostCfgPath string) {
	tool := "grub-mkconfig"
	if err := run.Live("chroot", rootMnt, "sh", "-c",
		"command -v grub2-mkconfig >/dev/null 2>&1"); err == nil {
		tool = "grub2-mkconfig"
	}
	espPath := "/boot/efi/EFI/" + efiDir + "/grub.cfg"
	if err := run.Live("chroot", rootMnt, tool, "-o", espPath); err != nil {
		run.Die("重新生成 ESP grub.cfg 失败: %v", err)
	}
	run.Info("ESP 上的 grub.cfg 为完整配置布局，已同步重新生成：%s", hostCfgPath)
}

// healEspGrub regenerates the ESP grub.cfg only when the
// full-config layout is in use AND the snapshot entry is missing
// from it — the state a pre-fix create leaves behind.
func healEspGrub() {
	path, ok := distro.FullEspGrubCfg()
	if !ok {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil || espCfgEntryPresent(string(data)) {
		return
	}
	syncEspGrub()
}
