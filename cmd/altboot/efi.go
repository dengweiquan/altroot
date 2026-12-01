package main

// Structured UEFI boot-entry handling behind the display rework,
// --delete, cleanup and export/import: parse `efibootmgr -v` once
// into a bootState, resolve entries against the partitions that
// actually exist on this machine, and keep every decision that can
// be made without touching hardware in pure, testable functions.

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/dengweiquan/altroot/internal/run"
)

// ---------- 解析 efibootmgr -v ----------

type bootEntry struct {
	Num      string // 四位十六进制，如 "0005"
	Label    string
	Active   bool
	DevPath  string // 设备路径原文
	IsDisk   bool   // 设备路径含 HD(...) 节点
	PartUUID string // HD 节点的 GPT 签名（已转大写）；MBR/无 HD 时为空
	PartNum  string // HD 节点第一字段（分区号，十进制）
	Loader   string // File(...) 节点内容，如 \EFI\ubuntu\shimx64.efi
	Disk     string // 由 PARTUUID 解析出的本机磁盘，如 /dev/vdb；解析不到为空
}

type bootState struct {
	Current string
	Next    string
	Order   []string
	Entries []bootEntry
}

func (s *bootState) byNum(num string) (bootEntry, bool) {
	for _, e := range s.Entries {
		if strings.EqualFold(e.Num, num) {
			return e, true
		}
	}
	return bootEntry{}, false
}

// orderPos returns the 0-based position of num in BootOrder, or -1.
func (s *bootState) orderPos(num string) int {
	for i, n := range s.Order {
		if strings.EqualFold(n, num) {
			return i
		}
	}
	return -1
}

var (
	bootLineRe = regexp.MustCompile(`^Boot([0-9A-Fa-f]{4})(\*?)\s+(.*)$`)
	hdRe       = regexp.MustCompile(`HD\((\d+),([^,]+),([^,\)]+)`)
	fileRe     = regexp.MustCompile(`File\(([^)]*)\)`)
)

// parseDevPath fills IsDisk/PartUUID/PartNum/Loader from a raw
// UEFI device path string.
func parseDevPath(e *bootEntry) {
	m := hdRe.FindStringSubmatch(e.DevPath)
	if m == nil {
		return
	}
	e.IsDisk = true
	e.PartNum = m[1]
	if strings.EqualFold(m[2], "GPT") {
		e.PartUUID = strings.ToUpper(m[3])
	}
	if f := fileRe.FindStringSubmatch(e.DevPath); f != nil {
		e.Loader = f[1]
	}
}

// parseEfiBoot parses `efibootmgr -v` output.
func parseEfiBoot(out string) bootState {
	var st bootState
	var cur *bootEntry
	flush := func() {
		if cur != nil {
			parseDevPath(cur)
			st.Entries = append(st.Entries, *cur)
			cur = nil
		}
	}
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(line, "BootCurrent:"):
			flush()
			st.Current = strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(line, "BootCurrent:")))
		case strings.HasPrefix(line, "BootNext:"):
			flush()
			st.Next = strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(line, "BootNext:")))
		case strings.HasPrefix(line, "BootOrder:"):
			flush()
			rest := strings.TrimSpace(strings.TrimPrefix(line, "BootOrder:"))
			for _, n := range strings.Split(rest, ",") {
				if n = strings.TrimSpace(n); n != "" {
					st.Order = append(st.Order, strings.ToUpper(n))
				}
			}
		default:
			if m := bootLineRe.FindStringSubmatch(line); m != nil {
				flush()
				rest := m[3]
				label, dev := strings.TrimSpace(rest), ""
				if i := strings.Index(rest, "\t"); i >= 0 {
					label, dev = strings.TrimSpace(rest[:i]), strings.TrimSpace(rest[i+1:])
				}
				cur = &bootEntry{Num: strings.ToUpper(m[1]), Label: label, Active: m[2] == "*", DevPath: dev}
				continue
			}
			if cur != nil {
				// 续行：个别固件项的设备路径会折行
				cur.DevPath += strings.TrimSpace(line)
			}
		}
	}
	flush()
	return st
}

