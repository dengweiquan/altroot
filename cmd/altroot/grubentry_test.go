package main

import (
	"strings"
	"testing"

	"github.com/dengweiquan/altroot/internal/distro"
	"github.com/dengweiquan/altroot/internal/run"
)

// EL7's full-config ESP grub.cfg: the distro entries load the
// kernel with linuxefi/initrdefi — the ONLY loader commands
// that build of GRUB has.
const el7EspGrubCfg = `### BEGIN /etc/grub.d/10_linux ###
menuentry 'Oracle Linux Server 7.9, with Linux 3.10.0-1160.el7.x86_64' --class oracle --class gnu-linux --class gnu --class os {
	load_video
	set gfxpayload=keep
	insmod gzio
	insmod part_gpt
	insmod xfs
	search --no-floppy --fs-uuid --set=root 11111111-2222-3333-4444-555555555555
	linuxefi /vmlinuz-3.10.0-1160.el7.x86_64 root=/dev/mapper/ol_vmol7u-root ro crashkernel=auto rd.lvm.lv=ol_vmol7u/root rd.lvm.lv=ol_vmol7u/swap
	initrdefi /initramfs-3.10.0-1160.el7.x86_64.img
}
### END /etc/grub.d/10_linux ###
`

// Debian's generated /boot/grub/grub.cfg (what the ESP stub's
// configfile jump lands on): linux/initrd on both firmwares.
const debianGrubCfg = `### BEGIN /etc/grub.d/10_linux ###
menuentry 'Debian GNU/Linux' --class debian --class gnu-linux --class gnu --class os {
	load_video
	insmod gzio
	insmod part_gpt
	insmod ext2
	search --no-floppy --fs-uuid --set=root aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee
	linux /vmlinuz-6.1.0-18-amd64 root=UUID=aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee ro quiet
	initrd /initrd.img-6.1.0-18-amd64
}
### END /etc/grub.d/10_linux ###
`

// EL BIOS grub.cfg: the 16-bit loaders.
const elBiosGrubCfg = `### BEGIN /etc/grub.d/10_linux ###
menuentry 'CentOS Linux (3.10.0-1160.el7.x86_64) 7 (Core)' --class centos --class gnu-linux --class gnu --class os {
	load_video
	insmod gzio
	insmod part_msdos
	insmod xfs
	search --no-floppy --fs-uuid --set=root 11111111-2222-3333-4444-555555555555
	linux16 /vmlinuz-3.10.0-1160.el7.x86_64 root=/dev/mapper/centos-root ro crashkernel=auto rd.lvm.lv=centos/root
	initrd16 /initramfs-3.10.0-1160.el7.x86_64.img
}
### END /etc/grub.d/10_linux ###
`

// A stub ESP grub.cfg: search + configfile jump, no kernel
// lines at all.
const espStubGrubCfg = `search --fs-uuid 11111111-2222-3333-4444-555555555555 --set=root
set prefix=($root)/grub2
configfile $prefix/grub.cfg
`

// A BLS system's grub.cfg: entries come from blscfg, the file
// itself has no kernel lines to mirror.
const blsGrubCfg = `### BEGIN /etc/grub.d/10_linux ###
insmod blscfg
blscfg
### END /etc/grub.d/10_linux ###
`

