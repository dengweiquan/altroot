package diskbackup

// Unit tests for the MBR parser (mbr.go).

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func buildMBRImage(t *testing.T, entries map[int]struct {
	bootable bool
	typ      byte
	first    uint32
	sectors  uint32
}) string {
	t.Helper()
	sec := make([]byte, 512)
	for idx, e := range entries {
		off := 446 + idx*16
		if e.bootable {
			sec[off] = 0x80
		}
		sec[off+4] = e.typ
		binary.LittleEndian.PutUint32(sec[off+8:], e.first)
		binary.LittleEndian.PutUint32(sec[off+12:], e.sectors)
	}
	sec[510], sec[511] = 0x55, 0xaa
	path := filepath.Join(t.TempDir(), "mbr.img")
	if err := os.WriteFile(path, sec, 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadMBRCentos7Layout(t *testing.T) {
	// CentOS 7 BIOS install: sda1 = /boot (0x83, active), sda2 = LVM (0x8e).
	img := buildMBRImage(t, map[int]struct {
		bootable bool
		typ      byte
		first    uint32
		sectors  uint32
	}{
		0: {true, 0x83, 2048, 2097152},
		1: {false, 0x8e, 2099200, 39845888},
	})
	parts, err := readMBR(img)
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != 2 {
		t.Fatalf("want 2 partitions, got %d", len(parts))
	}
	if parts[0].Num != 1 || parts[0].Type != 0x83 || !parts[0].Bootable {
		t.Errorf("part 1: %+v", parts[0])
	}
	if parts[1].Num != 2 || parts[1].Type != 0x8e || parts[1].FirstLBA != 2099200 {
		t.Errorf("part 2: %+v", parts[1])
	}
}

func TestReadMBRRejectsProtective(t *testing.T) {
	img := buildMBRImage(t, map[int]struct {
		bootable bool
		typ      byte
		first    uint32
		sectors  uint32
	}{
		0: {false, 0xee, 1, 41943039},
	})
	if _, err := readMBR(img); err == nil {
		t.Error("protective MBR (GPT disk) must be refused")
	}
}

func TestReadMBRRejectsNoSignature(t *testing.T) {
	path := filepath.Join(t.TempDir(), "blank.img")
	os.WriteFile(path, make([]byte, 512), 0644)
	if _, err := readMBR(path); err == nil {
		t.Error("blank sector must be refused")
	}
}
