package main

import "testing"

// The distro stub shapes (EL and Debian) must survive the rewrite
// with only the /boot UUID (and any disk hint) changed: the signed
// grub parses its own distro's format.
func TestEspStubRewrite(t *testing.T) {
	const oldUUID = "dfb16e9e-9531-4947-886e-5a65b4b6a43d"
	const newUUID = "40a8ace6-b556-4f5e-a63d-8c1e4e5f4bfb"

	el := "search --no-floppy --root-dev-only --fs-uuid --set=dev " + oldUUID + "\n" +
		"set prefix=($dev)/grub2\nexport $prefix\nconfigfile $prefix/grub.cfg\n"
	wantEL := "search --no-floppy --root-dev-only --fs-uuid --set=dev " + newUUID + "\n" +
		"set prefix=($dev)/grub2\nexport $prefix\nconfigfile $prefix/grub.cfg\n"
	if got := espStubRewrite(el, oldUUID, newUUID); got != wantEL {
		t.Fatalf("EL stub:\n got %q\nwant %q", got, wantEL)
	}

	deb := "search.fs_uuid " + oldUUID + " root hd0,gpt2 \n" +
		"set prefix=($root)'/grub'\nconfigfile $prefix/grub.cfg\n"
	wantDeb := "search.fs_uuid " + newUUID + " root\n" +
		"set prefix=($root)'/grub'\nconfigfile $prefix/grub.cfg\n"
	if got := espStubRewrite(deb, oldUUID, newUUID); got != wantDeb {
		t.Fatalf("Debian stub:\n got %q\nwant %q", got, wantDeb)
	}

	// Unknown source UUID: swap the UUID on the search line.
	if got := espStubRewrite(el, "", newUUID); got != wantEL {
		t.Fatalf("unknown-oldUUID:\n got %q\nwant %q", got, wantEL)
	}

	// No UUID anywhere: unchanged.
	plain := "set prefix=($root)/grub\nconfigfile $prefix/grub.cfg\n"
	if got := espStubRewrite(plain, oldUUID, newUUID); got != plain {
		t.Fatalf("no-UUID stub changed: %q", got)
	}
}
