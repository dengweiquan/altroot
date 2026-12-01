package diskbackup

// mbr.go: legacy DOS/MBR partition table parsing.
//
// GPT is altroot's primary source layout, but a large fleet of
// BIOS-era installs (e.g. CentOS 7 defaults) still partition with MBR.
// Such a source has no ESP and no BIOS boot partition — the absence of
// both used to make discovery die with "cannot decide boot mode". An
// MBR source is simply a legacy BIOS source; the clone target is still
// GPT (with an EF02 BIOS boot partition), which SeaBIOS boots fine.
//
// Only table recognition lives here: discovery needs nothing else from
// the MBR, because mount points and LVs are found via findmnt/LVM.

import (
	"encoding/binary"
	"fmt"
	"os"
)

// mbrPart is one primary entry of a DOS/MBR partition table.
type mbrPart struct {
	Num      int  // 1-based partition number
	Bootable bool // 0x80 active flag
	Type     byte // 0x83 Linux, 0x8e Linux LVM, 0x82 swap, ...
	FirstLBA uint32
	Sectors  uint32
}

// readMBR parses the primary partition table of the device or image
// file at path. It refuses protective MBRs (type 0xEE — a GPT disk
// whose header failed to parse is not an MBR source).
func readMBR(path string) ([]mbrPart, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sec := make([]byte, 512)
	if _, err := f.ReadAt(sec, 0); err != nil {
		return nil, err
	}
	if sec[510] != 0x55 || sec[511] != 0xaa {
		return nil, fmt.Errorf("无 MBR 引导签名")
	}
	var parts []mbrPart
	for i := 0; i < 4; i++ {
		e := sec[446+i*16:]
		typ := e[4]
		if typ == 0xee {
			return nil, fmt.Errorf("保护 MBR（GPT 磁盘），不是 MBR 源盘")
		}
		sectors := binary.LittleEndian.Uint32(e[12:16])
		if typ == 0 || sectors == 0 {
			continue
		}
		parts = append(parts, mbrPart{
			Num:      i + 1,
			Bootable: e[0] == 0x80,
			Type:     typ,
			FirstLBA: binary.LittleEndian.Uint32(e[8:12]),
			Sectors:  sectors,
		})
	}
	if len(parts) == 0 {
		return nil, fmt.Errorf("MBR 无分区条目")
	}
	return parts, nil
}
