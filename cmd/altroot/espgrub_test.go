package main

import (
	"strings"
	"testing"
)

// Finalize's treatment of a signed chain's ESP grub.cfg: the
// EL7 shape (full config, literal menuentries with linuxefi
// lines naming the VG) must be regenerated — a UUID-only stub
// rewrite leaves its entries pointing at the source VG and the
// clone unbootable. Stubs keep the historic rewrite; anything
// unrecognized is left alone.
func TestEspFinalizeActionFor(t *testing.T) {
	// EL7 full config: mkconfig markers + menuentries whose
	// kernel lines carry the VG in rd.lvm.lv.
	el7 := "### BEGIN /etc/grub.d/00_header ###\n" +
		"set default=\"${saved_entry}\"\n" +
		"### BEGIN /etc/grub.d/10_linux ###\n" +
		"menuentry 'Oracle Linux Server 7.9' --class oraclelinux {\n" +
		"\tlinuxefi /vmlinuz-3.10.0-1160.el7.x86_64 root=/dev/mapper/ol_vmol7u-root ro rd.lvm.lv=ol_vmol7u/root\n" +
		"\tinitrdefi /initramfs-3.10.0-1160.el7.x86_64.img\n}\n"
	if got := espFinalizeActionFor(el7); got != espFinalizeRegenerate {
		t.Fatalf("EL7 full: got %v, want regenerate", got)
	}

	// RHEL 8 full config via blscfg: also regenerated (same
	// treatment syncEspGrub gives it on the snapshot path).
	el8 := "### BEGIN /etc/grub.d/10_linux ###\ninsmod blscfg\nblscfg\n"
	if got := espFinalizeActionFor(el8); got != espFinalizeRegenerate {
		t.Fatalf("EL8 full (blscfg): got %v, want regenerate", got)
	}

	// EL9/10 stub and Debian stub: historic UUID rewrite.
	elStub := "search --no-floppy --root-dev-only --fs-uuid --set=dev 40a8ace6-b556-4f5e-a63d-8c1e4e5f4bfb\n" +
		"set prefix=($dev)/grub2\nexport $prefix\nconfigfile $prefix/grub.cfg\n"
	if got := espFinalizeActionFor(elStub); got != espFinalizeStubRewrite {
		t.Fatalf("EL stub: got %v, want stub rewrite", got)
	}
	debStub := "search.fs_uuid dfb16e9e-9531-4947-886e-5a65b4b6a43d root hd0,gpt2 \n" +
		"set prefix=($root)'/grub'\nconfigfile $prefix/grub.cfg\n"
	if got := espFinalizeActionFor(debStub); got != espFinalizeStubRewrite {
		t.Fatalf("Debian stub: got %v, want stub rewrite", got)
	}

	// Unrecognized shapes: hands off.
	if got := espFinalizeActionFor("set timeout=5\n"); got != espFinalizeLeaveAlone {
		t.Fatalf("unknown: got %v, want leave alone", got)
	}
	if got := espFinalizeActionFor(""); got != espFinalizeLeaveAlone {
		t.Fatalf("empty: got %v, want leave alone", got)
	}
}

// The entry lands in a regenerated config exactly when the
// ALTROOT marker block (copied verbatim from 40_custom) is in it.
func TestEspCfgEntryPresent(t *testing.T) {
	withEntry := "### BEGIN /etc/grub.d/40_custom ###\n" +
		markerBegin + "\nmenuentry 'X (altroot)' {\n}\n" + markerEnd + "\n"
	if !espCfgEntryPresent(withEntry) {
		t.Fatal("marker block not detected")
	}
	without := "### BEGIN /etc/grub.d/40_custom ###\n# (empty)\n"
	if espCfgEntryPresent(without) {
		t.Fatal("phantom entry detected")
	}
	if !strings.Contains(withEntry, markerBegin) { // fixture sanity
		t.Fatal("fixture broken")
	}
}
