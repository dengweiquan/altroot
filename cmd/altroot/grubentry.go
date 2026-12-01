package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/dengweiquan/altroot/internal/config"
	"github.com/dengweiquan/altroot/internal/distro"
	"github.com/dengweiquan/altroot/internal/grub"
	"github.com/dengweiquan/altroot/internal/run"
)

// The same-disk clone's GRUB entry is generated from the RUNNING
// system's facts: its title comes from the OS identity (resolved
// in config), the kernel/initrd pair is the newest real pair in
// /boot, the filesystem module matches /boot's actual type, and
// the RHEL family gets the rd.lvm.lv arguments its initramfs
// expects (plus linux16/initrd16 like its own entries). The old
// generator hardcoded the Debian shape — "Debian GNU/Linux"
// title, --class debian, insmod ext2, and the /vmlinuz +
// /initrd.img symlinks — which cannot boot at all on EL systems
// (no such symlinks exist there), as 172.16.1.57 demonstrated.

func buildCloneBootEntry(cfg config.Config, vg, bootUUID, cloneUUID string) string {
	pair, ok := scanBootPair("/boot")
	if !ok {
		run.Die("在 /boot 里找不到可用的内核/initrd 对")
	}
	fsType, _ := run.Out("findmnt", "-no", "FSTYPE", "/boot")
	info := distro.Detect()
	linuxCmd, initrdCmd := entryCmdWords(info, run.IsEFI())
	args := inheritedArgs()
	// The inherited rd.lvm.lv set names the SOURCE root LV;
	// dracut activates only listed LVs, so the set must be
	// re-pointed at the snapshot LV or the snapshot entry waits
	// forever for its root device (see fixRdLvmLv).
	args = snapshotRdArgs(args, vg, cfg.CloneLV)
	class := ""
	if info.ID != "" {
		class = " --class " + info.ID
	}
	// The generated entry inherits the source entry's access
	// posture (see sourceEntryPosture): on a GRUB
	// password-protected system whose source entries carry
	// --unrestricted, a snapshot entry without the flag is a
	// restricted entry and GRUB stops at the authentication
	// prompt even when it is the saved default (found on
	// vm-kylin, Kylin V10 BIOS). Restricted sources stay
	// restricted — booting them asks for the password, which is
	// the system's own policy, not a defect.
	flag := ""
	if posture, protected := sourceEntryPosture(effectiveGrubCfgTexts(), cfg.GrubTitle); posture == postureUnrestricted {
		flag = " --unrestricted"
		run.Info("快照条目继承源条目的免口令姿态（--unrestricted）")
	} else if posture == postureUnknown && protected {
		run.Warn("检测到 GRUB 口令保护，但无法从现有 grub.cfg 确定源条目的限制姿态：快照条目保持受限，启动时需输入 GRUB 口令；源条目带 --unrestricted 时重新 create 可继承免口令姿态")
	}
	return fmt.Sprintf(`
%s  (altroot 自动生成，remove 时会删掉这一段）
menuentry '%s'%s%s --class gnu-linux --class gnu --class os {
    load_video
    insmod gzio
    insmod part_gpt
    insmod %s
    search --no-floppy --fs-uuid --set=root %s
    %s %s root=UUID=%s ro%s
    %s %s
}
%s
`, markerBegin, cfg.GrubTitle, class, flag, fsModule(fsType), bootUUID,
		linuxCmd, pair.kernel, cloneUUID, args, initrdCmd, pair.initrd, markerEnd)
}

// entryPosture is the GRUB access posture a generated entry must
// carry: unrestricted (boots without authentication),
// restricted (authentication required under password
// protection), or unknown (no usable source entry found).
type entryPosture int

const (
	postureUnknown entryPosture = iota
	postureUnrestricted
	postureRestricted
)

