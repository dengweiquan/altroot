package distro

import "testing"

func TestDetectFrom(t *testing.T) {
	cases := []struct {
		name string
		data string
		want Family
	}{
		{"debian", "ID=debian\n", Debian},
		{"ubuntu", "ID=ubuntu\nID_LIKE=debian\n", Debian},
		{"oracle", "ID=ol\nID_LIKE=\"rhel centos fedora\"\n", RHEL},
		{"rocky", "ID=rocky\nID_LIKE=\"rhel centos fedora\"\n", RHEL},
		{"rhel", "ID=rhel\nID_LIKE=\"fedora\"\n", RHEL},
		{"fedora", "ID=fedora\n", RHEL},
		{"sles", "ID=sles\nID_LIKE=\"suse\"\n", SUSE},
		{"tumbleweed", "ID=opensuse-tumbleweed\nID_LIKE=\"opensuse suse\"\n", SUSE},
		{"arch", "ID=arch\n", Arch},
		{"unknown", "ID=gentoo\n", Unknown},
	}
	for _, c := range cases {
		if got := DetectFrom(c.data); got.Family != c.want {
			t.Errorf("%s: want %s, got %s", c.name, c.want, got.Family)
		}
	}
}

// The two real-world ESP grub.cfg shapes: EL9/10-style stub and
// the RHEL 8 full generated config. Classification decides
// whether snapshot create/remove also regenerate the ESP file
// (and, since the D-5 fix, whether GrubCfgPath resolves to it),
// so both directions are pinned down.
func TestClassifyEspGrubCfg(t *testing.T) {
	// EL stub (same shape espStubRewrite preserves).
	stub := "search --no-floppy --root-dev-only --fs-uuid --set=dev 40a8ace6-b556-4f5e-a63d-8c1e4e5f4bfb\n" +
		"set prefix=($dev)/grub2\nexport $prefix\nconfigfile $prefix/grub.cfg\n"
	if got := ClassifyEspGrubCfg(stub); got != EspGrubStub {
		t.Fatalf("EL stub: got %v, want stub", got)
	}

	// Debian stub.
	debStub := "search.fs_uuid dfb16e9e-9531-4947-886e-5a65b4b6a43d root hd0,gpt2 \n" +
		"set prefix=($root)'/grub'\nconfigfile $prefix/grub.cfg\n"
	if got := ClassifyEspGrubCfg(debStub); got != EspGrubStub {
		t.Fatalf("Debian stub: got %v, want stub", got)
	}

	// RHEL 8 full config: mkconfig output whose entries arrive
	// via blscfg; no literal menuentry needed.
	full := "### BEGIN /etc/grub.d/00_header ###\n" +
		"set default=\"${saved_entry}\"\n" +
		"### BEGIN /etc/grub.d/10_linux ###\n" +
		"insmod blscfg\nblscfg\n"
	if got := ClassifyEspGrubCfg(full); got != EspGrubFull {
		t.Fatalf("RHEL8 full (blscfg): got %v, want full", got)
	}

	// Full config identified by literal menuentries alone
	// (UOS UEFI: the ESP file carries real menuentry blocks).
	fullMenu := "menuentry 'UOS Server 20 (4.19.90-2403.3.0.0270.84.uel20.x86_64)' --class uos {\n}\n"
	if got := ClassifyEspGrubCfg(fullMenu); got != EspGrubFull {
		t.Fatalf("full (menuentry): got %v, want full", got)
	}

	// A full config that happens to contain a configfile line
	// (e.g. from 40_custom) still classifies as full.
	mixed := full + "configfile /somewhere/else.cfg\n"
	if got := ClassifyEspGrubCfg(mixed); got != EspGrubFull {
		t.Fatalf("full+configfile: got %v, want full", got)
	}

	// Neither shape: hands off.
	if got := ClassifyEspGrubCfg("set timeout=5\n"); got != EspGrubUnknown {
		t.Fatalf("unknown: got %v, want unknown", got)
	}
	if got := ClassifyEspGrubCfg(""); got != EspGrubUnknown {
		t.Fatalf("empty: got %v, want unknown", got)
	}
}

// resolveGrubCfgPath's priority: an existing /boot config always
// wins; the full-config ESP copy wins over the family fallback;
// the fallback only fires when no generated config exists.
// The D-5 row is the UOS UEFI layout: neither /boot file exists,
// the ESP file is full, family is Debian — the old fallback
// returned /boot/grub/grub.cfg (whose directory does not exist).
func TestResolveGrubCfgPath(t *testing.T) {
	const esp = "/boot/efi/EFI/uos/grub.cfg"
	cases := []struct {
		name                string
		bootGrub, bootGrub2 bool
		espFull             string
		family              Family
		want                string
	}{
		{"boot grub wins over grub2", true, true, esp, Debian, "/boot/grub/grub.cfg"},
		{"boot grub alone", true, false, esp, Debian, "/boot/grub/grub.cfg"},
		{"boot grub2 alone", false, true, esp, RHEL, "/boot/grub2/grub.cfg"},
		{"D-5 UOS: no boot cfg, full ESP, Debian family", false, false, esp, Debian, esp},
		{"no boot cfg, full ESP, RHEL family", false, false, esp, RHEL, esp},
		{"no boot cfg, no ESP, RHEL family", false, false, "", RHEL, "/boot/grub2/grub.cfg"},
		{"no boot cfg, no ESP, SUSE family", false, false, "", SUSE, "/boot/grub2/grub.cfg"},
		{"no boot cfg, no ESP, Debian family", false, false, "", Debian, "/boot/grub/grub.cfg"},
		{"no boot cfg, no ESP, unknown family", false, false, "", Unknown, "/boot/grub/grub.cfg"},
	}
	for _, c := range cases {
		if got := resolveGrubCfgPath(c.bootGrub, c.bootGrub2, c.espFull, c.family); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

func TestIsEspGrubCfg(t *testing.T) {
	for _, p := range []string{
		"/boot/efi/EFI/uos/grub.cfg",
		"/boot/efi/EFI/redhat/grub.cfg",
		"/efi/EFI/debian/grub.cfg",
	} {
		if !IsEspGrubCfg(p) {
			t.Errorf("%s: want ESP", p)
		}
	}
	for _, p := range []string{
		"/boot/grub/grub.cfg",
		"/boot/grub2/grub.cfg",
		"/boot/efi/EFI",
		"EFI/uos/grub.cfg",
	} {
		if IsEspGrubCfg(p) {
			t.Errorf("%s: want non-ESP", p)
		}
	}
}
