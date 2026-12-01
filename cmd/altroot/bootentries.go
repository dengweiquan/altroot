package main

// bootentries.go: re-point the clone's boot entries at the NEW VG.
//
// RHEL-family systems carry the VG name in places Debian lacks:
//
//   - /etc/default/grub: GRUB_CMDLINE_LINUX contains rd.lvm.lv=<vg>/<lv>
//     args, which grub2-mkconfig copies into every generated entry.
//   - BLS: on RHEL/OL 8+ the real entries live in
//     /boot/loader/entries/*.conf; each carries
//     "options root=/dev/mapper/<vg>-<lv> ro rd.lvm.lv=<vg>/<lv> ...".
//     The files are copied verbatim by rsync, and grub.cfg is a stub
//     that never rewrites them.
//
// Without this pass the clone would still reference the SOURCE VG's LVs
// (mounting the source root when both disks are online). The rewrite
// runs before grub-mkconfig so the regenerated grub.cfg is consistent
// too. On systems without such references nothing is modified.

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/dengweiquan/altroot/internal/run"
)

// lvRef identifies one logical volume: its VG and LV name. The
// zero value means "none" (unknown / not applicable).
type lvRef struct {
	vg   string
	name string
}

func (r lvRef) ok() bool { return r.vg != "" && r.name != "" }

// fixRdLvmLv rewrites the rd.lvm.lv set in a kernel-argument
// string so that every surviving entry names an LV the target VG
// will actually have, with the target root among them.
//
// Why this matters: dracut's LVM module activates ONLY the LVs
// named by rd.lvm.lv. A set that points at a renamed or deleted
// LV — or merely omits the real root — leaves the true root LV
// inactive, and the boot waits forever for a root device that
// never appears, dropping to the dracut emergency shell even
// though root= is correct (2026-10-22, 172.16.1.57: the running
// system had moved to the snapshot LV and its original root LV
// was gone, but the boot entry still carried the inherited
// rd.lvm.lv=<vg>/root, so NO LV of the VG was activated; a manual
// vgchange -ay in the emergency shell proved the data intact).
//
// Rules, per rd.lvm.lv=<vg>/<lv> token, in place:
//   - the token naming origRoot becomes targetRoot;
//   - any other token whose LV name exists in the target VG is
//     kept with its VG swapped to the target VG (swap and the
//     like: only the root LV is renamed by a snapshot, and a
//     whole-disk clone preserves LV names);
//   - tokens naming LVs the target will not have (or malformed
//     values) are dropped — keeping one makes dracut wait for a
//     device that never appears.
//
// If the string carried rd.lvm.lv tokens but the result lacks the
// target root, it is appended. A string with no rd.lvm.lv at all
// is returned byte-identical: systems that don't use the
// parameter (Debian) rely on activate-everything semantics and
// must not be given a restriction set.
func fixRdLvmLv(args string, targetRoot lvRef, targetLVs map[string]bool, origRoot lvRef) string {
	out, _, _ := rdLvmLvRewrite(args, targetRoot, targetLVs, origRoot, true)
	return out
}

// rdStale is the diagnosis of a stale rd.lvm.lv activation set —
// the set a grub.cfg regeneration would bake into the default
// entry from /etc/default/grub (see diagnoseRdLvmLv).
type rdStale struct {
	// MissingRoot: the set names LVs but not the current root LV.
	MissingRoot bool
	// Dangling: rd.lvm.lv values ("vg/lv", or the raw value of a
	// malformed token) naming LVs that do not exist on this system.
	Dangling []string
}