// sourceEntryPosture inspects the effective grub.cfg texts and
// returns the posture the generated snapshot entry must inherit
// plus whether GRUB password protection is configured. The
// source entry is the first entry that pickOriginalTitle would
// restore: neither the snapshot entry itself (the altroot
// marker block is stripped first, and titles containing the
// snapshot title are skipped), a submenu path, an os-prober
// entry, nor a rescue entry. The posture comes from the
// measured source grub.cfg lines, never from the distro family
// or any other guess: a source line with --unrestricted yields
// unrestricted; any other source line (plain, or --users)
// yields restricted; no usable source line yields unknown
// (BLS-only systems, whose grub.cfg carries no menuentries,
// land here — the warning branch, not a silent assumption).
func sourceEntryPosture(texts []string, cloneTitle string) (entryPosture, bool) {
	protected := false
	for _, text := range texts {
		if grub.PasswordProtected(text) {
			protected = true
		}
	}
	for _, text := range texts {
		for _, e := range grub.ParseMenuEntries(stripAltrootBlock(text)) {
			if strings.Contains(e.Title, cloneTitle) || strings.Contains(e.Title, ">") || strings.Contains(e.Title, "(on /dev/") || strings.Contains(e.Title, "(0-rescue") {
				continue
			}
			if e.Unrestricted {
				return postureUnrestricted, protected
			}
			return postureRestricted, protected
		}
	}
	return postureUnknown, protected
}

// entryCmdWords picks the kernel/initrd command words for the
// generated entry. Which words GRUB actually has depends on
// its build, not just the firmware: EL7's UEFI GRUB knows ONLY
// linuxefi/initrdefi and answers "can't find command 'linux'"
// to the generic spelling, while its BIOS GRUB wants the
// 16-bit linux16/initrd16; Debian's GRUB uses linux/initrd on
// both firmwares. Choosing by family alone got EL7 UEFI wrong
// (found on vm-ol7-uefi: activate set saved_entry correctly,
// GRUB refused the entry's very first command and the snapshot
// never booted). So mirror the running system's own entries
// first — probe the grub.cfg that actually takes effect — and
// fall back to the family/firmware table only when no existing
// entry can be read (BLS systems, whose grub.cfg carries no
// kernel lines at all).
func entryCmdWords(info distro.Info, efi bool) (string, string) {
	return pickGrubCmdWords(effectiveGrubCfgTexts(), info, efi)
}

// pickGrubCmdWords is entryCmdWords' pure core: the first
// probed text that yields a command pair wins; otherwise the
// family/firmware fallback applies.
func pickGrubCmdWords(texts []string, info distro.Info, efi bool) (string, string) {
	for _, text := range texts {
		if l, i, ok := probeGrubCmdWords(text); ok {
			return l, i
		}
	}
	return fallbackGrubCmdWords(info, efi)
}

// effectiveGrubCfgTexts returns the texts of the grub.cfg
// files whose entries the firmware's GRUB will execute, in
// effect order: the full-config ESP copy when this system
// uses that layout (the file the signed GRUB loads there),
// then /boot's generated config — the file a stub's
// configfile jump lands on. On layouts where /boot holds no
// grub.cfg at all (UOS UEFI) GrubCfgPath already IS the ESP
// file, so it is probed only once.
func effectiveGrubCfgTexts() []string {
	var texts []string
	espPath := ""
	if p, ok := distro.FullEspGrubCfg(); ok {
		espPath = p
		if data, err := os.ReadFile(p); err == nil {
			texts = append(texts, string(data))
		}
	}
	if cfg := distro.GrubCfgPath(); cfg != espPath {
		if data, err := os.ReadFile(cfg); err == nil {
			texts = append(texts, string(data))
		}
	}
	return texts
}

// probeGrubCmdWords extracts the kernel/initrd command-word
// pair from an existing generated grub.cfg: the first entry
// line that loads a kernel decides, and the initrd word is
// the canonical partner of the kernel word (the pairing is
// fixed per GRUB build: linuxefi/initrdefi, linux16/initrd16,
// linux/initrd). The altroot marker block is stripped first —
// mirroring our own previous entry would perpetuate whatever
// words it used, right or wrong.
func probeGrubCmdWords(content string) (linuxCmd, initrdCmd string, ok bool) {
	for _, line := range strings.Split(stripAltrootBlock(content), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		switch f[0] {
		case "linuxefi":
			return "linuxefi", "initrdefi", true
		case "linux16":
			return "linux16", "initrd16", true
		case "linux":
			return "linux", "initrd", true
		}
	}
	return "", "", false
}

