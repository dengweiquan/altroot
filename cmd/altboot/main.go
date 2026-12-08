// Command altboot chooses the next boot target, HP-UX setboot style.
//
//	altboot                 show current primary/alternate boot settings
//	altboot -p <target>      set primary boot target
//	altboot -a <target>      set alternate boot target
//	altboot -N <target>  boot target for the next boot only
//	altboot -r <num|label>  delete one UEFI boot entry
//	altboot cleanup          preview and remove stale/duplicate entries
//	altboot export|import    back up / restore the disk boot entries as JSON
//
// <target> is either a disk (/dev/sda → UEFI layer, BootOrder) or a
// GRUB menu entry title/index (→ GRUB layer, grub-set-default).
// The UEFI entry machinery lives in efi.go.
package main

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/dengweiquan/altroot/internal/cliopt"
	"github.com/dengweiquan/altroot/internal/distro"
	"github.com/dengweiquan/altroot/internal/grub"
	"github.com/dengweiquan/altroot/internal/run"
)

const version = "1.12.1"

const espGUID = "c12a7328-f81f-11d2-ba4b-00a0c93ec93b"

func usage() {
	fmt.Print(`Usage: altboot [-A] | [-y] {-p|-a|-N|-r} TARGET | [-y] -c | {-e|-I} FILE
  -A lists all entries; -N selects the next boot only; -r deletes an entry.
  -c cleans stale entries; -e exports; -I imports; -y skips confirmations.
  -h, --help   Show help.  -V   Show version.
`)
}

// ---------- UEFI 层 ----------

// espPartNum returns the ESP partition number on disk (e.g. "1").
// It parses the GPT natively: altboot used to shell out to sgdisk,
// but EL minimal systems don't ship gdisk — and altroot dropped
// that dependency in v0.7.0 for the same reason.
func espPartNum(disk string) (string, error) {
	f, err := os.Open(disk)
	if err != nil {
		return "", fmt.Errorf("%s 上没找到 ESP 分区", disk)
	}
	defer f.Close()
	for _, ssz := range []int64{512, 4096} {
		if n, err := espInGPT(f, ssz); err == nil {
			return n, nil
		}
	}
	return "", fmt.Errorf("%s 上没找到 ESP 分区", disk)
}

// espInGPT looks for an ESP in the GPT whose header sits at LBA 1
// with the given logical sector size.
func espInGPT(r io.ReaderAt, ssz int64) (string, error) {
	hdr := make([]byte, 92)
	if _, err := r.ReadAt(hdr, ssz); err != nil {
		return "", err
	}
	if string(hdr[0:8]) != "EFI PART" {
		return "", fmt.Errorf("no GPT signature")
	}
	entryLBA := binary.LittleEndian.Uint64(hdr[72:80])
	numEntries := binary.LittleEndian.Uint32(hdr[80:84])
	entrySize := binary.LittleEndian.Uint32(hdr[84:88])
	if entryLBA < 2 || numEntries == 0 || numEntries > 4096 || entrySize < 56 {
		return "", fmt.Errorf("implausible GPT header")
	}
	buf := make([]byte, int64(entrySize)*int64(numEntries))
	if _, err := r.ReadAt(buf, int64(entryLBA)*ssz); err != nil {
		return "", err
	}
	zero := make([]byte, 16)
	for i := 0; i < int(numEntries); i++ {
		e := buf[int64(i)*int64(entrySize):]
		if string(e[0:16]) == string(zero) {
			continue
		}
		if formatGPTGUID(e[0:16]) == espGUID {
			return strconv.Itoa(i + 1), nil
		}
	}
	return "", fmt.Errorf("no ESP in GPT")
}

// formatGPTGUID renders a 16-byte on-disk GPT GUID (first three
// fields little-endian) in canonical lowercase text form.
func formatGPTGUID(b []byte) string {
	return fmt.Sprintf("%08x-%04x-%04x-%02x%02x-%02x%02x%02x%02x%02x%02x",
		binary.LittleEndian.Uint32(b[0:4]),
		binary.LittleEndian.Uint16(b[4:6]),
		binary.LittleEndian.Uint16(b[6:8]),
		b[8], b[9], b[10], b[11], b[12], b[13], b[14], b[15])
}

