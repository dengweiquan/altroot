package diskbackup

// Unit tests for the native GPT parser (gpt.go).

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// guidBytes encodes a canonical GUID text into the on-disk mixed-endian
// 16-byte form.
func guidBytes(t *testing.T, s string) []byte {
	t.Helper()
	var b [16]byte
	var d1 uint32
	var d2, d3 uint16
	var d4 [2]byte
	var d5 [6]byte
	if _, err := fmt.Sscanf(s, "%08x-%04x-%04x-%02x%02x-%02x%02x%02x%02x%02x%02x",
		&d1, &d2, &d3, &d4[0], &d4[1],
		&d5[0], &d5[1], &d5[2], &d5[3], &d5[4], &d5[5]); err != nil {
		t.Fatalf("bad guid %q: %v", s, err)
	}
	binary.LittleEndian.PutUint32(b[0:4], d1)
	binary.LittleEndian.PutUint16(b[4:6], d2)
	binary.LittleEndian.PutUint16(b[6:8], d3)
	b[8], b[9] = d4[0], d4[1]
	copy(b[10:], d5[:])
	return b[:]
}

// buildGPTImage writes a synthetic GPT disk image: one ESP, one BIOS
// boot partition, one Linux LVM partition.
func buildGPTImage(t *testing.T) string {
	t.Helper()
	const ssz = 512
	const entries = 128
	const entrySize = 128
	img := make([]byte, 100*1024*1024)
	// Header at LBA1.
	hdr := img[ssz : 2*ssz]
	copy(hdr[0:8], "EFI PART")
	binary.LittleEndian.PutUint32(hdr[12:16], 0x00010000) // revision
	binary.LittleEndian.PutUint32(hdr[16:20], 92)         // header size
	binary.LittleEndian.PutUint64(hdr[24:32], 1)          // my LBA
	binary.LittleEndian.PutUint64(hdr[72:80], 2)          // entry LBA
	binary.LittleEndian.PutUint32(hdr[80:84], entries)
	binary.LittleEndian.PutUint32(hdr[84:88], entrySize)
	put := func(idx int, guid string, first, last uint64) {
		e := img[2*ssz+idx*entrySize:]
		copy(e[0:16], guidBytes(t, guid))
		binary.LittleEndian.PutUint64(e[32:40], first)
		binary.LittleEndian.PutUint64(e[40:48], last)
	}
	put(0, EspTypeGUID, 2048, 2048+511*2048-1)      // ESP 511M
	put(1, BiosBootTypeGUID, 1050624, 1050624+2047) // EF02 1M
	put(2, "e6d6d379-f507-44c2-a23c-238f2a3df928", 1052672, 209715199)
	path := filepath.Join(t.TempDir(), "gpt.img")
	if err := os.WriteFile(path, img, 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadGPT(t *testing.T) {
	parts, err := ReadGPT(buildGPTImage(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != 3 {
		t.Fatalf("want 3 partitions, got %d", len(parts))
	}
	if parts[0].Num != 1 || parts[0].TypeGUID != EspTypeGUID {
		t.Errorf("part 1: %+v", parts[0])
	}
	if want := uint64(511 * 2048 * 512); parts[0].SizeBytes() != want {
		t.Errorf("ESP size = %d, want %d", parts[0].SizeBytes(), want)
	}
	if parts[1].Num != 2 || parts[1].TypeGUID != BiosBootTypeGUID {
		t.Errorf("part 2: %+v", parts[1])
	}
	if want := uint64(1 * 2048 * 512); parts[1].SizeBytes() != want {
		t.Errorf("biosboot size = %d, want %d", parts[1].SizeBytes(), want)
	}
	if parts[2].TypeGUID != "e6d6d379-f507-44c2-a23c-238f2a3df928" {
		t.Errorf("part 3 type = %s", parts[2].TypeGUID)
	}
}

func TestReadGPTRejectsGarbage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "garbage.img")
	os.WriteFile(path, make([]byte, 1<<20), 0644)
	if _, err := ReadGPT(path); err == nil {
		t.Error("readGPT accepted a file with no GPT header")
	}
}

func TestPartDevPath(t *testing.T) {
	if got := PartDevPath("/dev/sda", 2); got != "/dev/sda2" {
		t.Errorf("got %s", got)
	}
	if got := PartDevPath("/dev/nvme0n1", 3); got != "/dev/nvme0n1p3" {
		t.Errorf("got %s", got)
	}
	if got := PartDevPath("/dev/mmcblk0", 1); got != "/dev/mmcblk0p1" {
		t.Errorf("got %s", got)
	}
}