// diagnoseRdLvmLv checks the rd.lvm.lv set in toks (the combined
// GRUB_CMDLINE_LINUX{,_DEFAULT} token list, as parseDefaultGrub
// returns it) against the current root LV and the set of LVs
// that actually exist, reporting whether the set is stale.
//
// Why this matters: fixRdLvmLv makes the entries altroot writes
// (and clone targets) immune, but the SOURCE /etc/default/grub is
// copied verbatim into the default entries by every grub.cfg
// regeneration — a kernel update, a manual grub2-mkconfig, and
// altroot's own create/remove alike. A stale set there produces
// a default entry whose root LV dracut never activates, and the
// next boot drops to the emergency shell even though the disk
// and data are intact (proven twice on 2026-10-22: the .57
// incident, and a vm-el7 cleanup where remove's regeneration
// re-poisoned the default entry from the same stale file).
//
// Silent (no warning) when: the token list carries no rd.lvm.lv
// at all, or the root LV is unknown (zero root — the caller
// could not determine it, so there is nothing sound to compare).
func diagnoseRdLvmLv(toks []string, root lvRef, existing map[lvRef]bool) (rdStale, bool) {
	var st rdStale
	if !root.ok() {
		return st, false
	}
	hasRd, hasRoot := false, false
	seen := map[string]bool{}
	for _, t := range toks {
		v, isRd := strings.CutPrefix(t, "rd.lvm.lv=")
		if !isRd {
			continue
		}
		hasRd = true
		vg, lv, found := strings.Cut(v, "/")
		switch {
		case found && lvRef{vg, lv} == root:
			hasRoot = true
		case found && existing[lvRef{vg, lv}]:
			// Names a real LV: fine.
		default:
			// Names an LV the system does not have, or a
			// malformed value: stale either way.
			if !seen[v] {
				seen[v] = true
				st.Dangling = append(st.Dangling, v)
			}
		}
	}
	if !hasRd {
		return rdStale{}, false
	}
	st.MissingRoot = !hasRoot
	return st, st.MissingRoot || len(st.Dangling) > 0
}

// rdLvmLvRewrite is fixRdLvmLv's core; it also reports whether
// the input carried rd.lvm.lv tokens and whether the output
// names the target root, so file-level callers can make the
// append decision across several argument carriers at once
// (fixRdLvmLvText). appendRoot=false suppresses the append.
func rdLvmLvRewrite(args string, targetRoot lvRef, targetLVs map[string]bool, origRoot lvRef, appendRoot bool) (string, bool, bool) {
	if !targetRoot.ok() {
		return args, false, false
	}
	toks := strings.Fields(args)
	usesRd := false
	for _, t := range toks {
		if strings.HasPrefix(t, "rd.lvm.lv=") {
			usesRd = true
			break
		}
	}
	if !usesRd {
		return args, false, false
	}
	target := "rd.lvm.lv=" + targetRoot.vg + "/" + targetRoot.name
	out := make([]string, 0, len(toks)+1)
	hasTarget := false
	for _, t := range toks {
		v, isRd := strings.CutPrefix(t, "rd.lvm.lv=")
		if !isRd {
			out = append(out, t)
			continue
		}
		vg, lv, found := strings.Cut(v, "/")
		switch {
		case found && origRoot.ok() && vg == origRoot.vg && lv == origRoot.name:
			out = append(out, target)
			hasTarget = true
		case found && targetLVs[lv]:
			out = append(out, "rd.lvm.lv="+targetRoot.vg+"/"+lv)
			if lv == targetRoot.name {
				hasTarget = true
			}
		default:
			// Names an LV the target VG will not have (or a
			// malformed value): drop it.
		}
	}
	if appendRoot && !hasTarget {
		out = append(out, target)
		hasTarget = true
	}
	joined := strings.Join(out, " ")
	if joined != "" {
		// Keep the caller's leading separator: some argument
		// strings arrive as "the tail after a prefix" — the
		// snapshot entry is formatted as "ro" + args, the args
		// carrying their own leading space (inheritedArgs).
		// The Fields/Join round-trip dropped it, gluing the
		// first token onto the "ro": "rocrashkernel=auto"
		// silently disabled crashkernel on every rd.lvm.lv
		// entry this rewrite produced (found on vm-ol7-uefi).
		if i := strings.IndexFunc(args, func(r rune) bool { return r != ' ' && r != '\t' }); i > 0 {
			joined = args[:i] + joined
		}
	}
	return joined, true, hasTarget
}

