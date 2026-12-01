package diskbackup

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
)

// GPTPart is one entry of a GUID Partition Table.
type GPTPart struct {
	Num      int    // 1-based partition number
	TypeGUID string // canonical lowercase text form
	FirstLBA uint64
	LastLBA  uint64
	SectorSz uint64 // logical sector size in bytes (512 or 4096)
}

// SizeBytes is the partition size in bytes.
func (p GPTPart) SizeBytes() uint64 {
	if p.LastLBA < p.FirstLBA {
		return 0
	}
	return (p.LastLBA - p.FirstLBA + 1) * p.SectorSz
}

var zeroGUID = make([]byte, 16)

// FormatGUID renders a 16-byte on-disk GPT GUID (first three fields
// little-endian) in canonical text form.
func FormatGUID(b []byte) string {
	return fmt.Sprintf("%08x-%04x-%04x-%02x%02x-%02x%02x%02x%02x%02x%02x",
		binary.LittleEndian.Uint32(b[0:4]),
		binary.LittleEndian.Uint16(b[4:6]),
		binary.LittleEndian.Uint16(b[6:8]),
		b[8], b[9], b[10], b[11], b[12], b[13], b[14], b[15])
}

// ReadGPT parses the partition table of the block device or image file
// at path and returns its non-empty entries.
func ReadGPT(path string) ([]GPTPart, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	for _, ssz := range []uint64{512, 4096} {
		if parts, err := parseGPT(f, ssz); err == nil {
			return parts, nil
		}
	}
	return nil, fmt.Errorf("%s 上没有有效的 GPT 分区表", path)
}

func parseGPT(f *os.File, ssz uint64) ([]GPTPart, error) {
	hdr := make([]byte, ssz)
	if _, err := f.ReadAt(hdr, int64(ssz)); err != nil { // header at LBA1
		return nil, err
	}
	if string(hdr[0:8]) != "EFI PART" {
		return nil, fmt.Errorf("无 GPT 签名")
	}
	entryLBA := binary.LittleEndian.Uint64(hdr[72:80])
	numEntries := binary.LittleEndian.Uint32(hdr[80:84])
	entrySize := binary.LittleEndian.Uint32(hdr[84:88])
	if entryLBA < 2 || numEntries == 0 || numEntries > 1024 || entrySize < 128 || entrySize > 4096 {
		return nil, fmt.Errorf("GPT 表头参数异常")
	}
	buf := make([]byte, int64(numEntries)*int64(entrySize))
	if _, err := f.ReadAt(buf, int64(entryLBA)*int64(ssz)); err != nil {
		return nil, err
	}
	var parts []GPTPart
	for i := 0; i < int(numEntries); i++ {
		e := buf[i*int(entrySize):]
		if bytes.Equal(e[0:16], zeroGUID) {
			continue
		}
		parts = append(parts, GPTPart{
			Num:      i + 1,
			TypeGUID: FormatGUID(e[0:16]),
			FirstLBA: binary.LittleEndian.Uint64(e[32:40]),
			LastLBA:  binary.LittleEndian.Uint64(e[40:48]),
			SectorSz: ssz,
		})
	}
	if len(parts) == 0 {
		return nil, fmt.Errorf("GPT 无分区条目")
	}
	return parts, nil
}

// ---------- writing ----------
//
// writeGPT creates a fresh GPT on a disk, replacing sgdisk for the one
// job altroot used it for (target partitioning). Dropping that call
// removes the gdisk package from altroot's requirements entirely —
// it is absent from stock EL7 installs and from minimal images.
//
// The layout mirrors sgdisk's output: protective MBR, header at LBA1,
// 128 entries, partitions aligned to 1MiB, backup entries+header at
// the end of the disk.