func TestProbeGrubCmdWords(t *testing.T) {
	cases := []struct {
		name          string
		content       string
		linux, initrd string
		ok            bool
	}{
		{"el7 uefi full esp config", el7EspGrubCfg, "linuxefi", "initrdefi", true},
		{"debian generated config", debianGrubCfg, "linux", "initrd", true},
		{"el bios config", elBiosGrubCfg, "linux16", "initrd16", true},
		{"stub has nothing to mirror", espStubGrubCfg, "", "", false},
		{"bls config has no kernel lines", blsGrubCfg, "", "", false},
		{"empty", "", "", "", false},
		{
			// A stale altroot block written by a pre-fix
			// binary (generic linux/initrd on EL7 UEFI)
			// must not be mirrored: the distro's own
			// entries decide.
			name:    "own stale block is not mirrored",
			content: el7EspGrubCfg + markerBegin + "\nmenuentry 'Oracle Linux Server 7.9 (altroot)' {\n\tlinux /vmlinuz-3.10.0-1160.el7.x86_64 root=UUID=x ro\n\tinitrd /initramfs-3.10.0-1160.el7.x86_64.img\n}\n" + markerEnd + "\n",
			linux:   "linuxefi", initrd: "initrdefi", ok: true,
		},
		{
			// The marker block comes FIRST here and the
			// distro entries after it: stripping, not
			// scan order, is what protects the probe.
			name:    "own block before distro entries",
			content: markerBegin + "\nmenuentry 'X (altroot)' {\n\tlinux /vmlinuz root=UUID=x ro\n\tinitrd /initrd.img\n}\n" + markerEnd + "\n" + el7EspGrubCfg,
			linux:   "linuxefi", initrd: "initrdefi", ok: true,
		},
	}
	for _, c := range cases {
		l, i, ok := probeGrubCmdWords(c.content)
		if ok != c.ok || l != c.linux || i != c.initrd {
			t.Errorf("%s: got (%q, %q, %v), want (%q, %q, %v)", c.name, l, i, ok, c.linux, c.initrd, c.ok)
		}
	}
}

func TestPickGrubCmdWords(t *testing.T) {
	rhel := distro.Info{ID: "ol", Family: distro.RHEL}
	debian := distro.Info{ID: "debian", Family: distro.Debian}
	cases := []struct {
		name          string
		texts         []string
		info          distro.Info
		efi           bool
		linux, initrd string
	}{
		// Stub layout: the ESP text yields nothing, the
		// real config it jumps to decides (Debian words).
		{"stub then real config", []string{espStubGrubCfg, debianGrubCfg}, debian, true, "linux", "initrd"},
		// Full ESP layout: the ESP copy itself is probed.
		{"full esp config probed", []string{el7EspGrubCfg}, rhel, true, "linuxefi", "initrdefi"},
		// Nothing probeable: family/firmware fallback.
		{"bls falls back to rhel uefi pair", []string{blsGrubCfg}, rhel, true, "linuxefi", "initrdefi"},
		{"no texts: rhel uefi fallback", nil, rhel, true, "linuxefi", "initrdefi"},
		{"no texts: rhel bios fallback", nil, rhel, false, "linux16", "initrd16"},
		{"no texts: debian uefi fallback", nil, debian, true, "linux", "initrd"},
		{"no texts: debian bios fallback", nil, debian, false, "linux", "initrd"},
	}
	for _, c := range cases {
		l, i := pickGrubCmdWords(c.texts, c.info, c.efi)
		if l != c.linux || i != c.initrd {
			t.Errorf("%s: got (%q, %q), want (%q, %q)", c.name, l, i, c.linux, c.initrd)
		}
	}
}

func TestPickBootPairEL(t *testing.T) {
	names := []string{
		"vmlinuz-0-rescue-c5478fbeceac437ea040e2e40491dad7",
		"initramfs-0-rescue-c5478fbeceac437ea040e2e40491dad7.img",
		"vmlinuz-3.10.0-693.el7.x86_64", "initramfs-3.10.0-693.el7.x86_64.img",
		"vmlinuz-3.10.0-1160.el7.x86_64", "initramfs-3.10.0-1160.el7.x86_64.img",
		"initramfs-3.10.0-1160.el7.x86_64kdump.img",
		"grub2", "efi",
	}
	p, ok := pickBootPair(names)
	if !ok || p.kernel != "/vmlinuz-3.10.0-1160.el7.x86_64" || p.initrd != "/initramfs-3.10.0-1160.el7.x86_64.img" {
		t.Fatalf("got %+v ok=%v", p, ok)
	}
}

func TestPickBootPairDebian(t *testing.T) {
	names := []string{
		"vmlinuz-6.1.0-13-amd64", "initrd.img-6.1.0-13-amd64",
		"vmlinuz-6.1.0-18-amd64", "initrd.img-6.1.0-18-amd64",
		"vmlinuz", "initrd.img", "grub",
	}
	p, ok := pickBootPair(names)
	if !ok || p.kernel != "/vmlinuz-6.1.0-18-amd64" || p.initrd != "/initrd.img-6.1.0-18-amd64" {
		t.Fatalf("got %+v ok=%v", p, ok)
	}
	// Symlink-only fallback.
	p2, ok2 := pickBootPair([]string{"vmlinuz", "initrd.img"})
	if !ok2 || p2.kernel != "/vmlinuz" || p2.initrd != "/initrd.img" {
		t.Fatalf("fallback got %+v ok=%v", p2, ok2)
	}
	// A kernel without a matching initrd is unusable.
	if _, ok3 := pickBootPair([]string{"vmlinuz-6.1.0-18-amd64"}); ok3 {
		t.Fatal("expected no pair without initrd")
	}
}

