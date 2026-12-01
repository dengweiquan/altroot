package main

import (
	"github.com/dengweiquan/altroot/internal/diskbackup"
)

// convert.go: diskbackup.Source -> diskSrc (and LV -> lvClone).
//
// The engine's Source mirrors diskSrc field for field, except the
// clone-target state (newUUID/newLVUUID), which discovery never
// sets: clone planning fills those after conversion, exactly as it
// did when discovery returned diskSrc directly. The converter must
// copy every field — a missed field silently changes clone
// behavior — so convert_test.go round-trips all of them.

func lvCloneFrom(lv diskbackup.LV) lvClone {
	return lvClone{
		name:      lv.Name,
		lvPath:    lv.LVPath,
		fstype:    lv.FSType,
		mount:     lv.Mount,
		used:      lv.Used,
		srcSize:   lv.SrcSize,
		tgtSize:   lv.TgtSize,
		oldUUID:   lv.OldUUID,
		oldLVUUID: lv.OldLVUUID,
	}
}

func diskSrcFrom(src diskbackup.Source) diskSrc {
	s := diskSrc{
		disk:         src.Disk,
		diskBytes:    src.DiskBytes,
		bios:         src.Bios,
		espDev:       src.EspDev,
		espMiB:       src.EspMiB,
		espUUID:      src.EspUUID,
		biosBootPart: src.BiosBootPart,
		mbr:          src.Mbr,
		bootDev:      src.BootDev,
		bootMiB:      src.BootMiB,
		bootUUID:     src.BootUUID,
		bootFSType:   src.BootFSType,
		vg:           src.VG,
		vgUUID:       src.VGUUID,
		parts:        src.Parts,
		bootInRoot:   src.BootInRoot,
		skippedParts: src.SkippedParts,
		swapfilePath: src.SwapfilePath,
		swapfileSize: src.SwapfileSize,
	}
	for _, lv := range src.LVs {
		s.lvs = append(s.lvs, lvCloneFrom(lv))
	}
	return s
}
