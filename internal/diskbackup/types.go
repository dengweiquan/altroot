package diskbackup

// Source is the discovered running system disk, in the same shape as
// cmd/altroot's diskSrc. Every field is discovered state (never
// clone-target state): the converter in cmd/altroot copies it 1:1
// into diskSrc, so a field added here must be added to the
// converter and its test, or clone behavior drifts.
type Source struct {
	Disk         string // /dev/sda
	DiskBytes    uint64 // source disk size in bytes
	Bios         bool   // running under legacy BIOS (no /sys/firmware/efi)
	EspDev       string // /dev/sda1 (UEFI only)
	EspMiB       uint64 // (UEFI only)
	EspUUID      string // (UEFI only)
	BiosBootPart string // /dev/sda1 BIOS boot partition, "" if none (BIOS only)
	Mbr          bool   // source disk uses a DOS/MBR table (legacy BIOS only)
	BootDev      string // /dev/sda2
	BootMiB      uint64
	BootUUID     string
	BootFSType   string // source /boot filesystem type (ext4, xfs, ...)
	VG           string // debian-vg
	VGUUID       string // source VG UUID, raw (dashless) form
	LVs          []LV

	// Non-LVM (plain partition) layout — discoverSourceParts fills
	// these; the LVM path leaves them zero. In this layout VG is ""
	// and LVs holds one unit per cloned partition (name "p<N>",
	// LVPath = source partition device).
	Parts        bool     // / is a plain partition, not an LV
	BootInRoot   bool     // /boot lives inside the root filesystem (no BootDev)
	SkippedParts []string // unmounted partitions that were not cloned (for the report)
	SwapfilePath string   // active swapfile inside a cloned unit ("" if none)
	SwapfileSize uint64   // its size in bytes
}

// LV is one source logical volume (or, in the partition layout, one
// source partition) in the same shape as cmd/altroot's lvClone,
// minus the clone-target state: NewUUID/NewLVUUID are "" until the
// clone creates them, so discovery never sets them and this type
// does not carry them. TgtSize IS carried: discovery fills it with
// the used*1.2 placeholder and clone planning overwrites it.
type LV struct {
	Name      string // root
	LVPath    string // /dev/debian-vg/root
	FSType    string // ext4, xfs, swap
	Mount     string // / ("" if not mounted)
	Used      uint64 // bytes of filesystem usage (0 for swap)
	SrcSize   uint64 // source LV size in bytes
	TgtSize   string // e.g. "3G"
	OldUUID   string // source filesystem UUID ("" if unknown)
	OldLVUUID string // source LV UUID, raw (dashless) form ("" if unknown)
}

// isSwap reports whether the unit is a swap unit (no payload).
func (lv LV) isSwap() bool { return lv.FSType == "swap" }