func TestCompareVersions(t *testing.T) {
	if compareVersions("3.10.0-693.el7", "3.10.0-1160.el7") >= 0 {
		t.Fatal("693 should sort before 1160")
	}
	if compareVersions("6.12.0-211.16.1.el10", "6.12.0-55.el10") <= 0 {
		t.Fatal("211 should sort after 55")
	}
	if compareVersions("6.1.0-18-amd64", "6.1.0-18-amd64") != 0 {
		t.Fatal("equal versions")
	}
}

func TestSpliceAltrootBlock(t *testing.T) {
	old := "header\n\n" + markerBegin + "  (altroot 自动生成，remove 时会删掉这一段）\nmenuentry 'Debian GNU/Linux (altroot)' {\n}\n" + markerEnd + "\n"
	entry := "\n" + markerBegin + "  (altroot 自动生成，remove 时会删掉这一段）\nmenuentry 'CentOS Linux 7 (Core) (altroot)' {\n}\n" + markerEnd + "\n"
	out, action := spliceAltrootBlock(old, entry)
	if action != "updated" || !strings.Contains(out, "CentOS Linux 7 (Core) (altroot)") || strings.Contains(out, "Debian GNU/Linux") {
		t.Fatalf("action %q out %q", action, out)
	}
	if !strings.HasPrefix(out, "header\n\n"+markerBegin) {
		t.Fatalf("prefix mangled: %q", out)
	}
	out2, action2 := spliceAltrootBlock(out, entry)
	if action2 != "same" || out2 != out {
		t.Fatalf("second splice: %q", action2)
	}
	out3, action3 := spliceAltrootBlock("# fresh file\n", entry)
	if action3 != "added" || !strings.Contains(out3, "CentOS Linux") {
		t.Fatalf("add: %q %q", action3, out3)
	}
}

func TestParseAndFilterArgs(t *testing.T) {
	data := "GRUB_TIMEOUT=5\nGRUB_CMDLINE_LINUX=\"crashkernel=auto rd.lvm.lv=vg/root rd.lvm.lv=vg/swap rhgb quiet console=ttyS0,115200\"\nGRUB_CMDLINE_LINUX_DEFAULT=\"resume=UUID=abcd root=UUID=efgh\"\n"
	toks := filterBootArgs(parseDefaultGrub(data))
	// root=/resume= are dropped (re-derived for the snapshot);
	// rd.lvm.lv= survives filtering — snapshotRdArgs rewrites the
	// set with fixRdLvmLv before it reaches the entry.
	want := "crashkernel=auto rd.lvm.lv=vg/root rd.lvm.lv=vg/swap rhgb quiet console=ttyS0,115200"
	if strings.Join(toks, " ") != want {
		t.Fatalf("got %q want %q", strings.Join(toks, " "), want)
	}
}

func TestCloneFSTool(t *testing.T) {
	if tool, _, name := cloneFSTool("xfs"); tool != "mkfs.xfs" || name != "xfs" {
		t.Fatalf("xfs: %s %s", tool, name)
	}
	if tool, _, name := cloneFSTool("ext4"); tool != "mkfs.ext4" || name != "ext4" {
		t.Fatalf("ext4: %s %s", tool, name)
	}
	if !sameFSType("ext3", "ext4") || sameFSType("xfs", "ext4") {
		t.Fatal("sameFSType wrong")
	}
}