// carrierLine is one line of a boot-config file that carries
// kernel arguments, split into the parts around the argument
// value so the line can be rebuilt byte-identically around a
// rewritten value.
type carrierLine struct {
	head  string // everything before the value (incl. opening quote)
	val   string // the kernel-argument string
	tail  string // closing quote and anything after it
	main  bool   // GRUB_CMDLINE_LINUX proper (preferred append site)
	hadRd bool   // the value carried rd.lvm.lv tokens
}

// parseCarrierLine splits line if it is a kernel-argument
// carrier: a GRUB_CMDLINE_LINUX / GRUB_CMDLINE_LINUX_DEFAULT
// assignment (/etc/default/grub) or a BLS "options" line.
func parseCarrierLine(line string) (carrierLine, bool) {
	trimmed := strings.TrimSpace(line)
	for _, key := range []string{"GRUB_CMDLINE_LINUX_DEFAULT", "GRUB_CMDLINE_LINUX"} {
		if !strings.HasPrefix(trimmed, key+"=") {
			continue
		}
		eq := strings.Index(line, "=")
		rest := strings.TrimSpace(line[eq+1:])
		if len(rest) >= 1 && (rest[0] == '"' || rest[0] == '\'') {
			if end := strings.IndexByte(rest[1:], rest[0]); end >= 0 {
				return carrierLine{
					head: line[:eq+1] + rest[:1],
					val:  rest[1 : 1+end],
					tail: rest[1+end:],
					main: key == "GRUB_CMDLINE_LINUX",
				}, true
			}
		}
		return carrierLine{head: line[:eq+1], val: rest, main: key == "GRUB_CMDLINE_LINUX"}, true
	}
	if trimmed == "options" || strings.HasPrefix(trimmed, "options ") {
		idx := strings.Index(line, "options")
		after := line[idx+len("options"):]
		lead := len(after) - len(strings.TrimLeft(after, " \t"))
		return carrierLine{head: line[:idx+len("options")+lead], val: after[lead:]}, true
	}
	return carrierLine{}, false
}

// fixRdLvmLvText applies the rd.lvm.lv set fixup to the
// kernel-argument carriers inside a boot-config file's text: the
// values of GRUB_CMDLINE_LINUX / GRUB_CMDLINE_LINUX_DEFAULT
// lines (/etc/default/grub) and BLS "options" lines. Every other
// line passes through untouched.
//
// The "target root must be present" rule is applied to the file
// as a whole, not per value: grub2-mkconfig merges
// GRUB_CMDLINE_LINUX and GRUB_CMDLINE_LINUX_DEFAULT into one
// command line, so a root entry in either is enough, and
// appending it to both would only duplicate it. If neither
// names the target root (and some carrier did use rd.lvm.lv),
// it is appended to GRUB_CMDLINE_LINUX, or to the first carrier
// that used rd.lvm.lv (the BLS case: one options line per file).
func fixRdLvmLvText(text string, targetRoot lvRef, targetLVs map[string]bool, origRoot lvRef) (string, bool) {
	lines := strings.Split(text, "\n")
	carriers := make([]*carrierLine, len(lines))
	anyRd, anyTarget := false, false
	for i, line := range lines {
		ci, ok := parseCarrierLine(line)
		if !ok {
			continue
		}
		out, hadRd, hasTarget := rdLvmLvRewrite(ci.val, targetRoot, targetLVs, origRoot, false)
		ci.val, ci.hadRd = out, hadRd
		carriers[i] = &ci
		anyRd = anyRd || hadRd
		anyTarget = anyTarget || hasTarget
	}
	if anyRd && !anyTarget && targetRoot.ok() {
		pick := -1
		for i, ci := range carriers {
			if ci != nil && ci.main {
				pick = i
				break
			}
		}
		if pick < 0 {
			for i, ci := range carriers {
				if ci != nil && ci.hadRd {
					pick = i
					break
				}
			}
		}
		if pick >= 0 {
			ci := carriers[pick]
			tok := "rd.lvm.lv=" + targetRoot.vg + "/" + targetRoot.name
			if ci.val == "" {
				ci.val = tok
			} else {
				ci.val += " " + tok
			}
		}
	}
	changed := false
	for i, ci := range carriers {
		if ci == nil {
			continue
		}
		if nl := ci.head + ci.val + ci.tail; nl != lines[i] {
			lines[i] = nl
			changed = true
		}
	}
	if !changed {
		return text, false
	}
	return strings.Join(lines, "\n"), true
}

