package main

// Unit tests for writeGPT (native GPT creation).

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dengweiquan/altroot/internal/diskbackup"
)

func TestWriteGPTRoundTrip(t *testing.T) {
	path := os.Getenv("ALTROOT_TEST_IMG")
	if path == "" {
		path = filepath.Join(t.TempDir(), "disk.img")
	}
	const size = 2 << 30 // 2 GiB
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	f.Close()
	specs := []gptPartSpec{
		{TypeGUID: diskbackup.EspTypeGUID, Name: "EFI System", SizeBytes: 512 << 20},
		{TypeGUID: linuxFsGUID, Name: "boot", SizeBytes: 256 << 20},
		{TypeGUID: linuxLVMGUID, Name: "lvm", SizeBytes: 0},
	}
	if err := writeGPT(path, 512, size, specs); err != nil {
		t.Fatal(err)
	}
	parts, err := diskbackup.ReadGPT(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != 3 {
		t.Fatalf("want 3 partitions, got %d", len(parts))
	}
	if parts[0].TypeGUID != diskbackup.EspTypeGUID || parts[0].FirstLBA != 2048 {
		t.Errorf("ESP: %+v", parts[0])
	}
	if got := parts[0].SizeBytes(); got != 512<<20 {
		t.Errorf("ESP size = %d, want %d", got, 512<<20)
	}
	if parts[1].TypeGUID != linuxFsGUID || parts[1].FirstLBA != 2048+512*2048 {
		t.Errorf("boot: %+v", parts[1])
	}
	if got := parts[1].SizeBytes(); got != 256<<20 {
		t.Errorf("boot size = %d, want %d", got, 256<<20)
	}
	if parts[2].TypeGUID != linuxLVMGUID {
		t.Errorf("lvm type = %s", parts[2].TypeGUID)
	}
	// Last partition must end at the last usable LBA (total-34 at 512B).
	wantLast := uint64(size/512 - 34)
	if parts[2].LastLBA != wantLast {
		t.Errorf("lvm LastLBA = %d, want %d", parts[2].LastLBA, wantLast)
	}
}

func TestWriteGPTTooSmall(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tiny.img")
	f, _ := os.Create(path)
	f.Truncate(32 << 20)
	f.Close()
	specs := []gptPartSpec{
		{TypeGUID: diskbackup.EspTypeGUID, Name: "EFI System", SizeBytes: 512 << 20},
	}
	if err := writeGPT(path, 512, 32<<20, specs); err == nil {
		t.Error("writeGPT should refuse a disk too small for its partitions")
	}
}

func TestParseGUIDRoundTrip(t *testing.T) {
	for _, g := range []string{diskbackup.EspTypeGUID, diskbackup.BiosBootTypeGUID, linuxFsGUID, linuxLVMGUID} {
		b, err := parseGUID(g)
		if err != nil {
			t.Fatalf("%s: %v", g, err)
		}
		if got := diskbackup.FormatGUID(b); got != g {
			t.Errorf("round trip: %s -> %s", g, got)
		}
	}
}