// stripAltrootBlock removes the altroot marker block (when
// present) from grub.cfg text.
func stripAltrootBlock(content string) string {
	bi := strings.Index(content, markerBegin)
	if bi < 0 {
		return content
	}
	ei := strings.Index(content[bi:], markerEnd)
	if ei < 0 {
		return content
	}
	return content[:bi] + content[bi+ei+len(markerEnd):]
}

// fallbackGrubCmdWords is the family/firmware table used
// when no existing entry could be probed: RHEL-family UEFI
// GRUB speaks linuxefi/initrdefi, its BIOS GRUB
// linux16/initrd16 (the historic behaviour: the 16-bit
// loaders exist only there, and UEFI GRUB errors straight
// back to the menu on them — found on Rocky 9), everything
// else the generic linux/initrd.
func fallbackGrubCmdWords(info distro.Info, efi bool) (string, string) {
	if info.Family == distro.RHEL {
		if efi {
			return "linuxefi", "initrdefi"
		}
		return "linux16", "initrd16"
	}
	return "linux", "initrd"
}

// altrootEntryPresent reports whether the ALTROOT marker block is
// in the grub.d custom file.
func altrootEntryPresent() bool {
	data, err := os.ReadFile(grubCustom)
	return err == nil && strings.Contains(string(data), markerBegin)
}

// inheritedArgs returns the clone entry's extra kernel arguments,
// inherited from the running system's /etc/default/grub
// (GRUB_CMDLINE_LINUX + GRUB_CMDLINE_LINUX_DEFAULT) so the clone
// boots the same way the source does — console targets,
// crashkernel, quiet, etc. Tokens that must point at the clone
// instead of the source (root=, resume=) are dropped; rd.lvm.lv=
// tokens are kept and re-pointed at the snapshot LV by the
// caller (fixRdLvmLv), because which of them survive depends on
// the VG's LV set, not just on their form.
func inheritedArgs() string {
	data, err := os.ReadFile("/etc/default/grub")
	if err != nil {
		return " quiet"
	}
	toks := filterBootArgs(parseDefaultGrub(string(data)))
	if len(toks) == 0 {
		return ""
	}
	return " " + strings.Join(toks, " ")
}

// parseDefaultGrub extracts the combined token list of
// GRUB_CMDLINE_LINUX and GRUB_CMDLINE_LINUX_DEFAULT.
func parseDefaultGrub(data string) []string {
	var toks []string
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		if k != "GRUB_CMDLINE_LINUX" && k != "GRUB_CMDLINE_LINUX_DEFAULT" {
			continue
		}
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		toks = append(toks, strings.Fields(v)...)
	}
	return toks
}

// filterBootArgs drops arguments that bind the entry to the
// source system. rd.lvm.lv= is NOT dropped here: the caller
// rewrites the set with fixRdLvmLv (see snapshotRdArgs).
func filterBootArgs(toks []string) []string {
	var out []string
	for _, t := range toks {
		switch {
		case strings.HasPrefix(t, "root="),
			strings.HasPrefix(t, "rd_LVM_LV="),
			strings.HasPrefix(t, "resume="):
			// re-derived for the clone by the caller
		default:
			out = append(out, t)
		}
	}
	return out
}

// snapshotRdArgs fixes the inherited rd.lvm.lv set for the
// same-disk snapshot entry: the target root is the snapshot LV,
// the existence set is the VG's current LVs plus the snapshot LV
// itself, and the original root is the LV backing / right now.
func snapshotRdArgs(args, vg, cloneLV string) string {
	targetLVs := map[string]bool{cloneLV: true}
	for _, n := range lvNames(vg) {
		targetLVs[n] = true
	}
	return fixRdLvmLv(args, lvRef{vg, cloneLV}, targetLVs, rootLVRef())
}

// lvNames lists all LV names in a VG.
func lvNames(vg string) []string {
	out, err := run.Out("lvs", "--noheadings", "-o", "lv_name", vg)
	if err != nil {
		return nil
	}
	return strings.Fields(out)
}

