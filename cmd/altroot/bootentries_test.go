package main

// Unit tests for the RHEL-family boot-entry VG rewrite (bootentries.go).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFixRdLvmLv(t *testing.T) {
	cases := []struct {
		name       string
		args       string
		targetRoot lvRef
		targetLVs  map[string]bool
		origRoot   lvRef
		want       string
	}{
		{
			name:       "orig root and swap re-pointed at new VG",
			args:       "crashkernel=auto rd.lvm.lv=centos/root rd.lvm.lv=centos/swap rhgb quiet",
			targetRoot: lvRef{"centos-alt", "root"},
			targetLVs:  map[string]bool{"root": true, "swap": true},
			origRoot:   lvRef{"centos", "root"},
			want:       "crashkernel=auto rd.lvm.lv=centos-alt/root rd.lvm.lv=centos-alt/swap rhgb quiet",
		},
		{
			name:       "nonexistent LV dropped, other args untouched and in order",
			args:       "ro root=UUID=aaaa rd.lvm.lv=vg/data rd.lvm.lv=vg/root resume=UUID=bbbb quiet",
			targetRoot: lvRef{"vg2", "root"},
			targetLVs:  map[string]bool{"root": true, "swap": true},
			origRoot:   lvRef{"vg", "root"},
			want:       "ro root=UUID=aaaa rd.lvm.lv=vg2/root resume=UUID=bbbb quiet",
		},
		{
			name:       "missing target root appended",
			args:       "rd.lvm.lv=vg/swap rhgb",
			targetRoot: lvRef{"vg", "root"},
			targetLVs:  map[string]bool{"root": true, "swap": true},
			origRoot:   lvRef{"vg", "oldroot"},
			want:       "rd.lvm.lv=vg/swap rhgb rd.lvm.lv=vg/root",
		},
		{
			name:       "no rd.lvm.lv returns the string byte-identical",
			args:       "ro  quiet   splash",
			targetRoot: lvRef{"vg", "root"},
			targetLVs:  map[string]bool{"root": true},
			origRoot:   lvRef{"vg", "root"},
			want:       "ro  quiet   splash",
		},
		{
			// The 172.16.1.57 incident shape: the system runs
			// from the snapshot LV, the original root LV is
			// gone, and the inherited set names it — dracut
			// activated nothing at all.
			name:       "deleted orig root still maps to the snapshot root",
			args:       "root=/dev/mapper/vgos-altroot--root ro crashkernel=auto rd.lvm.lv=vgos/root rd.lvm.lv=vgos/swap rhgb quiet",
			targetRoot: lvRef{"vgos", "altroot-root"},
			targetLVs:  map[string]bool{"altroot-root": true, "swap": true},
			origRoot:   lvRef{"vgos", "root"},
			want:       "root=/dev/mapper/vgos-altroot--root ro crashkernel=auto rd.lvm.lv=vgos/altroot-root rd.lvm.lv=vgos/swap rhgb quiet",
		},
		{
			name:       "same-disk snapshot: source set re-pointed at the snapshot LV",
			args:       "crashkernel=auto rd.lvm.lv=vg/root rd.lvm.lv=vg/swap rhgb quiet",
			targetRoot: lvRef{"vg", "altroot-root"},
			targetLVs:  map[string]bool{"root": true, "swap": true, "altroot-root": true},
			origRoot:   lvRef{"vg", "root"},
			want:       "crashkernel=auto rd.lvm.lv=vg/altroot-root rd.lvm.lv=vg/swap rhgb quiet",
		},
		{
			// The snapshot entry is formatted as "ro" + args
			// and the args arrive WITH their leading separator
			// (inheritedArgs). The rewrite must keep it: the
			// Fields/Join round-trip once dropped it and the
			// entry booted as "rocrashkernel=auto".
			name:       "leading separator survives the rewrite",
			args:       " crashkernel=auto rd.lvm.lv=vg/root rd.lvm.lv=vg/swap rhgb quiet",
			targetRoot: lvRef{"vg", "altroot-root"},
			targetLVs:  map[string]bool{"root": true, "swap": true, "altroot-root": true},
			origRoot:   lvRef{"vg", "root"},
			want:       " crashkernel=auto rd.lvm.lv=vg/altroot-root rd.lvm.lv=vg/swap rhgb quiet",
		},
		{
			name:       "already-correct set passes through",
			args:       "rd.lvm.lv=vg/root rd.lvm.lv=vg/swap",
			targetRoot: lvRef{"vg", "root"},
			targetLVs:  map[string]bool{"root": true, "swap": true},
			origRoot:   lvRef{"vg", "root"},
			want:       "rd.lvm.lv=vg/root rd.lvm.lv=vg/swap",
		},
		{
			name:       "malformed value dropped, root appended",
			args:       "rd.lvm.lv=garbage quiet",
			targetRoot: lvRef{"vg", "root"},
			targetLVs:  map[string]bool{"root": true},
			origRoot:   lvRef{},
			want:       "quiet rd.lvm.lv=vg/root",
		},
		{
			name:       "no orig root known: existence rule alone re-points",
			args:       "rd.lvm.lv=oldvg/root rd.lvm.lv=oldvg/swap",
			targetRoot: lvRef{"newvg", "root"},
			targetLVs:  map[string]bool{"root": true, "swap": true},
			origRoot:   lvRef{},
			want:       "rd.lvm.lv=newvg/root rd.lvm.lv=newvg/swap",
		},
		{
			name:       "empty args",
			args:       "",
			targetRoot: lvRef{"vg", "root"},
			targetLVs:  map[string]bool{"root": true},
			origRoot:   lvRef{"vg", "root"},
			want:       "",
		},
	}
	for _, c := range cases {
		if got := fixRdLvmLv(c.args, c.targetRoot, c.targetLVs, c.origRoot); got != c.want {
			t.Errorf("%s:\n got:  %s\n want: %s", c.name, got, c.want)
		}
	}
}