// findBootNum returns the 4-digit Boot number whose device path matches
// the disk's ESP PARTUUID. Only active entries are considered.
func findBootNum(disk string) (string, error) {
	partnum, err := espPartNum(disk)
	if err != nil {
		return "", err
	}
	base := filepath.Base(disk)
	sep := ""
	if strings.Contains(base, "nvme") || strings.Contains(base, "mmcblk") {
		sep = "p"
	}
	partuuid, err := run.Out("blkid", "-s", "PARTUUID", "-o", "value", disk+sep+partnum)
	if err != nil || partuuid == "" {
		return "", fmt.Errorf("无法获取 ESP 分区 PARTUUID")
	}
	verbose, err := run.Out("efibootmgr", "-v")
	if err != nil {
		return "", err
	}
	re := regexp.MustCompile(`(?m)^Boot([0-9A-Fa-f]{4})\*`)
	var cur string
	var block strings.Builder
	flush := func() string {
		if cur != "" && strings.Contains(strings.ToUpper(block.String()), strings.ToUpper(partuuid)) {
			return cur
		}
		return ""
	}
	for _, line := range strings.Split(verbose, "\n") {
		if m := re.FindStringSubmatch(line); m != nil {
			if n := flush(); n != "" {
				return n, nil
			}
			cur = m[1]
			block.Reset()
			block.WriteString(line)
			continue
		}
		if cur != "" {
			block.WriteString("\n" + line)
		}
	}
	if n := flush(); n != "" {
		return n, nil
	}
	return "", fmt.Errorf("没找到 %s 对应的启动项", disk)
}

// espDevFor returns the ESP partition device for disk + partnum
// (nvme/mmcblk partitions take a "p" separator: nvme0n1p1).
func espDevFor(disk, partnum string) string {
	base := filepath.Base(disk)
	sep := ""
	if strings.Contains(base, "nvme") || strings.Contains(base, "mmcblk") {
		sep = "p"
	}
	return disk + sep + partnum
}

// discoverLoader finds the bootloader on the disk's ESP, mounting it
// temporarily if needed. The second return value reports whether the
// loader was actually seen on the ESP: false means the returned path
// is the last-resort Debian guess (nothing was found, or the ESP
// could not be inspected at all) — callers must verify it before
// trusting it, never write it into NVRAM unchecked.
func discoverLoader(disk, partnum string) (string, bool) {
	const fallback = `\EFI\debian\grubx64.efi`
	espDev := espDevFor(disk, partnum)
	mnt := ""
	if out, err := run.Out("lsblk", "-rno", "MOUNTPOINT", espDev); err == nil {
		if f := strings.Fields(out); len(f) > 0 {
			mnt = f[0]
		}
	}
	if mnt == "" {
		tmp, err := os.MkdirTemp("", "altboot-esp-")
		if err != nil {
			return fallback, false
		}
		defer os.Remove(tmp)
		if err := run.Live("mount", espDev, tmp); err != nil {
			return fallback, false
		}
		defer run.Live("umount", tmp)
		mnt = tmp
	}
	if l := distro.FindEfiLoader(mnt); l != "" {
		return l, true
	}
	return fallback, false
}