// ---------- 本机分区/磁盘枚举 ----------

type partInfo struct {
	Dev  string // 分区设备，如 /dev/sda1
	Disk string // 所属磁盘，如 /dev/sda
}

var pairRe = regexp.MustCompile(`([A-Z]+)="([^"]*)"`)

// parsePairs parses one `lsblk -P` line (KEY="value" pairs, so
// empty fields cannot shift columns the way raw output can).
func parsePairs(line string) map[string]string {
	m := map[string]string{}
	for _, p := range pairRe.FindAllStringSubmatch(line, -1) {
		m[p[1]] = p[2]
	}
	return m
}

// enumerateParts maps every local partition PARTUUID (upper-case)
// to its device and parent disk.
func enumerateParts() map[string]partInfo {
	parts := map[string]partInfo{}
	out, err := run.Out("lsblk", "-P", "-o", "NAME,PKNAME,TYPE,PARTUUID")
	if err != nil {
		return parts
	}
	for _, line := range strings.Split(out, "\n") {
		f := parsePairs(line)
		if f["TYPE"] != "part" || f["PARTUUID"] == "" || f["PKNAME"] == "" {
			continue
		}
		parts[strings.ToUpper(f["PARTUUID"])] = partInfo{
			Dev:  "/dev/" + f["NAME"],
			Disk: "/dev/" + f["PKNAME"],
		}
	}
	return parts
}

type diskInfo struct {
	Model string
	Size  string
}

func enumerateDisks() map[string]diskInfo {
	disks := map[string]diskInfo{}
	out, err := run.Out("lsblk", "-P", "-o", "NAME,TYPE,MODEL,SIZE")
	if err != nil {
		return disks
	}
	for _, line := range strings.Split(out, "\n") {
		f := parsePairs(line)
		if f["TYPE"] == "disk" {
			disks["/dev/"+f["NAME"]] = diskInfo{Model: f["MODEL"], Size: f["SIZE"]}
		}
	}
	return disks
}

// annotateEntries fills each entry's Disk from the PARTUUID map.
func annotateEntries(entries []bootEntry, parts map[string]partInfo) {
	for i := range entries {
		if entries[i].PartUUID == "" {
			continue
		}
		if pi, ok := parts[entries[i].PartUUID]; ok {
			entries[i].Disk = pi.Disk
		}
	}
}

// entryLoc is the human location of an entry: the disk device when
// resolved, otherwise the raw PARTUUID (never a guess).
func entryLoc(e bootEntry) string {
	if e.Disk != "" {
		return e.Disk
	}
	if e.PartUUID != "" {
		return "PARTUUID=" + e.PartUUID
	}
	return "-"
}

// partNumFromDev derives the partition number from a partition
// device path and its parent disk: ("/dev/sda", "/dev/sda1") ->
// "1"; ("/dev/nvme0n1", "/dev/nvme0n1p2") -> "2".
func partNumFromDev(disk, dev string) (string, bool) {
	if !strings.HasPrefix(dev, disk) {
		return "", false
	}
	suf := strings.TrimPrefix(dev[len(disk):], "p")
	if suf == "" {
		return "", false
	}
	for _, c := range suf {
		if c < '0' || c > '9' {
			return "", false
		}
	}
	return suf, true
}

// loadBootState fetches and annotates the live boot state.
func loadBootState() (bootState, map[string]partInfo, error) {
	out, err := run.Out("efibootmgr", "-v")
	if err != nil {
		return bootState{}, nil, err
	}
	st := parseEfiBoot(out)
	parts := enumerateParts()
	annotateEntries(st.Entries, parts)
	return st, parts, nil
}

// ---------- 显示 ----------