func TestPickOriginalTitle(t *testing.T) {
	clone := "Rocky Linux 8.10 (Green Obsidian) (altroot)"
	// BLS system: grub.cfg holds only the clone entry and
	// os-prober's entries for the clone — no valid original.
	bls := []string{clone, "Rocky Linux 8.10 (Green Obsidian) (on /dev/mapper/rl-altroot--root)"}
	if got := pickOriginalTitle(bls, clone); got != "" {
		t.Fatalf("BLS list: got %q, want empty", got)
	}
	// Classic list: the source's own entry comes first.
	el7 := []string{"CentOS Linux (3.10.0-1160.el7.x86_64) 7 (Core)", "CentOS Linux (0-rescue) 7 (Core)", "CentOS Linux 7 (Core) (altroot)"}
	if got := pickOriginalTitle(el7, "CentOS Linux 7 (Core) (altroot)"); got != el7[0] {
		t.Fatalf("EL7 list: got %q", got)
	}
	// UOS indented-top-level list (what Titles now returns for
	// the ESP full-config layout): the bare indented source
	// entry comes first and is picked; the os-prober children
	// (Parent>Child, "(on /dev/") and the altroot entry are
	// skipped. Before the indentation fix the source entry was
	// invisible and this returned "".
	uos := []string{
		"UOS Server 20 (4.19.90-2403.3.0.0270.84.uel20.x86_64)",
		"UOS Server 20 (4.19.90-2403.3.0.0270.84.uel20.x86_64) (recovery mode)",
		"OS Prober>UOS Server 20 (4.19.90-2403.3.0.0270.84.uel20.x86_64) (on /dev/mapper/uos--uefi--vg--1101-root)",
		"UOS Server 20 (altroot)",
	}
	if got := pickOriginalTitle(uos, "UOS Server 20 (altroot)"); got != uos[0] {
		t.Fatalf("UOS list: got %q", got)
	}
}