// loaderRelPath converts a \-separated ESP loader path to a
// slash-separated path relative to the ESP mountpoint.
func loaderRelPath(loader string) string {
	return strings.ReplaceAll(strings.TrimPrefix(loader, `\`), `\`, "/")
}

// espMountpoint resolves the mountpoint of ESP partition partDev:
// the existing mountpoint when mounted, otherwise a read-only
// temporary mount. The release function undoes a temporary mount
// (nil when the ESP was already mounted).
func espMountpoint(partDev string) (mnt string, release func(), ok bool) {
	if out, err := run.Out("lsblk", "-rno", "MOUNTPOINT", partDev); err == nil {
		if f := strings.Fields(out); len(f) > 0 {
			return f[0], nil, true
		}
	}
	tmp, err := os.MkdirTemp("", "altboot-esp-")
	if err != nil {
		return "", nil, false
	}
	if _, err := run.Out("mount", "-o", "ro", partDev, tmp); err != nil {
		os.Remove(tmp)
		return "", nil, false
	}
	return tmp, func() {
		run.Out("umount", tmp)
		os.Remove(tmp)
	}, true
}

// espLoaderConfirmed reports whether loader positively exists on the
// ESP partition partDev. Unlike espLoaderExists (cleanup's fail-open
// rule: an entry must never be flagged on a check it could not run),
// creation verification fails closed: a loader whose existence could
// not be confirmed must never be left behind in NVRAM.
func espLoaderConfirmed(partDev, loader string) bool {
	rel := loaderRelPath(loader)
	if rel == "" {
		return false
	}
	mnt, release, ok := espMountpoint(partDev)
	if !ok {
		return false
	}
	if release != nil {
		defer release()
	}
	_, err := os.Stat(filepath.Join(mnt, rel))
	return err == nil
}

// listEspLoadersOnMount lists every .efi file under mnt/EFI/ as
// Windows-style paths, in directory/file name order.
func listEspLoadersOnMount(mnt string) []string {
	efiDir := filepath.Join(mnt, "EFI")
	entries, err := os.ReadDir(efiDir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		files, err := os.ReadDir(filepath.Join(efiDir, e.Name()))
		if err != nil {
			continue
		}
		for _, f := range files {
			if f.IsDir() {
				continue
			}
			if strings.HasSuffix(strings.ToLower(f.Name()), ".efi") {
				out = append(out, `\EFI\`+e.Name()+`\`+f.Name())
			}
		}
	}
	return out
}

// listEspLoaders lists the .efi files on the ESP partition partDev
// (capped at 32, for error messages). Nil when the ESP cannot be
// inspected at all.
func listEspLoaders(partDev string) []string {
	mnt, release, ok := espMountpoint(partDev)
	if !ok {
		return nil
	}
	if release != nil {
		defer release()
	}
	out := listEspLoadersOnMount(mnt)
	if len(out) > 32 {
		out = out[:32]
	}
	return out
}

// createBootEntry creates a UEFI boot entry for the disk's ESP.
// The created entry is verified before it is trusted: its loader
// must positively exist on the ESP. On verification failure the
// entry is deleted again and BootOrder is restored to its
// pre-creation order, so a broken entry is never left behind and
// the caller's BootOrder is untouched.
func createBootEntry(disk, loader string) (string, error) {
	partnum, err := espPartNum(disk)
	if err != nil {
		return "", err
	}
	espDev := espDevFor(disk, partnum)
	if loader == "" {
		var found bool
		loader, found = discoverLoader(disk, partnum)
		if !found {
			run.Warn("未在 %s 的 ESP 上找到加载器，暂用回退路径 %s（创建后将校验其存在）", disk, loader)
		}
	}
	// BootOrder before creation, for rollback (efibootmgr -c puts
	// the new entry first, so creation alone already moves it).
	var origOrder []string
	origKnown := false
	if st, _, err := loadBootState(); err == nil {
		origOrder = st.Order
		origKnown = true
	}
	label := "altboot-" + filepath.Base(disk)
	run.Info("在 %s 上创建 UEFI 启动项 (%s)...", disk, label)
	if _, err := run.Out("efibootmgr", "-c", "-d", disk, "-p", partnum,
		"-L", label, "-l", loader); err != nil {
		return "", fmt.Errorf("创建启动项失败: %w", err)
	}
	// Do NOT parse the number out of `efibootmgr -c` output: it
	// prints the whole table, whose first BootXXXX is Boot0000,
	// not the new entry (altboot -p then promoted UiApp to the
	// front of BootOrder — found on Ubuntu 24.04). Resolve the
	// new entry by the disk's ESP PARTUUID instead.
	num := ""
	if n, err := findBootNum(disk); err == nil {
		num = n
	} else {
		out, err := run.Out("efibootmgr")
		if err != nil {
			return "", fmt.Errorf("创建启动项后无法确认编号: %w", err)
		}
		m := regexp.MustCompile(`(?m)^Boot([0-9A-Fa-f]{4})\* ` + regexp.QuoteMeta(label) + `\b`).FindStringSubmatch(out)
		if m == nil {
			return "", fmt.Errorf("创建启动项后无法确认编号（标签 %s 未找到）", label)
		}
		num = m[1]
	}
	if !espLoaderConfirmed(espDev, loader) {
		actual := strings.Join(listEspLoaders(espDev), ", ")
		if actual == "" {
			actual = "-"
		}
		if err := deleteBootEntry(num); err != nil {
			return "", fmt.Errorf(run.Tr("目标磁盘 %s 的新启动项 Boot%s 加载器 %s 在 ESP 上不存在，且删除该条目失败: %v（请手工删除该条目并核对 BootOrder）"), disk, num, loader, err)
		}
		restored := false
		restoreReason := ""
		if origKnown {
			if err := setBootOrder(origOrder); err != nil {
				restoreReason = err.Error()
			} else {
				restored = true
			}
		} else {
			restoreReason = "创建前未能读取 BootOrder"
		}
		msg := fmt.Sprintf(run.Tr("目标磁盘 %s 的新启动项 Boot%s 加载器 %s 在 ESP 上不存在，已删除该条目；ESP 上实际有的加载器：%s"), disk, num, loader, actual)
		if restored {
			msg += "\n" + run.Tr("BootOrder 已恢复创建前顺序")
		} else {
			msg += "\n" + fmt.Sprintf(run.Tr("警告：未能恢复创建前的 BootOrder（%s），请手工核对"), restoreReason)
		}
		return "", fmt.Errorf("%s", msg)
	}
	return num, nil
}

// reorderBoot moves bootnum to the Nth (1-based) position in BootOrder.
func reorderBoot(bootnum string, pos int) error {
	out, err := run.Out("efibootmgr")
	if err != nil {
		return err
	}
	m := regexp.MustCompile(`(?m)^BootOrder:\s*(.*)$`).FindStringSubmatch(out)
	if m == nil {
		return fmt.Errorf("无法读取 BootOrder")
	}
	var order []string
	for _, b := range strings.Split(m[1], ",") {
		b = strings.TrimSpace(b)
		if b != "" && !strings.EqualFold(b, bootnum) {
			order = append(order, b)
		}
	}
	if pos <= 1 {
		order = append([]string{bootnum}, order...)
	} else {
		if pos-1 > len(order) {
			pos = len(order) + 1
		}
		order = append(order[:pos-1], append([]string{bootnum}, order[pos-1:]...)...)
	}
	joined := strings.Join(order, ",")
	if err := run.Live("efibootmgr", "-o", joined); err != nil {
		return fmt.Errorf("调整 BootOrder 失败: %w", err)
	}
	run.Info("BootOrder 已更新: %s", joined)
	return nil
}

// resolveDisk maps a /dev path (disk or partition) to its disk.
func resolveDisk(target string) (string, error) {
	typ, err := run.Out("lsblk", "-rno", "TYPE", target)
	if err != nil {
		return "", fmt.Errorf("不是块设备: %s", target)
	}
	// lsblk may return multiple lines (disk + partitions); take first
	if idx := strings.Index(typ, "\n"); idx > 0 {
		typ = typ[:idx]
	}
	typ = strings.TrimSpace(typ)
	if typ == "disk" {
		return target, nil
	}
	pk, err := run.Out("lsblk", "-rno", "PKNAME", target)
	if err != nil || pk == "" {
		return "", fmt.Errorf("无法确定 %s 所属磁盘", target)
	}
	if idx := strings.Index(pk, "\n"); idx > 0 {
		pk = pk[:idx]
	}
	pk = strings.TrimSpace(pk)
	return "/dev/" + pk, nil
}

// ---------- GRUB 层 ----------

// grubSavedSatisfied reports whether GRUB-layer switching can
// work as-is: /etc/default/grub declares GRUB_DEFAULT=saved, or
// the generated grub.cfg actually defaults to ${saved_entry}.
func grubSavedSatisfied() bool {
	if data, err := os.ReadFile("/etc/default/grub"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if strings.TrimSpace(line) == "GRUB_DEFAULT=saved" {
				return true
			}
		}
	}
	// The running root's /etc/default/grub may lag the config
	// actually baked into /boot — inside a same-disk clone, for
	// instance, where /boot is shared with the source system but
	// /etc was copied earlier. What the bootloader will do is
	// decided by the generated grub.cfg, so accept it as proof.
	if cfg, err := os.ReadFile(distro.GrubCfgPath()); err == nil &&
		strings.Contains(string(cfg), `set default="${saved_entry}"`) {
		return true
	}
	return false
}

// setGrubDefaultSaved rewrites /etc/default/grub content so that
// GRUB_DEFAULT=saved: every uncommented GRUB_DEFAULT= line is
// replaced in place; when there is none (no such line at all, or
// only commented ones) the setting is appended at the end. All
// other lines and their order are preserved. Pure — unit-tested.
func setGrubDefaultSaved(content string) string {
	lines := strings.Split(content, "\n")
	found := false
	for i, line := range lines {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "#") || !strings.HasPrefix(t, "GRUB_DEFAULT=") {
			continue
		}
		lines[i] = "GRUB_DEFAULT=saved"
		found = true
	}
	if found {
		return strings.Join(lines, "\n")
	}
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	return content + "GRUB_DEFAULT=saved\n"
}

// ensureGrubSaved makes GRUB-layer switching possible. When the
// saved criteria already hold it is a no-op. Otherwise it offers
// to fix the setup itself — GRUB_DEFAULT=saved in
// /etc/default/grub plus a grub.cfg regeneration — asking first.
// A refusal returns the manual-fix instructions earlier versions
// printed. If the regeneration fails after the file was changed,
// the error says so plainly (no pretend rollback) and names the
// one command that finishes the job by hand.
func ensureGrubSaved() error {
	if grubSavedSatisfied() {
		return nil
	}
	run.Info("GRUB 层切换需要 GRUB_DEFAULT=saved，当前未满足；altboot 将修改 /etc/default/grub（GRUB_DEFAULT=saved）并重新生成 grub.cfg，然后才能设置默认启动项")
	if !run.Confirm("ALTBOOT_YES", "现在自动完成上述设置？") {
		return fmt.Errorf(run.Tr("GRUB 层切换需要 GRUB_DEFAULT=saved，请先执行：\n  sed -i 's/^GRUB_DEFAULT=.*/GRUB_DEFAULT=saved/' /etc/default/grub && %s"), grubRegenCmd())
	}
	const path = "/etc/default/grub"
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf(run.Tr("读取 /etc/default/grub 失败: %v"), err)
	}
	if err := os.WriteFile(path, []byte(setGrubDefaultSaved(string(data))), 0644); err != nil {
		return fmt.Errorf(run.Tr("写入 /etc/default/grub 失败: %v"), err)
	}
	run.Info("已把 GRUB_DEFAULT 改为 saved，正在重新生成 grub.cfg...")
	name, args := grubRegen()
	if err := run.Live(name, args...); err != nil {
		return fmt.Errorf(run.Tr("重新生成 grub.cfg 失败: %v\n/etc/default/grub 已改为 GRUB_DEFAULT=saved，但 grub.cfg 还未重新生成；排除问题后手动执行 %s 即可完成，无需改回 /etc/default/grub"), err, grubRegenCmd())
	}
	if !grubSavedSatisfied() {
		return fmt.Errorf(run.Tr("重新生成 grub.cfg 后校验仍未通过（/etc/default/grub 与 grub.cfg 均未体现 GRUB_DEFAULT=saved），已停止"))
	}
	return nil
}

// grubRegen returns the command that regenerates grub.cfg on
// this system: the distro-resolved command — update-grub on
// Debian-likes, grub2-mkconfig on the EL family (which has no
// update-grub at all, so the old hint sent EL users to a
// command that does not exist), mkconfig -o the ESP file on
// full-config ESP layouts (where update-grub would write the
// wrong /boot file or fail outright). When no tool can be
// resolved at all it falls back to the old family heuristic so
// the caller still names a concrete command in its error.
func grubRegen() (string, []string) {
	if name, args, err := distro.GrubRegenCmd(); err == nil {
		return name, args
	}
	if distro.Detect().Family == distro.RHEL {
		return "grub2-mkconfig", []string{"-o", distro.GrubCfgPath()}
	}
	return "update-grub", nil
}

// grubRegenCmd renders grubRegen as a single command line, for
// messages that tell the user what to run by hand.
func grubRegenCmd() string {
	name, args := grubRegen()
	return strings.Join(append([]string{name}, args...), " ")
}

// isFirmwareTitle reports whether a GRUB menu title is the UEFI
// firmware-setup entry (fwsetup): selecting it reboots into the
// firmware setup UI — it is not an operating system, which the
// listing annotates so it is not mistaken for one.
func isFirmwareTitle(title string) bool {
	return title == "UEFI Firmware Settings"
}

// ---------- 显示 ----------

func cmdShow(all bool) {
	efi := run.IsEFI()
	if efi {
		fmt.Println(run.Tr("固件模式: UEFI"))
	} else {
		fmt.Println(run.Tr("固件模式: BIOS（无 UEFI 启动项，按磁盘切换不可用；可用 GRUB 菜单项切换或在 BIOS 里调整启动顺序）"))
	}
	fmt.Println("== UEFI ==")
	switch {
	case !efi:
		// BIOS gives the OS no boot-order view at all; the best
		// available fact is which disk the running system lives
		// on, and even that is only an inference.
		for _, mp := range []string{"/boot", "/"} {
			src, err := run.Out("findmnt", "-no", "SOURCE", mp)
			if err != nil || src == "" {
				continue
			}
			if disk, err := resolveDisk(src); err == nil {
				fmt.Printf(run.Tr("当前系统盘（推断）: %s（/ 与 /boot 所在盘；盘序由 BIOS 设置决定，OS 无法得知）")+"\n", disk)
				break
			}
		}
	default:
		if st, _, err := loadBootState(); err == nil {
			printBootSummary(st)
			hidden := 0
			for _, e := range st.Entries {
				if !all && !e.IsDisk {
					hidden++
					continue
				}
				fmt.Println(formatEntryLine(e, all))
			}
			if hidden > 0 {
				fmt.Printf(run.Tr("（另有 %d 个非硬盘启动项已隐藏，加 -A 显示全部）")+"\n", hidden)
			}
			fmt.Println("BootOrder:", strings.Join(st.Order, ","))
		} else {
			fmt.Println(run.Tr("(efibootmgr 不可用)"))
		}
	}
	fmt.Println("\n== GRUB ==")
	if data, err := os.ReadFile("/etc/default/grub"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "GRUB_DEFAULT=") {
				fmt.Println("GRUB_DEFAULT:", strings.TrimPrefix(line, "GRUB_DEFAULT="))
			}
		}
	}
	if out, err := run.Out(distro.GrubTool("editenv"), distro.GrubEnvPath(), "list"); err == nil {
		saved := "(无)"
		for _, line := range strings.Split(out, "\n") {
			if strings.HasPrefix(line, "saved_entry=") {
				saved = strings.TrimPrefix(line, "saved_entry=")
			}
		}
		fmt.Println("saved_entry:", saved)
	}
	fmt.Println(run.Tr("\n菜单项:"))
	for _, g := range foldTitles(grub.BootTitles(distro.GrubCfgPath())) {
		line := fmt.Sprintf("  %d\t%s", g.First, g.Title)
		if isFirmwareTitle(g.Title) {
			line += run.Tr("（固件设置，非系统）")
		}
		if len(g.Others) > 0 {
			var idx []string
			for _, i := range g.Others {
				idx = append(idx, strconv.Itoa(i))
			}
			line += fmt.Sprintf(run.Tr(" ×%d（同名重复，编号 %s）"), len(g.Others)+1, strings.Join(idx, ", "))
		}
		fmt.Println(line)
	}
}

// ---------- 主流程 ----------

var cliSpec = cliopt.Spec{Command: "altboot", ShortHelp: true, Arity: map[rune]int{'h': 0, 'V': 0, 'A': 0, 'p': 0, 'a': 0, 'N': 0, 'r': 0, 'c': 0, 'e': 0, 'I': 0, 'y': 0}}

func main() {
	if len(os.Args) > 1 {
		if hint := map[string]string{"--all": "-A", "--next": "-N TARGET", "--delete": "-r ENTRY", "cleanup": "-c", "export": "-e FILE", "import": "-I FILE", "--version": "-V"}[os.Args[1]]; hint != "" {
			run.Die("use altboot %s", hint)
		}
	}
	args, err := cliSpec.Scan(os.Args[1:])
	if err != nil {
		run.Die("%v; use altboot -h for the new syntax", err)
	}
	if args.Has('h') || args.Has('V') {
		if len(args.Options) != 1 || len(args.Operands) != 0 {
			run.Die("Use -h or -V on its own")
		}
		if args.Has('h') {
			usage()
		} else {
			run.PrintVersion("altboot", version)
		}
		return
	}
	mode, target, showAll := "show", "", args.Has('A')
	for _, opt := range args.Options {
		if opt.Rune == 'A' || opt.Rune == 'y' {
			continue
		}
		if mode != "show" {
			run.Die("Only one boot operation is allowed")
		}
		mode = map[rune]string{'p': "primary", 'a': "alternate", 'N': "next", 'r': "delete", 'c': "cleanup", 'e': "export", 'I': "import"}[opt.Rune]
	}
	want := 1
	if mode == "show" || mode == "cleanup" {
		want = 0
	}
	if len(args.Operands) != want || (showAll && mode != "show") {
		run.Die("用法: altboot [-y] {-p|-a|-N|-r} TARGET；其他操作请用 -h 查询新写法")
	}
	if want == 1 {
		target = args.Operands[0]
		if target == "" {
			run.Die("Target must not be empty")
		}
	}
	run.InitLog("/var/log/altboot.log")
	if args.Has('y') {
		os.Setenv("ALTBOOT_YES", "1")
	}

	run.NeedRoot()
	// Entry-mutating verbs are gated (and start the evaluation
	// period on first use); boot-selection verbs (-p/-N) and
	// read-only verbs never reach the gate. The gate runs after
	// the root check so a run that dies on privileges does not
	// start the clock without doing any work.
	if isWriteMode(mode) {
		enforceLicense()
	}
	switch mode {
	case "show":
		cmdShow(showAll)
		return
	case "delete":
		cmdDelete(target)
		return
	case "cleanup":
		cmdCleanup()
		return
	case "export":
		cmdExport(target)
		return
	case "import":
		cmdImport(target)
		return
	}

	if strings.HasPrefix(target, "/dev/") {
		// ---- UEFI 层 ----
		if !run.IsEFI() {
			run.Die("BIOS 模式下不支持按磁盘切换启动目标（没有 UEFI BootOrder）；请在 BIOS 设置里调整启动盘顺序，或用 GRUB 菜单项切换")
		}
		if _, err := exec.LookPath("efibootmgr"); err != nil {
			run.Die("没找到 efibootmgr")
		}
		disk, err := resolveDisk(target)
		if err != nil {
			run.Die("%v", err)
		}
		bootnum, err := findBootNum(disk)
		if err != nil {
			if bootnum, err = createBootEntry(disk, ""); err != nil {
				run.Die("%v", err)
			}
		}
		run.Info("目标磁盘 %s 对应启动项 Boot%s", disk, bootnum)
		switch mode {
		case "primary":
			if !run.Confirm("ALTBOOT_YES", fmt.Sprintf(run.Tr("把 Boot%s 设为主启动（BootOrder 第一位）？"), bootnum)) {
				run.Die("已取消")
			}
			run.Info("set primary: %s Boot%s", disk, bootnum)
			if err := reorderBoot(bootnum, 1); err != nil {
				run.Die("%v", err)
			}
		case "alternate":
			if !run.Confirm("ALTBOOT_YES", fmt.Sprintf(run.Tr("把 Boot%s 设为备用启动（BootOrder 第二位）？"), bootnum)) {
				run.Die("已取消")
			}
			run.Info("set alternate: %s Boot%s", disk, bootnum)
			if err := reorderBoot(bootnum, 2); err != nil {
				run.Die("%v", err)
			}
		case "next":
			run.Info("set next: %s Boot%s", disk, bootnum)
			if err := run.Live("efibootmgr", "-n", bootnum); err != nil {
				run.Die("设置下次启动失败: %v", err)
			}
			run.Info("下次启动将从 %s (Boot%s) 启动，之后恢复默认", disk, bootnum)
		}
		return
	}

	// ---- GRUB 层 ----
	entry, err := grub.ResolveEntry(target, grub.Entries(distro.GrubCfgPath()))
	if err != nil {
		run.Die("%v", err)
	}
	title := entry.Title
	run.Info("目标 GRUB 项: %s", title)
	if err := ensureGrubSaved(); err != nil {
		run.Die("%v", err)
	}
	switch mode {
	case "primary":
		if !run.Confirm("ALTBOOT_YES", fmt.Sprintf(run.Tr("把 GRUB 默认启动项设为 '%s'？"), title)) {
			run.Die("已取消")
		}
		run.Info("set primary grub: %s", title)
		if err := run.Live(distro.GrubTool("set-default"), entry.Value); err != nil {
			run.Die("%v", err)
		}
		run.Info("已设置")
	case "alternate":
		run.Info("(提示: GRUB 层没有备用启动语义，仅记录)")
		run.Info("set alternate grub: %s", title)
	case "next":
		run.Info("set next grub: %s", title)
		if err := run.Live(distro.GrubTool("reboot"), entry.Value); err != nil {
			run.Die("%v", err)
		}
		run.Info("下次启动将进入 '%s'，之后恢复默认", title)
	}
}