// allLVRefs returns the set of all (VG, LV) pairs on the system,
// or nil when lvs fails — callers treat nil as "cannot judge"
// and stay silent rather than guessing.
func allLVRefs() map[lvRef]bool {
	out, err := run.Out("lvs", "--noheadings", "-o", "vg_name,lv_name")
	if err != nil {
		return nil
	}
	set := map[lvRef]bool{}
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) == 2 {
			set[lvRef{f[0], f[1]}] = true
		}
	}
	return set
}

// rootLVRef identifies the LV backing / (the zero value if / is
// not on an LV or cannot be determined).
func rootLVRef() lvRef {
	src, err := run.Out("findmnt", "-no", "SOURCE", "/")
	if err != nil {
		return lvRef{}
	}
	fields := strings.Fields(src)
	if len(fields) == 0 {
		return lvRef{}
	}
	out, err := run.Out("lvs", "--noheadings", "-o", "vg_name,lv_name", fields[0])
	if err != nil {
		return lvRef{}
	}
	f := strings.Fields(out)
	if len(f) != 2 {
		return lvRef{}
	}
	return lvRef{f[0], f[1]}
}

// staleRdWarnings renders one warning per problem in a stale
// rd.lvm.lv diagnosis (see diagnoseRdLvmLv), in the active
// locale. Each names the file, the problem and the fix, so the
// pair stays actionable without further explanation.
func staleRdWarnings(st rdStale, root lvRef) []string {
	var out []string
	rootName := root.vg + "/" + root.name
	if st.MissingRoot {
		out = append(out, fmt.Sprintf(run.Tr("/etc/default/grub 的 rd.lvm.lv 清单未包含当前根 LV %s：重生成 grub.cfg 后 dracut 只激活清单内的 LV，默认条目将因根 LV 未激活而无法启动；请把 GRUB_CMDLINE_LINUX 中的 rd.lvm.lv 修正为包含 %s"), rootName, rootName))
	}
	if len(st.Dangling) > 0 {
		out = append(out, fmt.Sprintf(run.Tr("/etc/default/grub 的 rd.lvm.lv 清单含有本机不存在的 LV（%s）：清单已过期，请从 GRUB_CMDLINE_LINUX 中删去这些条目，或改成本机实际存在的 LV"), strings.Join(st.Dangling, ", ")))
	}
	return out
}

// warnStaleRdLvmLv warns — never fails, never changes the
// caller's outcome — when /etc/default/grub's rd.lvm.lv
// activation set is stale (see diagnoseRdLvmLv). Every probe
// failure stays silent: no /etc/default/grub, / not on an LV,
// or lvs unavailable all leave nothing sound to report.
func warnStaleRdLvmLv() {
	data, err := os.ReadFile("/etc/default/grub")
	if err != nil {
		return
	}
	root := rootLVRef()
	if !root.ok() {
		return
	}
	existing := allLVRefs()
	if existing == nil {
		return
	}
	st, warn := diagnoseRdLvmLv(parseDefaultGrub(string(data)), root, existing)
	if !warn {
		return
	}
	for _, msg := range staleRdWarnings(st, root) {
		run.Warn("%s", msg)
	}
}

// cloneFSTool picks the mkfs for the same-disk clone. The clone
// boots from the SHARED /boot, whose initramfs was built
// (hostonly on EL) for the SOURCE root's filesystem only — a
// clone of a different type cannot be mounted by it and dies
// silently in dracut (found on CentOS 7: xfs source root, ext4
// clone, main initramfs has no ext4 driver at all). So the
// clone's filesystem follows the source root's type.
func cloneFSTool(srcFSType string) (tool string, args []string, fsName string) {
	switch strings.TrimSpace(srcFSType) {
	case "xfs":
		return "mkfs.xfs", []string{"-f", "-L", "altroot"}, "xfs"
	case "btrfs":
		return "mkfs.btrfs", []string{"-f", "-L", "altroot"}, "btrfs"
	default:
		return "mkfs.ext4", []string{"-F", "-L", "altroot"}, "ext4"
	}
}

