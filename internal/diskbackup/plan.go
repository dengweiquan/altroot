package diskbackup

import (
	"github.com/dengweiquan/altroot/internal/backup"
)

// Unit is one payload of a backup in the making: what to
// archive, from where, and how the manifest will refer to it.
type Unit struct {
	Payload, Dir, Kind, LV string
	Approx                 uint64 // uncompressed bytes, for display only
	Exclude                string // tar --exclude pattern ("" = none); the live swapfile
}

// PlanUnits turns a discovered source into the manifest's
// unit list and the payload items to archive from it. Swap units
// and unmounted units are recorded but carry no payload. /boot
// gets its own payload unless it lives inside the root filesystem
// (partition layout), where the root unit's archive contains it.
// The ESP payload is added by the caller (its mountpoint needs a
// runtime lookup). Pure function of src; shared by both layouts.
func PlanUnits(src Source) ([]Unit, []backup.LVInfo) {
	var items []Unit
	var infos []backup.LVInfo
	for _, lc := range src.LVs {
		swp := lc.FSType == "swap"
		infos = append(infos, backup.LVInfo{
			Name: lc.Name, FSType: lc.FSType, Mount: lc.Mount,
			SizeBytes: lc.SrcSize, UsedBytes: lc.Used, Swap: swp,
			UUID: lc.OldUUID, LVUUID: lc.OldLVUUID,
		})
		if swp || lc.Mount == "" {
			continue
		}
		it := Unit{
			Payload: "lv-" + lc.Name + ".tar.gz", Dir: lc.Mount,
			Kind: "lv", LV: lc.Name, Approx: lc.Used,
		}
		// A live swapfile inside this unit is not data: exclude it
		// from the archive; the manifest records it and restore
		// recreates it empty (same rule as the disk clone).
		if src.SwapfilePath != "" {
			if rel, ok := SwapfileRel(lc.Mount, src.SwapfilePath); ok {
				it.Exclude = "." + rel
			}
		}
		items = append(items, it)
	}
	if !src.BootInRoot {
		items = append(items, Unit{Payload: "boot.tar.gz", Dir: "/boot", Kind: "boot"})
	}
	return items, infos
}