// The generated snapshot entry's kernel line is
// "root=UUID=<clone> ro" + snapshotRdArgs(...): the args string
// must keep the leading separator inheritedArgs put on it, or
// the first inherited token glues onto the "ro" — the exact
// "rocrashkernel=auto" line found in vm-ol7-uefi's ESP
// grub.cfg, where crashkernel was silently inert on every
// rewritten entry.
func TestSnapshotArgsKeepRoSeparated(t *testing.T) {
	got := fixRdLvmLv(" crashkernel=auto rd.lvm.lv=ol_vmol7u/root rd.lvm.lv=ol_vmol7u/swap rhgb quiet",
		lvRef{"ol_vmol7u", "altroot-root"},
		map[string]bool{"root": true, "swap": true, "altroot-root": true},
		lvRef{"ol_vmol7u", "root"})
	line := "root=UUID=clone-uuid ro" + got
	if !strings.Contains(line, "ro crashkernel=auto ") {
		t.Fatalf("kernel line glued: %q", line)
	}
	if strings.Contains(line, "rocrashkernel") {
		t.Fatalf("kernel line contains the glued token: %q", line)
	}
}

// The same-disk snapshot entry takes its rd.lvm.lv set from the
// inherited args via snapshotRdArgs -> fixRdLvmLv: the generated
// arguments must name the snapshot LV (covered directly above),
// and the file-level application must touch only argument
// carriers.
func TestFixRdLvmLvText(t *testing.T) {
	in := "# comment mentioning rd.lvm.lv=zz/top stays\n" +
		"GRUB_TIMEOUT=5\n" +
		"GRUB_CMDLINE_LINUX=\"crashkernel=auto rd.lvm.lv=ol/root rd.lvm.lv=ol/gone rhgb quiet\"\n" +
		"GRUB_CMDLINE_LINUX_DEFAULT='rd.lvm.lv=ol/swap'\n"
	out, changed := fixRdLvmLvText(in, lvRef{"ol-alt", "root"},
		map[string]bool{"root": true, "swap": true}, lvRef{"ol", "root"})
	if !changed {
		t.Fatal("expected change")
	}
	want := "# comment mentioning rd.lvm.lv=zz/top stays\n" +
		"GRUB_TIMEOUT=5\n" +
		"GRUB_CMDLINE_LINUX=\"crashkernel=auto rd.lvm.lv=ol-alt/root rhgb quiet\"\n" +
		"GRUB_CMDLINE_LINUX_DEFAULT='rd.lvm.lv=ol-alt/swap'\n"
	if out != want {
		t.Errorf("got:\n%s\nwant:\n%s", out, want)
	}
	// BLS options line: only that line is an argument carrier.
	in2 := "title Rocky Linux\noptions root=/dev/mapper/ol-root ro rd.lvm.lv=ol/root rd.lvm.lv=ol/gone crashkernel=auto\n"
	out2, changed2 := fixRdLvmLvText(in2, lvRef{"ol-alt", "root"},
		map[string]bool{"root": true, "swap": true}, lvRef{"ol", "root"})
	if !changed2 || !strings.Contains(out2, "rd.lvm.lv=ol-alt/root") ||
		strings.Contains(out2, "gone") || !strings.Contains(out2, "title Rocky Linux") {
		t.Errorf("BLS rewrite wrong: %q changed=%v", out2, changed2)
	}
	// No carriers -> unchanged.
	in3 := "GRUB_TIMEOUT=5\n"
	if out3, c3 := fixRdLvmLvText(in3, lvRef{"ol-alt", "root"}, map[string]bool{"root": true}, lvRef{"ol", "root"}); c3 || out3 != in3 {
		t.Errorf("noop text changed: %q %v", out3, c3)
	}
	// The set names swap only: the target root is appended to
	// GRUB_CMDLINE_LINUX (the merged command line is what
	// dracut sees), not duplicated anywhere else.
	in4 := "GRUB_CMDLINE_LINUX=\"rd.lvm.lv=ol/swap rhgb\"\n"
	out4, changed4 := fixRdLvmLvText(in4, lvRef{"ol-alt", "root"},
		map[string]bool{"root": true, "swap": true}, lvRef{"ol", "oldroot"})
	want4 := "GRUB_CMDLINE_LINUX=\"rd.lvm.lv=ol-alt/swap rhgb rd.lvm.lv=ol-alt/root\"\n"
	if !changed4 || out4 != want4 {
		t.Errorf("append-to-main wrong:\n got:  %s\n want: %s", out4, want4)
	}
}

