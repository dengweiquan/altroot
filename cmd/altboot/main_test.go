package main

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// guidBytes renders a canonical GUID string into its on-disk GPT
// form (first three fields little-endian).
func guidBytes(t *testing.T, s string) []byte {
	t.Helper()
	raw, err := hex.DecodeString(strings.ReplaceAll(s, "-", ""))
	if err != nil || len(raw) != 16 {
		t.Fatalf("bad GUID %q", s)
	}
	out := make([]byte, 16)
	binary.LittleEndian.PutUint32(out[0:4], binary.BigEndian.Uint32(raw[0:4]))
	binary.LittleEndian.PutUint16(out[4:6], binary.BigEndian.Uint16(raw[4:6]))
	binary.LittleEndian.PutUint16(out[6:8], binary.BigEndian.Uint16(raw[6:8]))
	copy(out[8:], raw[8:])
	return out
}

func TestEspInGPT(t *testing.T) {
	const ssz = 512
	img := make([]byte, ssz*40)
	hdr := img[ssz:]
	copy(hdr[0:8], "EFI PART")
	binary.LittleEndian.PutUint64(hdr[72:80], 2)   // entries at LBA 2
	binary.LittleEndian.PutUint32(hdr[80:84], 128) // 128 entries
	binary.LittleEndian.PutUint32(hdr[84:88], 128) // 128 bytes each
	entries := img[ssz*2:]
	// Entry 1: a Linux filesystem partition.
	copy(entries[0:16], guidBytes(t, "0fc63daf-8483-4772-8e79-3d69d8477de4"))
	// Entry 2: the ESP.
	copy(entries[128:144], guidBytes(t, espGUID))

	if got := formatGPTGUID(guidBytes(t, espGUID)); got != espGUID {
		t.Fatalf("GUID round-trip = %q, want %q", got, espGUID)
	}
	n, err := espInGPT(bytes.NewReader(img), ssz)
	if err != nil {
		t.Fatalf("espInGPT: %v", err)
	}
	if n != "2" {
		t.Fatalf("espInGPT = %q, want 2", n)
	}
	// No GPT signature.
	if _, err := espInGPT(bytes.NewReader(make([]byte, ssz*4)), ssz); err == nil {
		t.Fatal("expected error for non-GPT image")
	}
	// GPT without an ESP (header only, zeroed entries).
	img2 := make([]byte, ssz*40)
	copy(img2[ssz:], hdr[:92])
	if _, err := espInGPT(bytes.NewReader(img2), ssz); err == nil {
		t.Fatal("expected error for GPT without ESP")
	}
}

func TestEspDevFor(t *testing.T) {
	cases := []struct{ disk, part, want string }{
		{"/dev/sda", "1", "/dev/sda1"},
		{"/dev/vda", "2", "/dev/vda2"},
		{"/dev/nvme0n1", "1", "/dev/nvme0n1p1"},
		{"/dev/mmcblk0", "2", "/dev/mmcblk0p2"},
	}
	for _, c := range cases {
		if got := espDevFor(c.disk, c.part); got != c.want {
			t.Errorf("espDevFor(%q, %q) = %q, want %q", c.disk, c.part, got, c.want)
		}
	}
}

func TestLoaderRelPath(t *testing.T) {
	cases := []struct{ in, want string }{
		{`\EFI\debian\grubx64.efi`, "EFI/debian/grubx64.efi"},
		{`EFI\BOOT\BOOTX64.EFI`, "EFI/BOOT/BOOTX64.EFI"},
		{``, ""},
		{`\`, ""},
	}
	for _, c := range cases {
		if got := loaderRelPath(c.in); got != c.want {
			t.Errorf("loaderRelPath(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestListEspLoadersOnMount(t *testing.T) {
	root := t.TempDir()
	mk := func(dir, file string) {
		d := filepath.Join(root, "EFI", dir)
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, file), []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	mk("altroot", "grubx64.efi")
	mk("BOOT", "BOOTX64.EFI")
	mk("BOOT", "notes.txt") // non-efi: skipped
	got := listEspLoadersOnMount(root)
	want := []string{`\EFI\BOOT\BOOTX64.EFI`, `\EFI\altroot\grubx64.efi`}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("listEspLoadersOnMount = %v, want %v", got, want)
	}
	if got := listEspLoadersOnMount(filepath.Join(root, "nonexistent")); got != nil {
		t.Fatalf("missing EFI dir = %v, want nil", got)
	}
}

// TestIsWriteMode pins the gate boundary: verbs that mutate boot
// state are gated, except selecting the boot target (primary/next):
// choosing which disk boots next creates no new data, and blocking
// it could strand a machine that needs rescue. The list/export
// verbs never are.
func TestIsWriteMode(t *testing.T) {
	for _, m := range []string{"alternate", "delete", "cleanup", "import"} {
		if !isWriteMode(m) {
			t.Errorf("isWriteMode(%q) = false, want true", m)
		}
	}
	for _, m := range []string{"primary", "next", "show", "export", ""} {
		if isWriteMode(m) {
			t.Errorf("isWriteMode(%q) = true, want false", m)
		}
	}
}