// sameFSType compares filesystem types, treating the ext family
// as one.
func sameFSType(a, b string) bool {
	norm := func(s string) string {
		switch s {
		case "ext2", "ext3", "ext4":
			return "ext"
		}
		return s
	}
	return norm(a) == norm(b)
}

// rewriteSameDiskFstab points the clone's /etc/fstab entries at
// the clone LVs: mapping is mountpoint -> clone device ("/"
// always, "/var" too for a --with-var clone). Used by create AND
// by sync — the copy in sync overwrites the clone's fstab with
// the source's, so the rewrite must be re-applied every time.
func rewriteSameDiskFstab(cfg config.Config, mapping map[string]string) {
	fstab := filepath.Join(cfg.MountPoint, "etc", "fstab")
	data, err := os.ReadFile(fstab)
	if err != nil {
		run.Warn("快照内没有 /etc/fstab，跳过")
		return
	}
	os.WriteFile(fstab+".altroot-bak", data, 0644)
	if err := os.WriteFile(fstab, []byte(sameDiskFstabContent(string(data), mapping)), 0644); err != nil {
		run.Die("写 fstab 失败: %v", err)
	}
	var parts []string
	for _, mp := range []string{"/", "/var"} { // stable order
		if dev, ok := mapping[mp]; ok {
			parts = append(parts, mp+" -> "+dev)
		}
	}
	run.Info("已重写快照内 /etc/fstab（%s）", strings.Join(parts, ", "))
}

// sameDiskFstabContent rewrites the device field of every
// uncommented fstab line whose mountpoint appears in mapping,
// leaving comments and other entries untouched.
func sameDiskFstabContent(data string, mapping map[string]string) string {
	var out []string
	for _, line := range strings.Split(data, "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 && !strings.HasPrefix(strings.TrimSpace(line), "#") {
			if dev, ok := mapping[f[1]]; ok {
				f[0] = dev
				line = strings.Join(f, " ")
			}
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// pickOriginalTitle is deactivate's fallback when no PREV_DEFAULT
// was recorded: the first grub.cfg title that is neither the
// clone's entry, a submenu path, nor an os-prober entry (those
// point at other roots — including the clone itself).
func pickOriginalTitle(titles []string, cloneTitle string) string {
	for _, t := range titles {
		if strings.Contains(t, cloneTitle) || strings.Contains(t, ">") || strings.Contains(t, "(on /dev/") || strings.Contains(t, "(0-rescue") {
			continue
		}
		return t
	}
	return ""
}

// currentSavedEntry reads saved_entry from the GRUB environment.
func currentSavedEntry() string {
	out, err := run.Out(distro.GrubTool("editenv"), distro.GrubEnvPath(), "list")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "saved_entry=") {
			return strings.TrimPrefix(line, "saved_entry=")
		}
	}
	return ""
}

// mirrorStateToClone writes one state key into the clone's own
// state file (mounting the clone briefly if needed), so commands
// run from inside the clone — deactivate, typically — see the
// same state as the source system.
func mirrorStateToClone(cfg config.Config, key, val string) {
	vg := detectVG(cfg)
	dev := cloneDev(cfg, vg)
	_, notMountedErr := run.Out("mountpoint", "-q", cfg.MountPoint)
	varMp := filepath.Join(cfg.MountPoint, "var")
	_, varNotMountedErr := run.Out("mountpoint", "-q", varMp)
	ensureMounted(cfg, dev)
	weMountedRoot := notMountedErr != nil
	if weMountedRoot { // we mounted it ourselves just now
		defer ensureUnmounted(cfg)
	}
	// In the with-var form the state file lives under /var,
	// i.e. on the var LV: mount it too, or the write lands in
	// the root LV's shadowed /var directory and the booted
	// clone never sees it.
	form := formFromState(cfg)
	if form.WithVar && lvExists(vg, form.VarLV) {
		ensureVarMounted(cfg, cloneLVDev(vg, form.VarLV))
		if !weMountedRoot && varNotMountedErr != nil {
			// Only the var mount is ours; the root was the
			// caller's, so take down just the var mount.
			defer func() { run.Out("umount", varMp) }()
		}
	}
	cloneCfg := cfg
	cloneCfg.StateFile = filepath.Join(cfg.MountPoint, strings.TrimPrefix(cfg.StateFile, "/"))
	stateSet(cloneCfg, key, val)
}

