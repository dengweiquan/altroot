package main

import (
	"reflect"
	"strings"
	"testing"
)

// fakeEfiBootmgrV is modeled on a real table from the test host:
// firmware noise (UiApp, DVD, Misc, Shell, PXE) around two disk
// entries, one of them written with a lower-case PARTUUID.
const fakeEfiBootmgrV = "BootCurrent: 0004\n" +
	"BootNext: 0005\n" +
	"Timeout: 0 seconds\n" +
	"BootOrder: 0004,0005,0001,0000,0003\n" +
	"Boot0000* UiApp\tFBS(0,0)\n" +
	"Boot0001* UEFI QEMU DVD-ROM QM00001 \tPciRoot(0x0)/Pci(0x1f,0x2)/Sata(0,65535,0)\n" +
	"Boot0002* UEFI Misc Device\tPciRoot(0x0)/Pci(0x5,0x0)\n" +
	"Boot0003  EFI Internal Shell\tPciRoot(0x0)/Pci(0x5,0x1)\n" +
	"Boot0004* ubuntu\tHD(1,GPT,11111111-2222-3333-4444-555555555555,0x800,0x100000)/File(\\EFI\\ubuntu\\shimx64.efi)\n" +
	"Boot0005* altroot-vdb\tHD(1,GPT,aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee,0x800,0x100000)/File(\\EFI\\ubuntu\\shimx64.efi)\n" +
	"Boot0006* UEFI PXEv4 (MAC:525400ACA40B)\tPciRoot(0x0)/Pci(0x3,0x0)/MAC(525400aca40b,1)\n"

func TestParseEfiBoot(t *testing.T) {
	st := parseEfiBoot(fakeEfiBootmgrV)
	if st.Current != "0004" || st.Next != "0005" {
		t.Fatalf("Current/Next = %q/%q", st.Current, st.Next)
	}
	if !reflect.DeepEqual(st.Order, []string{"0004", "0005", "0001", "0000", "0003"}) {
		t.Fatalf("Order = %v", st.Order)
	}
	if len(st.Entries) != 7 {
		t.Fatalf("got %d entries, want 7", len(st.Entries))
	}
	u, ok := st.byNum("0004")
	if !ok || !u.IsDisk || !u.Active || u.Label != "ubuntu" {
		t.Fatalf("Boot0004 = %+v", u)
	}
	if u.PartUUID != "11111111-2222-3333-4444-555555555555" || u.PartNum != "1" {
		t.Fatalf("Boot0004 HD = %q/%q", u.PartUUID, u.PartNum)
	}
	if u.Loader != `\EFI\ubuntu\shimx64.efi` {
		t.Fatalf("Boot0004 loader = %q", u.Loader)
	}
	alt, _ := st.byNum("0005")
	if alt.PartUUID != "AAAAAAAA-BBBB-CCCC-DDDD-EEEEEEEEEEEE" {
		t.Fatalf("Boot0005 PARTUUID not upper-cased: %q", alt.PartUUID)
	}
	shell, _ := st.byNum("0003")
	if shell.Active {
		t.Fatal("Boot0003 (no asterisk) must parse as inactive")
	}
	dvd, _ := st.byNum("0001")
	if dvd.Label != "UEFI QEMU DVD-ROM QM00001" {
		t.Fatalf("Boot0001 label = %q", dvd.Label)
	}
	for _, n := range []string{"0000", "0001", "0002", "0003", "0006"} {
		if e, _ := st.byNum(n); e.IsDisk {
			t.Fatalf("Boot%s must not classify as disk: %q", n, e.DevPath)
		}
	}
}

func TestParseDevPathMBR(t *testing.T) {
	e := bootEntry{DevPath: `HD(1,MBR,0x1234abcd,0x800,0x100000)/File(\EFI\BOOT\BOOTX64.EFI)`}
	parseDevPath(&e)
	if !e.IsDisk {
		t.Fatal("MBR HD node must classify as disk")
	}
	if e.PartUUID != "" {
		t.Fatalf("MBR signature is not a PARTUUID, got %q", e.PartUUID)
	}
	if e.Loader != `\EFI\BOOT\BOOTX64.EFI` {
		t.Fatalf("loader = %q", e.Loader)
	}
}