// bootDefaultMismatch decides whether the summary should warn that
// the disk this boot came from is not the disk BootOrder will try
// first: the machine only reached the running system because the
// firmware skipped (or fell through) the first entry, and the next
// plain reboot will try that other disk first. Both sides must
// resolve to a local disk — a non-disk entry (PXE, DVD, shell) or an
// unresolvable PARTUUID on either side suppresses the warning rather
// than guessing.
func bootDefaultMismatch(st bootState) (curDisk, firstDisk string, mismatch bool) {
	if st.Current == "" || len(st.Order) == 0 {
		return "", "", false
	}
	cur, ok1 := st.byNum(st.Current)
	first, ok2 := st.byNum(st.Order[0])
	if !ok1 || !ok2 || !cur.IsDisk || !first.IsDisk {
		return "", "", false
	}
	if cur.Disk == "" || first.Disk == "" || cur.Disk == first.Disk {
		return "", "", false
	}
	return cur.Disk, first.Disk, true
}

// printBootSummary prints the "booted from / will boot from"
// summary derived from BootCurrent, BootNext and BootOrder.
func printBootSummary(st bootState) {
	describe := func(num string) (bootEntry, bool) { return st.byNum(num) }
	if st.Current != "" {
		if e, ok := describe(st.Current); ok {
			fmt.Printf(run.Tr("本次启动: %s — %s (Boot%s)")+"\n", entryLoc(e), e.Label, st.Current)
		} else {
			fmt.Printf(run.Tr("本次启动: Boot%s（在启动项列表中未找到）")+"\n", st.Current)
		}
	}
	if st.Next != "" {
		if e, ok := describe(st.Next); ok {
			fmt.Printf(run.Tr("下次启动: %s — %s (Boot%s)（BootNext，仅一次）")+"\n", entryLoc(e), e.Label, st.Next)
		}
		if len(st.Order) > 0 {
			if e, ok := describe(st.Order[0]); ok {
				fmt.Printf(run.Tr("默认启动（BootOrder 首位）: %s — %s (Boot%s)")+"\n", entryLoc(e), e.Label, st.Order[0])
			}
		}
	} else if len(st.Order) > 0 {
		if e, ok := describe(st.Order[0]); ok {
			fmt.Printf(run.Tr("下次启动: %s — %s (Boot%s)")+"\n", entryLoc(e), e.Label, st.Order[0])
		}
	}
	if curDisk, firstDisk, mismatch := bootDefaultMismatch(st); mismatch {
		run.Warn("下次启动将先尝试 %s（BootOrder 首位），本次进入 %s 是固件跳过了它；要把本盘设为默认请运行 altboot -p %s", firstDisk, curDisk, curDisk)
	}
}

// formatEntryLine renders one entry for the show list. Disk
// entries get disk + loader columns; other entries (only shown
// with --all) fall back to their raw device path.
func formatEntryLine(e bootEntry, all bool) string {
	line := fmt.Sprintf("Boot%s  %s", e.Num, e.Label)
	if e.IsDisk {
		line += "  " + entryLoc(e)
		if e.Loader != "" {
			line += "  " + e.Loader
		}
	} else if all && e.DevPath != "" {
		line += "  " + e.DevPath
	}
	if !e.Active {
		line += run.Tr("（未启用）")
	}
	return line
}

// ---------- GRUB 标题折叠（仅显示层） ----------

type titleGroup struct {
	Title  string
	First  int
	Others []int
}

// foldTitles collapses exactly identical titles into one group,
// keeping the first occurrence's index (the numbering shown must
// stay truthful for -p by number).
func foldTitles(titles []string) []titleGroup {
	var groups []titleGroup
	seen := map[string]int{}
	for i, t := range titles {
		if gi, ok := seen[t]; ok {
			groups[gi].Others = append(groups[gi].Others, i)
			continue
		}
		seen[t] = len(groups)
		groups = append(groups, titleGroup{Title: t, First: i})
	}
	return groups
}

// ---------- --delete ----------

// resolveFailure describes why a --delete target did not resolve
// to exactly one entry, so the caller can phrase the error.
type resolveFailure struct {
	Kind string   // "notfound" | "ambiguous"
	Nums []string // ambiguous 时命中的编号
}