// spliceAltrootBlock inserts the ALTROOT marker block into the
// grub.d content, replacing an existing block whose text differs
// (e.g. an old title or kernel paths). It returns the new content
// and what happened: "added", "updated" or "same".
func spliceAltrootBlock(content, entry string) (string, string) {
	block := strings.TrimSpace(entry)
	if bi := strings.Index(content, markerBegin); bi >= 0 {
		if ei := strings.Index(content[bi:], markerEnd); ei >= 0 {
			end := bi + ei + len(markerEnd)
			if content[bi:end] == block {
				return content, "same"
			}
			return content[:bi] + block + content[end:], "updated"
		}
	}
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	return content + "\n" + block + "\n", "added"
}

type bootPair struct{ kernel, initrd string }

func scanBootPair(dir string) (bootPair, bool) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return bootPair{}, false
	}
	names := make([]string, 0, len(ents))
	for _, e := range ents {
		names = append(names, e.Name())
	}
	return pickBootPair(names)
}

// pickBootPair selects the newest usable kernel+initrd pair from
// /boot file names: versioned pairs win (rescue kernels excluded,
// a version counts only if a matching initrd exists); the Debian
// /vmlinuz + /initrd.img symlinks are the fallback.
func pickBootPair(names []string) (bootPair, bool) {
	set := map[string]bool{}
	for _, n := range names {
		set[n] = true
	}
	initrdFor := func(v string) string {
		for _, cand := range []string{"initramfs-" + v + ".img", "initrd.img-" + v, "initrd-" + v + ".img"} {
			if set[cand] {
				return cand
			}
		}
		return ""
	}
	var vers []string
	for n := range set {
		if !strings.HasPrefix(n, "vmlinuz-") || strings.Contains(n, "rescue") {
			continue
		}
		if v := strings.TrimPrefix(n, "vmlinuz-"); initrdFor(v) != "" {
			vers = append(vers, v)
		}
	}
	if len(vers) > 0 {
		sort.Slice(vers, func(i, j int) bool { return compareVersions(vers[i], vers[j]) < 0 })
		v := vers[len(vers)-1]
		return bootPair{"/vmlinuz-" + v, "/" + initrdFor(v)}, true
	}
	if set["vmlinuz"] && set["initrd.img"] {
		return bootPair{"/vmlinuz", "/initrd.img"}, true
	}
	return bootPair{}, false
}

// compareVersions compares kernel-style version strings: digit
// runs compare numerically, the rest lexically.
func compareVersions(a, b string) int {
	ra, rb := splitRuns(a), splitRuns(b)
	for i := 0; i < len(ra) && i < len(rb); i++ {
		x, y := ra[i], rb[i]
		if isDigits(x) && isDigits(y) {
			xs, ys := strings.TrimLeft(x, "0"), strings.TrimLeft(y, "0")
			if len(xs) != len(ys) {
				if len(xs) < len(ys) {
					return -1
				}
				return 1
			}
			if xs != ys {
				if xs < ys {
					return -1
				}
				return 1
			}
			continue
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	switch {
	case len(ra) < len(rb):
		return -1
	case len(ra) > len(rb):
		return 1
	}
	return 0
}

func splitRuns(s string) []string {
	var runs []string
	for i := 0; i < len(s); {
		j := i
		d := isDigitByte(s[i])
		for j < len(s) && isDigitByte(s[j]) == d {
			j++
		}
		runs = append(runs, s[i:j])
		i = j
	}
	return runs
}

func isDigitByte(c byte) bool { return c >= '0' && c <= '9' }

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isDigitByte(s[i]) {
			return false
		}
	}
	return true
}

// fsModule maps a /boot filesystem type to the GRUB module that
// reads it.
func fsModule(fstype string) string {
	switch strings.TrimSpace(fstype) {
	case "xfs":
		return "xfs"
	case "btrfs":
		return "btrfs"
	}
	return "ext2"
}
