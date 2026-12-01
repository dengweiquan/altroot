package main

// gpt.go: native GUID Partition Table parsing (no external tools).
//
// Source-disk discovery needs each partition's TYPE GUID (ESP vs BIOS
// boot vs LVM). That datum lives only in the GPT itself; the tools that
// surface it cannot be relied on across distro generations — lsblk for
// example only gained the PATH output column in util-linux 2.33, so the
// old lsblk-based scan broke on CentOS 7 (util-linux 2.23.2). Parsing
// the table directly is ~100 lines, deterministic, and version-proof.
// Alternate sector size (4096) is handled by trying 512 first.

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"os"
	"strconv"
	"strings"
	"time"
)

// gptPartSpec describes one partition for writeGPT. SizeBytes 0 means
// "extend to the last usable LBA" (the LVM PV partition).
type gptPartSpec struct {
	TypeGUID  string
	Name      string
	SizeBytes uint64
}

const (
	linuxFsGUID  = "0fc63daf-8483-4772-8e79-3d69d8477de4" // sgdisk 8300
	linuxLVMGUID = "e6d6d379-f507-44c2-a23c-238f2a3df928" // sgdisk 8e00
)

// parseGUID converts canonical GUID text to the on-disk mixed-endian
// 16-byte form (inverse of formatGUID).
func parseGUID(s string) ([]byte, error) {
	var d1 uint32
	var d2, d3 uint16
	var b [8]byte
	if _, err := fmt.Sscanf(s, "%08x-%04x-%04x-%02x%02x-%02x%02x%02x%02x%02x%02x",
		&d1, &d2, &d3, &b[0], &b[1], &b[2], &b[3], &b[4], &b[5], &b[6], &b[7]); err != nil {
		return nil, fmt.Errorf("GUID 格式不对 %q: %w", s, err)
	}
	out := make([]byte, 16)
	binary.LittleEndian.PutUint32(out[0:4], d1)
	binary.LittleEndian.PutUint16(out[4:6], d2)
	binary.LittleEndian.PutUint16(out[6:8], d3)
	copy(out[8:], b[:])
	return out, nil
}

func randomGUID() []byte {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand failure is essentially impossible; fall back to
		// time-based bytes rather than clones sharing a unique GUID.
		binary.LittleEndian.PutUint64(b[0:8], uint64(time.Now().UnixNano()))
		binary.LittleEndian.PutUint64(b[8:16], uint64(time.Now().UnixNano())^0x9e3779b97f4a7c15)
	}
	return b
}

// logicalSectorSize reads the disk's logical sector size from sysfs,
// defaulting to 512.
func logicalSectorSize(disk string) uint64 {
	base := disk[strings.LastIndex(disk, "/")+1:]
	data, err := os.ReadFile("/sys/class/block/" + base + "/queue/logical_block_size")
	if err == nil {
		if n, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64); err == nil && (n == 512 || n == 4096) {
			return n
		}
	}
	return 512
}

// writeGPT writes a complete GPT (primary + backup) with the given
// partitions to disk.
func writeGPT(disk string, sectorSz, diskBytes uint64, specs []gptPartSpec) error {
	const numEntries = 128
	const entrySize = 128
	if sectorSz != 512 && sectorSz != 4096 {
		return fmt.Errorf("不支持的扇区大小 %d", sectorSz)
	}
	totalSectors := diskBytes / sectorSz
	entriesBytes := uint64(numEntries * entrySize)
	entriesSectors := entriesBytes / sectorSz
	firstUsable := 2 + entriesSectors               // LBA after primary entries
	lastUsable := totalSectors - entriesSectors - 2 // last LBA before backup entries
	align := uint64(1<<20) / sectorSz               // 1MiB alignment, like sgdisk
	alignUp := func(lba uint64) uint64 {
		if lba%align == 0 {
			return lba
		}
		return (lba/align + 1) * align
	}

	entries := make([]byte, entriesBytes)
	next := alignUp(firstUsable)
	for i, spec := range specs {
		typeGUID, err := parseGUID(spec.TypeGUID)
		if err != nil {
			return err
		}
		start := next
		var end uint64
		if spec.SizeBytes == 0 {
			end = lastUsable
		} else {
			end = start + spec.SizeBytes/sectorSz - 1
			next = alignUp(end + 1)
		}
		if end > lastUsable || start < firstUsable {
			return fmt.Errorf("分区 %d (%s) 超出磁盘范围", i+1, spec.Name)
		}
		e := entries[i*entrySize:]
		copy(e[0:16], typeGUID)
		copy(e[16:32], randomGUID())
		binary.LittleEndian.PutUint64(e[32:40], start)
		binary.LittleEndian.PutUint64(e[40:48], end)
		// UTF-16LE name (ASCII subset is all altroot uses).
		for j, r := range spec.Name {
			if j >= 36 {
				break
			}
			binary.LittleEndian.PutUint16(e[56+j*2:], uint16(r))
		}
	}
	entriesCRC := crc32.ChecksumIEEE(entries)
	diskGUID := randomGUID()

	header := func(myLBA, altLBA, partEntryLBA uint64) []byte {
		h := make([]byte, sectorSz)
		copy(h[0:8], "EFI PART")
		binary.LittleEndian.PutUint32(h[8:12], 0x00010000) // revision 1.0
		binary.LittleEndian.PutUint32(h[12:16], 92)        // header size
		binary.LittleEndian.PutUint64(h[24:32], myLBA)
		binary.LittleEndian.PutUint64(h[32:40], altLBA)
		binary.LittleEndian.PutUint64(h[40:48], firstUsable)
		binary.LittleEndian.PutUint64(h[48:56], lastUsable)
		copy(h[56:72], diskGUID)
		binary.LittleEndian.PutUint64(h[72:80], partEntryLBA)
		binary.LittleEndian.PutUint32(h[80:84], numEntries)
		binary.LittleEndian.PutUint32(h[84:88], entrySize)
		binary.LittleEndian.PutUint32(h[88:92], entriesCRC)
		crc := crc32.ChecksumIEEE(h[:92])
		binary.LittleEndian.PutUint32(h[16:20], crc)
		return h
	}

	f, err := os.OpenFile(disk, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	// LBA0: protective MBR (zeroed, so no stale boot code survives).
	mbr := make([]byte, sectorSz)
	mbr[446+4] = 0xee
	binary.LittleEndian.PutUint32(mbr[446+8:], 1)
	cov := totalSectors - 1
	if cov > 0xffffffff {
		cov = 0xffffffff
	}
	binary.LittleEndian.PutUint32(mbr[446+12:], uint32(cov))
	mbr[510], mbr[511] = 0x55, 0xaa
	if _, err := f.WriteAt(mbr, 0); err != nil {
		return err
	}
	if _, err := f.WriteAt(header(1, totalSectors-1, 2), int64(sectorSz)); err != nil {
		return err
	}
	if _, err := f.WriteAt(entries, int64(2*sectorSz)); err != nil {
		return err
	}
	backupEntriesLBA := totalSectors - 1 - entriesSectors
	if _, err := f.WriteAt(entries, int64(backupEntriesLBA*sectorSz)); err != nil {
		return err
	}
	if _, err := f.WriteAt(header(totalSectors-1, 1, backupEntriesLBA), int64((totalSectors-1)*sectorSz)); err != nil {
		return err
	}
	return f.Sync()
}