func TestSameDiskFstabContent(t *testing.T) {
	in := "# comment\nUUID=16928d39-012c-48a4-a3fc-cca37ac173e4 / xfs defaults 0 0\nUUID=7014901f /boot xfs defaults 0 0\n#UUID=deadbeef / xfs defaults 0 0\n"
	want := "# comment\n/dev/mapper/vg-altroot--root / xfs defaults 0 0\nUUID=7014901f /boot xfs defaults 0 0\n#UUID=deadbeef / xfs defaults 0 0\n"
	if got := sameDiskFstabContent(in, map[string]string{"/": "/dev/mapper/vg-altroot--root"}); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

// The stale-set diagnosis behind the create/remove/status
// warning: /etc/default/grub's rd.lvm.lv list vs. the current
// root LV and the LVs that exist. (2026-10-22: a stale list
// dropped two different boots to the dracut emergency shell.)
func TestDiagnoseRdLvmLv(t *testing.T) {
	root := lvRef{"vgos", "altroot-root"}
	existing := map[lvRef]bool{
		{"vgos", "altroot-root"}: true,
		{"vgos", "swap"}:         true,
		{"vgos", "home"}:         true,
	}
	cases := []struct {
		name         string
		toks         []string
		root         lvRef
		wantWarn     bool
		wantMissing  bool
		wantDangling []string
	}{
		{
			name: "healthy set",
			toks: []string{"ro", "rd.lvm.lv=vgos/altroot-root", "rd.lvm.lv=vgos/swap", "quiet"},
			root: root,
		},
		{
			name:        "root missing, listed LVs all exist",
			toks:        []string{"rd.lvm.lv=vgos/swap", "rd.lvm.lv=vgos/home"},
			root:        root,
			wantWarn:    true,
			wantMissing: true,
		},
		{
			name:         "dangling LV next to a healthy root",
			toks:         []string{"rd.lvm.lv=vgos/altroot-root", "rd.lvm.lv=vgos/root"},
			root:         root,
			wantWarn:     true,
			wantDangling: []string{"vgos/root"},
		},
		{
			name:         ".57 shape: running from the snapshot, list still names the deleted original root",
			toks:         []string{"crashkernel=auto", "rd.lvm.lv=vgos/root", "rd.lvm.lv=vgos/swap", "quiet"},
			root:         root,
			wantWarn:     true,
			wantMissing:  true,
			wantDangling: []string{"vgos/root"},
		},
		{
			name: "no rd.lvm.lv at all (Debian-style)",
			toks: []string{"ro", "quiet"},
			root: root,
		},
		{
			name: "root LV unknown: silent even with a broken set",
			toks: []string{"rd.lvm.lv=vgos/root"},
			root: lvRef{},
		},
		{
			name:         "malformed value counts as dangling",
			toks:         []string{"rd.lvm.lv=vgos/altroot-root", "rd.lvm.lv=noslash"},
			root:         root,
			wantWarn:     true,
			wantDangling: []string{"noslash"},
		},
		{
			name:         "duplicate dangling value reported once",
			toks:         []string{"rd.lvm.lv=vgos/altroot-root", "rd.lvm.lv=vgos/root", "rd.lvm.lv=vgos/root"},
			root:         root,
			wantWarn:     true,
			wantDangling: []string{"vgos/root"},
		},
		{
			name:         "LV existing only in another VG is dangling here",
			toks:         []string{"rd.lvm.lv=vgos/altroot-root", "rd.lvm.lv=other/swap"},
			root:         root,
			wantWarn:     true,
			wantDangling: []string{"other/swap"},
		},
	}
	for _, c := range cases {
		st, warn := diagnoseRdLvmLv(c.toks, c.root, existing)
		if warn != c.wantWarn {
			t.Errorf("%s: warn = %v, want %v (stale: %+v)", c.name, warn, c.wantWarn, st)
			continue
		}
		if !warn {
			continue
		}
		if st.MissingRoot != c.wantMissing {
			t.Errorf("%s: MissingRoot = %v, want %v", c.name, st.MissingRoot, c.wantMissing)
		}
		if strings.Join(st.Dangling, ",") != strings.Join(c.wantDangling, ",") {
			t.Errorf("%s: Dangling = %v, want %v", c.name, st.Dangling, c.wantDangling)
		}
	}
}

// GRUB_CMDLINE_LINUX and _DEFAULT are two halves of one set:
// the root entry living in _DEFAULT must satisfy the check just
// like one in the main variable (parseDefaultGrub merges them).
func TestDiagnoseRdLvmLvSplitCarriers(t *testing.T) {
	data := "GRUB_CMDLINE_LINUX=\"console=tty0 rd.lvm.lv=vgos/swap\"\n" +
		"GRUB_CMDLINE_LINUX_DEFAULT=\"rd.lvm.lv=vgos/altroot-root quiet\"\n"
	existing := map[lvRef]bool{{"vgos", "altroot-root"}: true, {"vgos", "swap"}: true}
	if _, warn := diagnoseRdLvmLv(parseDefaultGrub(data), lvRef{"vgos", "altroot-root"}, existing); warn {
		t.Fatal("set split across both carriers is healthy; got a warning")
	}
	// And a dangling entry hiding in _DEFAULT is still caught.
	data = "GRUB_CMDLINE_LINUX=\"rd.lvm.lv=vgos/altroot-root rd.lvm.lv=vgos/swap\"\n" +
		"GRUB_CMDLINE_LINUX_DEFAULT=\"rd.lvm.lv=vgos/gone\"\n"
	st, warn := diagnoseRdLvmLv(parseDefaultGrub(data), lvRef{"vgos", "altroot-root"}, existing)
	if !warn || len(st.Dangling) != 1 || st.Dangling[0] != "vgos/gone" {
		t.Fatalf("dangling in _DEFAULT: warn=%v stale=%+v", warn, st)
	}
}

// The rendered warnings must name the file, the current root LV
// and the offending entries — in both locales (the strings are
// catalog keys; the parity test covers the verb shapes).
func TestStaleRdWarnings(t *testing.T) {
	root := lvRef{"vgos", "altroot-root"}
	st := rdStale{MissingRoot: true, Dangling: []string{"vgos/root"}}
	savedEnglish := run.English
	defer func() { run.English = savedEnglish }()

	run.English = false
	zh := staleRdWarnings(st, root)
	if len(zh) != 2 {
		t.Fatalf("zh warnings = %d, want 2: %v", len(zh), zh)
	}
	if !strings.Contains(zh[0], "/etc/default/grub") || !strings.Contains(zh[0], "vgos/altroot-root") {
		t.Errorf("zh missing-root warning lacks file/root: %q", zh[0])
	}
	if !strings.Contains(zh[1], "vgos/root") {
		t.Errorf("zh dangling warning lacks the entry: %q", zh[1])
	}

	run.English = true
	en := staleRdWarnings(st, root)
	if len(en) != 2 || !strings.Contains(en[0], "current root LV vgos/altroot-root") || !strings.Contains(en[1], "vgos/root") {
		t.Errorf("en warnings off: %v", en)
	}

	if got := staleRdWarnings(rdStale{}, root); len(got) != 0 {
		t.Errorf("empty diagnosis rendered %v, want nothing", got)
	}
}

// Posture inheritance matrix: the generated snapshot entry must
// carry --unrestricted exactly when the measured source entry
// does; a restricted source stays restricted; no usable source
// line is unknown, and password protection without a source
// line is the warning branch, not a silent assumption.
func TestSourceEntryPosture(t *testing.T) {
	cloneTitle := "Kylin V10 SP3 (altroot)"
	cases := []struct {
		name      string
		texts     []string
		want      entryPosture
		protected bool
	}{
		{
			"kylin password-protected unrestricted source",
			[]string{"set superusers=\"root\"\npassword_pbkdf2 root abc\nexport superusers\n### BEGIN /etc/grub.d/10_linux ###\nmenuentry 'Kylin V10 SP3, with Linux 4.19.90' --class kylin --unrestricted {\n\tlinux /vmlinuz root=UUID=xxx ro\n}\n### END /etc/grub.d/10_linux ###\n"},
			postureUnrestricted, true,
		},
		{
			"restricted --users source stays restricted",
			[]string{"set superusers=\"root\"\nmenuentry 'Kylin V10 SP3' --users root --class kylin {\n\tlinux /vmlinuz root=UUID=xxx ro\n}\n"},
			postureRestricted, true,
		},
		{
			"plain source under protection stays restricted",
			[]string{"set superusers=\"root\"\nmenuentry 'Kylin V10 SP3' --class kylin {\n\tlinux /vmlinuz root=UUID=xxx ro\n}\n"},
			postureRestricted, true,
		},
		{
			"unrestricted source without protection",
			[]string{"menuentry 'Debian GNU/Linux' --class debian --unrestricted {\n\tlinux /vmlinuz root=UUID=xxx ro\n}\n"},
			postureUnrestricted, false,
		},
		{
			"protection but no usable source line",
			[]string{"set superusers=\"root\"\npassword_pbkdf2 root abc\n"},
			postureUnknown, true,
		},
		{
			"no protection no entries",
			[]string{"# empty grub.cfg\n"},
			postureUnknown, false,
		},
		{
			"previous altroot block is stripped, not picked",
			[]string{"### ALTROOT BEGIN ###\nmenuentry 'Kylin V10 SP3 (altroot)' --class kylin --unrestricted {\n\tlinux /vmlinuz root=UUID=yyy ro\n}\n### ALTROOT END ###\nmenuentry 'Kylin V10 SP3' --class kylin {\n\tlinux /vmlinuz root=UUID=xxx ro\n}\n"},
			postureRestricted, false,
		},
		{
			"submenu child skipped, top entry wins",
			[]string{"submenu 'Advanced' {\n\tmenuentry 'Child' --unrestricted {\n\t\tlinux /vmlinuz root=UUID=xxx ro\n\t}\n}\nmenuentry 'Top' --class os {\n\tlinux /vmlinuz root=UUID=xxx ro\n}\n"},
			postureRestricted, false,
		},
		{
			"os-prober entry skipped",
			[]string{"menuentry 'Windows (on /dev/sda1)' --class windows {\n\tchainloader /EFI/Microsoft/Boot/bootmgfw.efi\n}\nmenuentry 'Kylin V10 SP3' --class kylin --unrestricted {\n\tlinux /vmlinuz root=UUID=xxx ro\n}\n"},
			postureUnrestricted, false,
		},
		{
			"first effective text wins",
			[]string{
				"menuentry 'First' --class os {\n\tlinux /vmlinuz root=UUID=xxx ro\n}\n",
				"menuentry 'Second' --class os --unrestricted {\n\tlinux /vmlinuz root=UUID=xxx ro\n}\n",
			},
			postureRestricted, false,
		},
	}
	for _, c := range cases {
		got, protected := sourceEntryPosture(c.texts, cloneTitle)
		if got != c.want || protected != c.protected {
			t.Errorf("%s: got (%v, protected=%v), want (%v, protected=%v)", c.name, got, protected, c.want, c.protected)
		}
	}
}