func TestRewriteBootTextDefaultGrub(t *testing.T) {
	in := `GRUB_CMDLINE_LINUX="crashkernel=auto rd.lvm.lv=centos/root rd.lvm.lv=centos/swap rhgb quiet"`
	out, changed := rewriteBootText(in, "centos", "centos-alt", "root",
		map[string]bool{"root": true, "swap": true}, "", "")
	if !changed {
		t.Fatal("expected change")
	}
	want := `GRUB_CMDLINE_LINUX="crashkernel=auto rd.lvm.lv=centos-alt/root rd.lvm.lv=centos-alt/swap rhgb quiet"`
	if out != want {
		t.Errorf("got:  %s\nwant: %s", out, want)
	}
}

func TestRewriteBootTextBLS(t *testing.T) {
	in := "options root=/dev/mapper/ol-root ro rd.lvm.lv=ol/root rd.lvm.lv=ol/swap crashkernel=auto\n"
	out, changed := rewriteBootText(in, "ol", "ol-alt", "root",
		map[string]bool{"root": true, "swap": true}, "", "")
	if !changed {
		t.Fatal("expected change")
	}
	if !strings.Contains(out, "root=/dev/mapper/ol--alt-root") &&
		!strings.Contains(out, "root=/dev/mapper/ol-alt-root") {
		t.Errorf("root= not rewritten: %s", out)
	}
	if !strings.Contains(out, "rd.lvm.lv=ol-alt/root") || !strings.Contains(out, "rd.lvm.lv=ol-alt/swap") {
		t.Errorf("rd.lvm.lv not rewritten: %s", out)
	}
}

func TestRewriteVGRefsDashedVG(t *testing.T) {
	// VG name with a dash: LVM-grade names escape "-" to "--" in /dev/mapper.
	in := "options root=/dev/mapper/my--vg-root ro rd.lvm.lv=my-vg/root\n"
	out, changed := rewriteBootText(in, "my-vg", "my-vg-alt", "root",
		map[string]bool{"root": true}, "", "")
	if !changed {
		t.Fatal("expected change")
	}
	if !strings.Contains(out, "/dev/mapper/my--vg--alt-root") {
		t.Errorf("mapper name wrong: %s", out)
	}
	if !strings.Contains(out, "rd.lvm.lv=my-vg-alt/root") {
		t.Errorf("rd.lvm.lv wrong: %s", out)
	}
}

func TestRewriteVGRefsNoop(t *testing.T) {
	in := `GRUB_CMDLINE_LINUX="ro quiet splash"`
	out, changed := rewriteVGRefs(in, "debian-vg", "debian-vg-alt", "", "")
	if changed || out != in {
		t.Errorf("unexpected change: %v %q", changed, out)
	}
}