// rewriteBootText is the full boot-config rewrite for a clone or
// restored tree: fixRdLvmLvText re-points the rd.lvm.lv set at
// the target VG's real LVs, then rewriteVGRefs swaps the
// remaining VG references (/dev/mapper paths, resume=UUID).
func rewriteBootText(text, oldVG, newVG, rootLV string, targetLVs map[string]bool, oldSwapUUID, newSwapUUID string) (string, bool) {
	out, changed := text, false
	if rootLV != "" {
		if f, c := fixRdLvmLvText(out, lvRef{newVG, rootLV}, targetLVs, lvRef{oldVG, rootLV}); c {
			out, changed = f, true
		}
	}
	if f, c := rewriteVGRefs(out, oldVG, newVG, oldSwapUUID, newSwapUUID); c {
		out, changed = f, true
	}
	return out, changed
}

// fixBootEntryVGs rewrites VG references in the clone's /etc/default/grub
// and BLS entry files under <rootMnt>/boot/loader/entries. It also
// re-points a resume=UUID= kernel argument at the clone's new swap
// UUID: EL10 writes resume as a bare UUID (EL9 used the mapper
// path, which the VG rewrite covered), and an initramfs waiting
// for the source swap's UUID stalls a standalone clone boot
// indefinitely — found on the Rocky 10 fixture, whose clone hung
// in dracut until the resume UUID was fixed by hand.
//
// rootLV is the root LV's (unchanged) name and targetLVs the set
// of LV names the new VG will have; together they drive the
// rd.lvm.lv set fixup (fixRdLvmLv), which a blind VG-prefix swap
// cannot do: it would keep listing LVs the target does not have.
func fixBootEntryVGs(rootMnt, oldVG, newVG, rootLV string, targetLVs map[string]bool, oldSwapUUID, newSwapUUID string) {
	if oldVG == "" {
		return
	}
	rewrite := func(path string) {
		data, err := os.ReadFile(path)
		if err != nil {
			return // absent on many systems — fine
		}
		fixed, changed := rewriteBootText(string(data), oldVG, newVG, rootLV, targetLVs, oldSwapUUID, newSwapUUID)
		if !changed {
			return
		}
		if err := os.WriteFile(path, []byte(fixed), 0644); err != nil {
			run.Warn("更新 %s 失败: %v", path, err)
			return
		}
		run.Info("已更新 %s 的 VG/LV 引用: %s -> %s", path, oldVG, newVG)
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

// rewriteVGRefs swaps source-VG kernel argument references for the new
// VG: /dev/mapper/<escaped(vg)>- prefixes (grep-able both in
// /etc/default/grub and BLS options lines), plus a
// resume=UUID=<old swap> argument for the clone's new swap UUID. It
// returns the new text and whether anything changed.
//
// rd.lvm.lv= is deliberately NOT handled here: swapping only the
// VG prefix would keep entries for LVs the target does not have,
// which is exactly the set fixRdLvmLv exists to correct (it runs
// before this, via rewriteBootText).
func rewriteVGRefs(text, oldVG, newVG, oldSwapUUID, newSwapUUID string) (string, bool) {
	mapperOld := strings.ReplaceAll(oldVG, "-", "--")
	mapperNew := strings.ReplaceAll(newVG, "-", "--")
	changed := false
	out := text
	if o := strings.ReplaceAll(out, "/dev/mapper/"+mapperOld+"-", "/dev/mapper/"+mapperNew+"-"); o != out {
		out, changed = o, true
	}
	if oldSwapUUID != "" && newSwapUUID != "" && oldSwapUUID != newSwapUUID {
		for _, form := range []string{oldSwapUUID, strings.ToLower(oldSwapUUID), strings.ToUpper(oldSwapUUID)} {
			if o := strings.ReplaceAll(out, "resume=UUID="+form, "resume=UUID="+newSwapUUID); o != out {
				out, changed = o, true
			}
		}
	}
	return out, changed
}