var bootNumRe = regexp.MustCompile(`(?i)^(?:boot)?([0-9a-f]{1,4})$`)

// normalizeBootNum maps "5"/"0005"/"Boot0005" to "0005".
func normalizeBootNum(s string) (string, bool) {
	m := bootNumRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return "", false
	}
	n, err := strconv.ParseUint(m[1], 16, 32)
	if err != nil {
		return "", false
	}
	return fmt.Sprintf("%04X", n), true
}

// resolveBootTarget resolves a --delete target: a boot number in
// any common spelling, or an exact label (which must be unique).
func resolveBootTarget(target string, entries []bootEntry) (bootEntry, *resolveFailure) {
	if num, ok := normalizeBootNum(target); ok {
		for _, e := range entries {
			if strings.EqualFold(e.Num, num) {
				return e, nil
			}
		}
		return bootEntry{}, &resolveFailure{Kind: "notfound"}
	}
	var matches []bootEntry
	for _, e := range entries {
		if e.Label == target {
			matches = append(matches, e)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return bootEntry{}, &resolveFailure{Kind: "notfound"}
	default:
		f := &resolveFailure{Kind: "ambiguous"}
		for _, e := range matches {
			f.Nums = append(f.Nums, e.Num)
		}
		return bootEntry{}, f
	}
}

func deleteBootEntry(num string) error {
	return run.Live("efibootmgr", "-b", num, "-B")
}

func cmdDelete(target string) {
	if !run.IsEFI() {
		run.Die("BIOS 模式下没有 UEFI 启动项可管理")
	}
	st, _, err := loadBootState()
	if err != nil {
		run.Die("%v", err)
	}
	e, fail := resolveBootTarget(target, st.Entries)
	if fail != nil {
		if fail.Kind == "ambiguous" {
			run.Die("标签 %q 对应 %d 条启动项，请用编号指定（%s）", target, len(fail.Nums), "Boot"+strings.Join(fail.Nums, ", Boot"))
		}
		run.Die("没找到启动项 %q", target)
	}
	if strings.EqualFold(e.Num, st.Current) {
		run.Die("不能删除当前启动项 Boot%s（本次正是从它启动的）", e.Num)
	}
	run.Info("将删除启动项: Boot%s  %s", e.Num, e.Label)
	run.Info("  所在磁盘: %s", entryLoc(e))
	if e.Loader != "" {
		run.Info("  加载器: %s", e.Loader)
	}
	if !run.Confirm("ALTBOOT_YES", fmt.Sprintf(run.Tr("删除启动项 Boot%s（%s）？"), e.Num, e.Label)) {
		run.Die("已取消")
	}
	if err := deleteBootEntry(e.Num); err != nil {
		run.Die("%v", err)
	}
	run.Info("已删除 Boot%s", e.Num)
}

// ---------- cleanup ----------

const (
	reasonStalePartUUID = "stale-partuuid"
	reasonStaleLoader   = "stale-loader"
	reasonDuplicate     = "duplicate"
)

type entryFacts struct {
	Entry         bootEntry
	PartKnown     bool // PARTUUID 在本机某个分区上存在
	LoaderMissing bool // PartKnown 且 loader 已实际核查为不存在
}

type cleanupCandidate struct {
	Entry    bootEntry
	Reason   string
	KeepNum  string // duplicate 时保留的那条编号
	InOrder  bool
	OrderPos int // 0 起；InOrder 为真时有效
}

// earlierInOrder reports whether a ranks ahead of b for "keep"
// purposes: in BootOrder beats absent, earlier beats later, and
// the lower number breaks ties.
func earlierInOrder(st bootState, a, b bootEntry) bool {
	pa, pb := st.orderPos(a.Num), st.orderPos(b.Num)
	if (pa >= 0) != (pb >= 0) {
		return pa >= 0
	}
	if pa != pb {
		return pa < pb
	}
	return a.Num < b.Num
}

// findCleanupCandidates applies the conservative cleanup rules.
// Only HD-class entries with a GPT PARTUUID are ever considered,
// and BootCurrent is never a candidate — not even as a duplicate
// (it is excluded from the duplicate groups entirely, so nothing
// near it gets flagged either).
func findCleanupCandidates(st bootState, facts []entryFacts) []cleanupCandidate {
	var out []cleanupCandidate
	cand := map[string]bool{}
	add := func(e bootEntry, reason, keep string) {
		if cand[e.Num] {
			return
		}
		cand[e.Num] = true
		c := cleanupCandidate{Entry: e, Reason: reason, KeepNum: keep}
		if p := st.orderPos(e.Num); p >= 0 {
			c.InOrder, c.OrderPos = true, p
		}
		out = append(out, c)
	}
	// (a) 失效项
	for _, f := range facts {
		e := f.Entry
		if !e.IsDisk || e.PartUUID == "" || strings.EqualFold(e.Num, st.Current) {
			continue
		}
		switch {
		case !f.PartKnown:
			add(e, reasonStalePartUUID, "")
		case f.LoaderMissing:
			add(e, reasonStaleLoader, "")
		}
	}
	// (b) 重复项：同 PARTUUID + 同 loader
	groups := map[string][]bootEntry{}
	var keys []string
	for _, e := range st.Entries {
		if !e.IsDisk || e.PartUUID == "" || strings.EqualFold(e.Num, st.Current) {
			continue
		}
		k := e.PartUUID + "|" + strings.ToLower(e.Loader)
		if _, ok := groups[k]; !ok {
			keys = append(keys, k)
		}
		groups[k] = append(groups[k], e)
	}
	sort.Strings(keys)
	for _, k := range keys {
		g := groups[k]
		if len(g) < 2 {
			continue
		}
		keep := g[0]
		for _, e := range g[1:] {
			if earlierInOrder(st, e, keep) {
				keep = e
			}
		}
		for _, e := range g {
			if e.Num != keep.Num {
				add(e, reasonDuplicate, keep.Num)
			}
		}
	}
	return out
}

// espLoaderExists reports whether loader (a \-separated ESP path)
// exists on the ESP partition partDev, mounting it read-only when
// needed. Any failure to check — cannot mount, odd layout —
// reports true: cleanup must never flag an entry it could not
// actually verify.
func espLoaderExists(partDev, loader string) bool {
	rel := strings.ReplaceAll(strings.TrimPrefix(loader, `\`), `\`, "/")
	if rel == "" {
		return true
	}
	mnt := ""
	if out, err := run.Out("lsblk", "-rno", "MOUNTPOINT", partDev); err == nil {
		if f := strings.Fields(out); len(f) > 0 {
			mnt = f[0]
		}
	}
	if mnt == "" {
		tmp, err := os.MkdirTemp("", "altboot-esp-")
		if err != nil {
			return true
		}
		defer os.Remove(tmp)
		if _, err := run.Out("mount", "-o", "ro", partDev, tmp); err != nil {
			return true
		}
		defer run.Out("umount", tmp)
		mnt = tmp
	}
	_, err := os.Stat(filepath.Join(mnt, rel))
	return err == nil
}

func reasonText(c cleanupCandidate) string {
	switch c.Reason {
	case reasonStalePartUUID:
		return run.Tr("PARTUUID 在本机不存在（盘可能已被移除）")
	case reasonStaleLoader:
		return run.Tr("ESP 上的 loader 文件不存在")
	case reasonDuplicate:
		return fmt.Sprintf(run.Tr("与 Boot%s 重复（同盘同 loader）"), c.KeepNum)
	}
	return c.Reason
}

func cmdCleanup() {
	if !run.IsEFI() {
		run.Die("BIOS 模式下没有 UEFI 启动项可管理")
	}
	st, parts, err := loadBootState()
	if err != nil {
		run.Die("%v", err)
	}
	// 采集事实：PARTUUID 归属 + loader 存在性（按 分区|loader 缓存，
	// 同一 ESP 只挂载核查一次）
	loaderCache := map[string]bool{}
	var facts []entryFacts
	for _, e := range st.Entries {
		f := entryFacts{Entry: e}
		if e.IsDisk && e.PartUUID != "" {
			pi, ok := parts[e.PartUUID]
			f.PartKnown = ok
			if ok && e.Loader != "" {
				key := pi.Dev + "|" + strings.ToLower(e.Loader)
				missing, seen := loaderCache[key]
				if !seen {
					missing = !espLoaderExists(pi.Dev, e.Loader)
					loaderCache[key] = missing
				}
				f.LoaderMissing = missing
			}
		}
		facts = append(facts, f)
	}
	cands := findCleanupCandidates(st, facts)
	if len(cands) == 0 {
		fmt.Println(run.Tr("无可清理项"))
		return
	}
	var stale, dups []cleanupCandidate
	for _, c := range cands {
		if c.Reason == reasonDuplicate {
			dups = append(dups, c)
		} else {
			stale = append(stale, c)
		}
	}
	printGroup := func(header string, group []cleanupCandidate) {
		if len(group) == 0 {
			return
		}
		fmt.Println(header)
		for _, c := range group {
			loader := c.Entry.Loader
			if loader == "" {
				loader = "-"
			}
			line := fmt.Sprintf(run.Tr("  Boot%s  %s  %s  %s —— %s"),
				c.Entry.Num, c.Entry.Label, entryLoc(c.Entry), loader, reasonText(c))
			if c.InOrder {
				line += fmt.Sprintf(run.Tr("（在 BootOrder 第 %d 位）"), c.OrderPos+1)
			}
			fmt.Println(line)
		}
	}
	printGroup(fmt.Sprintf(run.Tr("== 失效项（%d） =="), len(stale)), stale)
	printGroup(fmt.Sprintf(run.Tr("== 重复项（%d） =="), len(dups)), dups)

	deleteGroup := func(group []cleanupCandidate) {
		for _, c := range group {
			if err := deleteBootEntry(c.Entry.Num); err != nil {
				run.Die("%v", err)
			}
			run.Info("已删除 Boot%s", c.Entry.Num)
		}
	}
	if !run.Interactive("ALTBOOT_YES") {
		// -y：整批一次确认后执行
		if !run.Confirm("ALTBOOT_YES", fmt.Sprintf(run.Tr("删除以上全部 %d 条候选？"), len(cands))) {
			run.Die("已取消")
		}
		deleteGroup(stale)
		deleteGroup(dups)
		return
	}
	if len(stale) > 0 && run.Confirm("ALTBOOT_YES", fmt.Sprintf(run.Tr("删除上面 %d 条失效项？"), len(stale))) {
		deleteGroup(stale)
	}
	if len(dups) > 0 && run.Confirm("ALTBOOT_YES", fmt.Sprintf(run.Tr("删除上面 %d 条重复项？"), len(dups))) {
		deleteGroup(dups)
	}
}

// ---------- export / import ----------

const exportTool = "altboot"
const exportVersion = 1

type exportEntry struct {
	Label     string `json:"label"`
	PartUUID  string `json:"partuuid"`
	PartNum   string `json:"part"`
	Loader    string `json:"loader"`
	DiskModel string `json:"disk_model"`
	DiskSize  string `json:"disk_size"`
}

type exportFile struct {
	Tool    string        `json:"tool"`
	Version int           `json:"version"`
	Entries []exportEntry `json:"entries"`
	Order   []string      `json:"order"` // PARTUUID：硬盘项在 BootOrder 中的相对次序
}

// diskEntriesInOrder returns the disk-class entries in their
// BootOrder-relative order (entries absent from BootOrder last,
// by number).
func diskEntriesInOrder(st bootState) []bootEntry {
	var out []bootEntry
	inOrder := map[string]bool{}
	for _, n := range st.Order {
		if e, ok := st.byNum(n); ok && e.IsDisk {
			out = append(out, e)
			inOrder[e.Num] = true
		}
	}
	var rest []bootEntry
	for _, e := range st.Entries {
		if e.IsDisk && !inOrder[e.Num] {
			rest = append(rest, e)
		}
	}
	sort.Slice(rest, func(i, j int) bool { return rest[i].Num < rest[j].Num })
	return append(out, rest...)
}

// buildExport assembles the export document from the (annotated)
// live state and the disk inventory.
func buildExport(st bootState, disks map[string]diskInfo) exportFile {
	f := exportFile{Tool: exportTool, Version: exportVersion}
	for _, e := range diskEntriesInOrder(st) {
		ee := exportEntry{Label: e.Label, PartUUID: e.PartUUID, PartNum: e.PartNum, Loader: e.Loader}
		if di, ok := disks[e.Disk]; ok {
			ee.DiskModel, ee.DiskSize = di.Model, di.Size
		}
		f.Entries = append(f.Entries, ee)
		f.Order = append(f.Order, e.PartUUID)
	}
	return f
}

func cmdExport(dest string) {
	if !run.IsEFI() {
		run.Die("BIOS 模式下没有 UEFI 启动项可管理")
	}
	st, _, err := loadBootState()
	if err != nil {
		run.Die("%v", err)
	}
	doc := buildExport(st, enumerateDisks())
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		run.Die("%v", err)
	}
	if dest == "-" {
		fmt.Println(string(data))
		return
	}
	if err := os.WriteFile(dest, append(data, '\n'), 0644); err != nil {
		run.Die("%v", err)
	}
	run.Info("已导出 %d 条硬盘启动项到 %s", len(doc.Entries), dest)
}

type importAction struct {
	Kind  string // "create" | "exists" | "nodisk"
	Entry exportEntry
	Disk  string // create/exists 时的本机磁盘
	Num   string // exists 时已有的条目编号
}

// planImport decides, for each recorded entry, what importing it
// on this machine means. Pure: all live facts arrive as arguments.
func planImport(doc exportFile, st bootState, parts map[string]partInfo) []importAction {
	var out []importAction
	for _, ee := range doc.Entries {
		pu := strings.ToUpper(ee.PartUUID)
		pi, ok := parts[pu]
		if !ok {
			out = append(out, importAction{Kind: "nodisk", Entry: ee})
			continue
		}
		exists := ""
		for _, e := range st.Entries {
			if e.PartUUID == pu && strings.EqualFold(e.Loader, ee.Loader) {
				exists = e.Num
				break
			}
		}
		if exists != "" {
			out = append(out, importAction{Kind: "exists", Entry: ee, Disk: pi.Disk, Num: exists})
			continue
		}
		out = append(out, importAction{Kind: "create", Entry: ee, Disk: pi.Disk})
	}
	return out
}

// frontOrder returns BootOrder with the given numbers moved to
// the front (in the given sequence); every other entry keeps its
// relative order.
func frontOrder(current, front []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, n := range front {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	for _, n := range current {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

func setBootOrder(order []string) error {
	joined := strings.Join(order, ",")
	if err := run.Live("efibootmgr", "-o", joined); err != nil {
		return fmt.Errorf("调整 BootOrder 失败: %w", err)
	}
	run.Info("BootOrder 已更新: %s", joined)
	return nil
}

// createBootEntryAs creates a boot entry with an explicit label and
// loader (the import path; -p instead uses createBootEntry's
// altboot-<disk> label and on-disk loader discovery).
func createBootEntryAs(disk, partnum, partuuid, label, loader string) (string, error) {
	run.Info("在 %s 上创建 UEFI 启动项 (%s)...", disk, label)
	if _, err := run.Out("efibootmgr", "-c", "-d", disk, "-p", partnum,
		"-L", label, "-l", loader); err != nil {
		return "", fmt.Errorf("创建启动项失败: %w", err)
	}
	// Resolve the new number by label + PARTUUID: several entries
	// can share one disk, so findBootNum (first PARTUUID match)
	// is not precise enough here.
	st, _, err := loadBootState()
	if err != nil {
		return "", err
	}
	for _, e := range st.Entries {
		if e.Label == label && e.PartUUID == strings.ToUpper(partuuid) {
			return e.Num, nil
		}
	}
	return "", fmt.Errorf("创建启动项后无法确认编号（标签 %s 未找到）", label)
}

func cmdImport(src string) {
	if !run.IsEFI() {
		run.Die("BIOS 模式下没有 UEFI 启动项可管理")
	}
	var data []byte
	var err error
	if src == "-" {
		data, err = io.ReadAll(os.Stdin)
	} else {
		data, err = os.ReadFile(src)
	}
	if err != nil {
		run.Die("%v", err)
	}
	var doc exportFile
	if err := json.Unmarshal(data, &doc); err != nil {
		run.Die("导入文件解析失败: %v", err)
	}
	if doc.Tool != exportTool || len(doc.Entries) == 0 {
		run.Die("导入文件里没有 altboot 启动项记录")
	}
	st, parts, err := loadBootState()
	if err != nil {
		run.Die("%v", err)
	}
	plan := planImport(doc, st, parts)
	countKind := func(kind string) int {
		n := 0
		for _, a := range plan {
			if a.Kind == kind {
				n++
			}
		}
		return n
	}
	fmt.Printf(run.Tr("导入计划（共 %d 条）:")+"\n", len(plan))
	for _, a := range plan {
		switch a.Kind {
		case "nodisk":
			fmt.Printf(run.Tr("  [跳过] %s（PARTUUID %s）: 本机无此盘（记录中的盘: %s %s）")+"\n",
				a.Entry.Label, a.Entry.PartUUID, a.Entry.DiskModel, a.Entry.DiskSize)
		case "exists":
			fmt.Printf(run.Tr("  [已有] %s -> Boot%s，跳过")+"\n", a.Entry.Label, a.Num)
		case "create":
			fmt.Printf(run.Tr("  [新建] %s -> %s，loader %s")+"\n", a.Entry.Label, a.Disk, a.Entry.Loader)
		}
	}
	creates := countKind("create")
	if creates == 0 {
		run.Info("导入完成: 新建 %d、已存在 %d、本机无盘跳过 %d", 0, countKind("exists"), countKind("nodisk"))
		return
	}
	if !run.Confirm("ALTBOOT_YES", run.Tr("按计划导入？")) {
		run.Die("已取消")
	}
	resultNum := make([]string, len(plan))
	for i, a := range plan {
		switch a.Kind {
		case "exists":
			resultNum[i] = a.Num
		case "create":
			pi := parts[strings.ToUpper(a.Entry.PartUUID)]
			partnum, ok := partNumFromDev(a.Disk, pi.Dev)
			if !ok || partnum == "" {
				partnum = a.Entry.PartNum
			}
			num, err := createBootEntryAs(a.Disk, partnum, a.Entry.PartUUID, a.Entry.Label, a.Entry.Loader)
			if err != nil {
				run.Die("%v", err)
			}
			resultNum[i] = num
			run.Info("已创建 Boot%s（%s）", num, a.Entry.Label)
		}
	}
	// 按记录的相对次序，把导入涉及的条目置于 BootOrder 前部，
	// 其余项相对次序不变。
	var front []string
	for _, n := range resultNum {
		if n != "" {
			front = append(front, n)
		}
	}
	if st2, _, err := loadBootState(); err == nil && len(front) > 0 {
		want := frontOrder(st2.Order, front)
		if strings.Join(want, ",") != strings.Join(st2.Order, ",") {
			if err := setBootOrder(want); err != nil {
				run.Die("%v", err)
			}
			run.Info("已把导入的启动项按记录次序置于 BootOrder 前部（其余项相对次序不变）")
		}
	}
	run.Info("导入完成: 新建 %d、已存在 %d、本机无盘跳过 %d", creates, countKind("exists"), countKind("nodisk"))
}