func TestAnnotateAndLoc(t *testing.T) {
	st := parseEfiBoot(fakeEfiBootmgrV)
	parts := map[string]partInfo{
		"11111111-2222-3333-4444-555555555555": {Dev: "/dev/vda1", Disk: "/dev/vda"},
	}
	annotateEntries(st.Entries, parts)
	u, _ := st.byNum("0004")
	if u.Disk != "/dev/vda" || entryLoc(u) != "/dev/vda" {
		t.Fatalf("Boot0004 disk/loc = %q/%q", u.Disk, entryLoc(u))
	}
	alt, _ := st.byNum("0005")
	if alt.Disk != "" || !strings.HasPrefix(entryLoc(alt), "PARTUUID=AAAAAAAA-") {
		t.Fatalf("Boot0005 loc = %q (disk %q)", entryLoc(alt), alt.Disk)
	}
	pxe, _ := st.byNum("0006")
	if entryLoc(pxe) != "-" {
		t.Fatalf("PXE loc = %q", entryLoc(pxe))
	}
}

func TestParsePairs(t *testing.T) {
	f := parsePairs(`NAME="sda1" PKNAME="sda" TYPE="part" PARTUUID="ABC-123"`)
	if f["NAME"] != "sda1" || f["PKNAME"] != "sda" || f["PARTUUID"] != "ABC-123" {
		t.Fatalf("pairs = %v", f)
	}
	f = parsePairs(`NAME="sda" PKNAME="" TYPE="disk" PARTUUID=""`)
	if f["PKNAME"] != "" || f["TYPE"] != "disk" {
		t.Fatalf("empty-field pairs = %v", f)
	}
}