func TestFixBootEntryVGsFiles(t *testing.T) {
	root := t.TempDir()
	grubDir := filepath.Join(root, "etc", "default")
	blsDir := filepath.Join(root, "boot", "loader", "entries")
	os.MkdirAll(grubDir, 0755)
	os.MkdirAll(blsDir, 0755)
	os.WriteFile(filepath.Join(grubDir, "grub"), []byte(`GRUB_CMDLINE_LINUX="rd.lvm.lv=ol/root rd.lvm.lv=ol/data rhgb"`), 0644)
	entry := filepath.Join(blsDir, "abc.conf")
	os.WriteFile(entry, []byte("options root=/dev/mapper/ol-root ro rd.lvm.lv=ol/root\n"), 0644)
	other := filepath.Join(blsDir, "notes.txt")
	os.WriteFile(other, []byte("rd.lvm.lv=ol/root"), 0644)
	// The target VG will have root+swap only: the ol/data entry
	// names an LV that is not cloned and must be dropped, not
	// re-pointed (a blind VG swap would leave dracut waiting
	// for ol-alt/data forever).
	fixBootEntryVGs(root, "ol", "ol-alt", "root", map[string]bool{"root": true, "swap": true}, "", "")
	g, _ := os.ReadFile(filepath.Join(grubDir, "grub"))
	if !strings.Contains(string(g), "rd.lvm.lv=ol-alt/root") {
		t.Errorf("grub file not rewritten: %s", g)
	}
	if strings.Contains(string(g), "data") {
		t.Errorf("nonexistent LV survived the fixup: %s", g)
	}
	e, _ := os.ReadFile(entry)
	if !strings.Contains(string(e), "rd.lvm.lv=ol-alt/root") {
		t.Errorf("bls entry not rewritten: %s", e)
	}
	o, _ := os.ReadFile(other)
	if string(o) != "rd.lvm.lv=ol/root" {
		t.Errorf("non-.conf file should be untouched, got: %s", o)
	}
}

func TestFixBootEntryVGsMissingFiles(t *testing.T) {
	// Systems without /etc/default/grub or BLS entries must not fail.
	fixBootEntryVGs(t.TempDir(), "ol", "ol-alt", "root", map[string]bool{"root": true}, "", "")
}

// EL10 shape: resume= carries the source swap's bare UUID; it must
// follow the clone's new swap UUID or the initramfs waits forever
// for a resume device that does not exist on the clone disk.
func TestRewriteVGRefsResumeUUID(t *testing.T) {
	in := `options root=/dev/mapper/rlm_vm--rocky10-root ro resume=UUID=cfbfd4e1-d71e-45ff-865e-03b7eff48f74 rd.lvm.lv=rlm_vm-rocky10/root rd.lvm.lv=rlm_vm-rocky10/swap`
	lvs := map[string]bool{"root": true, "swap": true}
	out, changed := rewriteBootText(in, "rlm_vm-rocky10", "rlm_vm-rocky10-alt", "root", lvs,
		"cfbfd4e1-d71e-45ff-865e-03b7eff48f74", "bc4520b5-fd08-418f-9d0b-66d595e638e8")
	if !changed {
		t.Fatal("expected change")
	}
	if !strings.Contains(out, "resume=UUID=bc4520b5-fd08-418f-9d0b-66d595e638e8") {
		t.Errorf("resume UUID not remapped: %s", out)
	}
	if strings.Contains(out, "cfbfd4e1") {
		t.Errorf("stale swap UUID survived: %s", out)
	}
	if !strings.Contains(out, "rd.lvm.lv=rlm_vm-rocky10-alt/root") {
		t.Errorf("rd.lvm.lv not re-pointed: %s", out)
	}
	// Same VG name (restore default): VG refs are no-ops but the
	// resume UUID must still be remapped.
	out2, changed2 := rewriteBootText(in, "rlm_vm-rocky10", "rlm_vm-rocky10", "root", lvs,
		"cfbfd4e1-d71e-45ff-865e-03b7eff48f74", "bc4520b5-fd08-418f-9d0b-66d595e638e8")
	if !changed2 || !strings.Contains(out2, "resume=UUID=bc4520b5") {
		t.Errorf("same-VG resume remap failed: %v %s", changed2, out2)
	}
}