func TestNormalizeBootNum(t *testing.T) {
	cases := map[string]string{
		"5": "0005", "0005": "0005", "Boot0005": "0005", "boot000a": "000A",
		"19": "0019", " 000F ": "000F",
	}
	for in, want := range cases {
		if got, ok := normalizeBootNum(in); !ok || got != want {
			t.Fatalf("normalizeBootNum(%q) = %q,%v want %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", "xyz", "12345", "Boot", "0x12", "-1"} {
		if _, ok := normalizeBootNum(bad); ok {
			t.Fatalf("normalizeBootNum(%q) unexpectedly ok", bad)
		}
	}
}

func TestResolveBootTarget(t *testing.T) {
	dup := "BootCurrent: 0001\n" +
		"BootOrder: 0001\n" +
		"Boot0001* ubuntu\tHD(1,GPT,11111111-2222-3333-4444-555555555555,0x800,0x100000)/File(\\EFI\\ubuntu\\shimx64.efi)\n" +
		"Boot0019* altroot-sdb\tHD(1,GPT,22222222-2222-3333-4444-555555555555,0x800,0x100000)/File(\\EFI\\debian\\grubx64.efi)\n" +
		"Boot001D* altroot-sdb\tHD(1,GPT,22222222-2222-3333-4444-555555555555,0x800,0x100000)/File(\\EFI\\debian\\grubx64.efi)\n"
	st := parseEfiBoot(dup)
	if e, f := resolveBootTarget("19", st.Entries); f != nil || e.Num != "0019" {
		t.Fatalf("by short num: %+v fail=%+v", e, f)
	}
	if e, f := resolveBootTarget("Boot001D", st.Entries); f != nil || e.Num != "001D" {
		t.Fatalf("by BootXXXX: %+v fail=%+v", e, f)
	}
	if e, f := resolveBootTarget("ubuntu", st.Entries); f != nil || e.Num != "0001" {
		t.Fatalf("by unique label: %+v fail=%+v", e, f)
	}
	_, f := resolveBootTarget("altroot-sdb", st.Entries)
	if f == nil || f.Kind != "ambiguous" || !reflect.DeepEqual(f.Nums, []string{"0019", "001D"}) {
		t.Fatalf("ambiguous label: fail=%+v", f)
	}
	if _, f := resolveBootTarget("nope", st.Entries); f == nil || f.Kind != "notfound" {
		t.Fatalf("unknown label: fail=%+v", f)
	}
	if _, f := resolveBootTarget("9999", st.Entries); f == nil || f.Kind != "notfound" {
		t.Fatalf("unknown num: fail=%+v", f)
	}
}

func TestFoldTitles(t *testing.T) {
	got := foldTitles([]string{"a", "b", "a", "c", "b", "b"})
	want := []titleGroup{
		{Title: "a", First: 0, Others: []int{2}},
		{Title: "b", First: 1, Others: []int{4, 5}},
		{Title: "c", First: 3},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("foldTitles = %+v, want %+v", got, want)
	}
	if got := foldTitles(nil); len(got) != 0 {
		t.Fatalf("foldTitles(nil) = %v", got)
	}
}

func TestFindCleanupCandidates(t *testing.T) {
	mk := func(num, label, pu, loader string) bootEntry {
		return bootEntry{Num: num, Label: label, IsDisk: true, PartUUID: pu, Loader: loader}
	}
	st := bootState{
		Current: "0004",
		Order:   []string{"0004", "0005", "001C", "0007"},
		Entries: []bootEntry{
			mk("0004", "ubuntu", "U-CUR", `\EFI\ubuntu\shimx64.efi`),
			mk("0005", "altroot-vdb", "U-OK", `\EFI\ubuntu\shimx64.efi`),
			mk("0019", "altroot-sdb", "U-GONE", `\EFI\debian\grubx64.efi`),
			mk("0007", "broken", "U-OK2", `\EFI\gone\grubx64.efi`),
			mk("001C", "altroot-sdb", "U-DUP", `\EFI\debian\grubx64.efi`),
			mk("001D", "altroot-sdb", "U-DUP", `\EFI\debian\grubx64.efi`),
			mk("0020", "ghost1", "U-GONE2", `\EFI\debian\grubx64.efi`),
			mk("0021", "ghost2", "U-GONE2", `\EFI\debian\grubx64.efi`),
			mk("0009", "dup-of-current", "U-CUR", `\EFI\ubuntu\shimx64.efi`),
			{Num: "0006", Label: "UEFI PXEv4"},
		},
	}
	known := map[string]bool{"U-CUR": true, "U-OK": true, "U-OK2": true, "U-DUP": true}
	var facts []entryFacts
	for _, e := range st.Entries {
		f := entryFacts{Entry: e, PartKnown: known[e.PartUUID]}
		if e.Num == "0007" {
			f.LoaderMissing = true
		}
		facts = append(facts, f)
	}
	cands := findCleanupCandidates(st, facts)
	got := map[string]cleanupCandidate{}
	for _, c := range cands {
		got[c.Entry.Num] = c
	}
	if len(cands) != 5 {
		t.Fatalf("candidates = %v", cands)
	}
	if c := got["0019"]; c.Reason != reasonStalePartUUID {
		t.Fatalf("0019 = %+v", c)
	}
	if c := got["0007"]; c.Reason != reasonStaleLoader || !c.InOrder || c.OrderPos != 3 {
		t.Fatalf("0007 = %+v", c)
	}
	// Both ghosts are stale; the stale reason wins over duplicate.
	for _, n := range []string{"0020", "0021"} {
		if c := got[n]; c.Reason != reasonStalePartUUID {
			t.Fatalf("%s = %+v", n, c)
		}
	}
	// 001C is earlier in BootOrder, so 001D is the duplicate.
	if c := got["001D"]; c.Reason != reasonDuplicate || c.KeepNum != "001C" {
		t.Fatalf("001D = %+v", c)
	}
	for _, n := range []string{"0004", "0005", "001C", "0009", "0006"} {
		if _, bad := got[n]; bad {
			t.Fatalf("Boot%s must never be a candidate", n)
		}
	}
}

func TestPartNumFromDev(t *testing.T) {
	cases := []struct {
		disk, dev, want string
		ok              bool
	}{
		{"/dev/sda", "/dev/sda1", "1", true},
		{"/dev/sda", "/dev/sda12", "12", true},
		{"/dev/nvme0n1", "/dev/nvme0n1p2", "2", true},
		{"/dev/mmcblk0", "/dev/mmcblk0p1", "1", true},
		{"/dev/vdb", "/dev/vdb2", "2", true},
		{"/dev/vdb", "/dev/vdb", "", false},
		{"/dev/sda", "/dev/sdb1", "", false},
		{"/dev/sda", "/dev/sda1x", "", false},
	}
	for _, c := range cases {
		if got, ok := partNumFromDev(c.disk, c.dev); got != c.want || ok != c.ok {
			t.Fatalf("partNumFromDev(%q,%q) = %q,%v want %q,%v", c.disk, c.dev, got, ok, c.want, c.ok)
		}
	}
}

func TestBuildExport(t *testing.T) {
	st := parseEfiBoot(fakeEfiBootmgrV)
	parts := map[string]partInfo{
		"11111111-2222-3333-4444-555555555555": {Dev: "/dev/vda1", Disk: "/dev/vda"},
	}
	annotateEntries(st.Entries, parts)
	disks := map[string]diskInfo{"/dev/vda": {Model: "QEMU HARDDISK", Size: "20G"}}
	doc := buildExport(st, disks)
	if doc.Tool != "altboot" || doc.Version != 1 || len(doc.Entries) != 2 {
		t.Fatalf("doc = %+v", doc)
	}
	// BootOrder-relative order: 0004 (ubuntu) before 0005 (altroot-vdb).
	if doc.Entries[0].Label != "ubuntu" || doc.Entries[1].Label != "altroot-vdb" {
		t.Fatalf("entry order = %q, %q", doc.Entries[0].Label, doc.Entries[1].Label)
	}
	if doc.Entries[0].DiskModel != "QEMU HARDDISK" || doc.Entries[0].DiskSize != "20G" {
		t.Fatalf("disk info = %+v", doc.Entries[0])
	}
	if doc.Entries[0].PartNum != "1" || doc.Entries[0].Loader != `\EFI\ubuntu\shimx64.efi` {
		t.Fatalf("entry = %+v", doc.Entries[0])
	}
	if !reflect.DeepEqual(doc.Order, []string{
		"11111111-2222-3333-4444-555555555555",
		"AAAAAAAA-BBBB-CCCC-DDDD-EEEEEEEEEEEE",
	}) {
		t.Fatalf("Order = %v", doc.Order)
	}
}

func TestPlanImport(t *testing.T) {
	st := parseEfiBoot(fakeEfiBootmgrV)
	parts := map[string]partInfo{
		"11111111-2222-3333-4444-555555555555": {Dev: "/dev/vda1", Disk: "/dev/vda"},
		"DDDD0000-0000-0000-0000-000000000000": {Dev: "/dev/sdc1", Disk: "/dev/sdc"},
	}
	doc := exportFile{Tool: "altboot", Version: 1, Entries: []exportEntry{
		// Exists already (loader compared case-insensitively).
		{Label: "ubuntu", PartUUID: "11111111-2222-3333-4444-555555555555", PartNum: "1", Loader: `\efi\ubuntu\shimx64.efi`},
		// Disk present, entry missing -> create.
		{Label: "altroot-sdc", PartUUID: "dddd0000-0000-0000-0000-000000000000", PartNum: "1", Loader: `\EFI\debian\grubx64.efi`},
		// Disk not present on this machine -> skip.
		{Label: "altroot-sdz", PartUUID: "FFFF0000-0000-0000-0000-000000000000", PartNum: "1", Loader: `\EFI\debian\grubx64.efi`, DiskModel: "OLD DISK", DiskSize: "500G"},
	}}
	plan := planImport(doc, st, parts)
	if len(plan) != 3 {
		t.Fatalf("plan = %+v", plan)
	}
	if plan[0].Kind != "exists" || plan[0].Num != "0004" || plan[0].Disk != "/dev/vda" {
		t.Fatalf("plan[0] = %+v", plan[0])
	}
	if plan[1].Kind != "create" || plan[1].Disk != "/dev/sdc" {
		t.Fatalf("plan[1] = %+v", plan[1])
	}
	if plan[2].Kind != "nodisk" {
		t.Fatalf("plan[2] = %+v", plan[2])
	}
}

func TestFrontOrder(t *testing.T) {
	got := frontOrder([]string{"0004", "0005", "0001", "0000"}, []string{"0009", "0005"})
	if !reflect.DeepEqual(got, []string{"0009", "0005", "0004", "0001", "0000"}) {
		t.Fatalf("frontOrder = %v", got)
	}
	got = frontOrder([]string{"0004"}, []string{"0009", "0009", "0004"})
	if !reflect.DeepEqual(got, []string{"0009", "0004"}) {
		t.Fatalf("frontOrder dedupe = %v", got)
	}
}

// TestBootDefaultMismatch covers the warning decision: warn only
// when the disk this boot came from and the disk at the top of
// BootOrder both resolve to local disks and differ. Non-disk
// entries and unresolvable disks on either side must stay silent.
func TestBootDefaultMismatch(t *testing.T) {
	disk := func(num, dev string) bootEntry {
		return bootEntry{Num: num, Label: "entry-" + num, IsDisk: true, Disk: dev}
	}
	cases := []struct {
		name      string
		st        bootState
		wantCur   string
		wantFirst string
		wantWarn  bool
	}{
		{
			name: "different disks warns",
			st: bootState{Current: "0001", Order: []string{"0000", "0001"}, Entries: []bootEntry{
				disk("0000", "/dev/sda"), disk("0001", "/dev/sdb")}},
			wantCur: "/dev/sdb", wantFirst: "/dev/sda", wantWarn: true,
		},
		{
			name: "same disk via two entries stays silent",
			st: bootState{Current: "0001", Order: []string{"0000", "0001"}, Entries: []bootEntry{
				disk("0000", "/dev/sda"), disk("0001", "/dev/sda")}},
		},
		{
			name: "booted entry first in order stays silent",
			st: bootState{Current: "0000", Order: []string{"0000", "0001"}, Entries: []bootEntry{
				disk("0000", "/dev/sda"), disk("0001", "/dev/sdb")}},
		},
		{
			name: "current entry not a disk stays silent",
			st: bootState{Current: "0006", Order: []string{"0000"}, Entries: []bootEntry{
				{Num: "0006", Label: "PXE"}, disk("0000", "/dev/sda")}},
		},
		{
			name: "first entry not a disk stays silent",
			st: bootState{Current: "0001", Order: []string{"0006", "0000"}, Entries: []bootEntry{
				{Num: "0006", Label: "PXE"}, disk("0000", "/dev/sda"), disk("0001", "/dev/sdb")}},
		},
		{
			name: "current disk unresolved stays silent",
			st: bootState{Current: "0001", Order: []string{"0000"}, Entries: []bootEntry{
				disk("0000", "/dev/sda"), {Num: "0001", IsDisk: true, PartUUID: "AAAA"}}},
		},
		{
			name: "first disk unresolved stays silent",
			st: bootState{Current: "0001", Order: []string{"0000"}, Entries: []bootEntry{
				{Num: "0000", IsDisk: true, PartUUID: "BBBB"}, disk("0001", "/dev/sdb")}},
		},
		{
			name: "current entry missing stays silent",
			st:   bootState{Current: "0009", Order: []string{"0000"}, Entries: []bootEntry{disk("0000", "/dev/sda")}},
		},
		{
			name: "first entry missing stays silent",
			st:   bootState{Current: "0001", Order: []string{"0009"}, Entries: []bootEntry{disk("0001", "/dev/sdb")}},
		},
		{
			name: "empty order stays silent",
			st:   bootState{Current: "0001", Entries: []bootEntry{disk("0001", "/dev/sdb")}},
		},
		{
			name: "empty current stays silent",
			st:   bootState{Order: []string{"0000"}, Entries: []bootEntry{disk("0000", "/dev/sda")}},
		},
	}
	for _, c := range cases {
		cur, first, warn := bootDefaultMismatch(c.st)
		if warn != c.wantWarn || cur != c.wantCur || first != c.wantFirst {
			t.Errorf("%s: bootDefaultMismatch = (%q, %q, %v), want (%q, %q, %v)",
				c.name, cur, first, warn, c.wantCur, c.wantFirst, c.wantWarn)
		}
	}
}
