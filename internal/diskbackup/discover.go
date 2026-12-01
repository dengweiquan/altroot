package diskbackup

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/dengweiquan/altroot/internal/run"
)

// DiskOf maps /dev/sda3 or /dev/mapper/x -> /dev/sda. It returns an
// error (instead of dying, as the cmd/altroot original did) because
// the library must stay usable from a long-running daemon.
func DiskOf(dev string) (string, error) {
	// Device-mapper devices: resolve to the underlying PV via LVM first.
	if out, err := run.Out("lvs", "--noheadings", "-o", "devices", dev); err == nil {
		if f := strings.Fields(out); len(f) > 0 {
			pv := f[0]
			if i := strings.Index(pv, "("); i >= 0 {
				pv = pv[:i]
			}
			if pv != "" {
				dev = pv
			}
		}
	}
	pk, err := run.Out("lsblk", "-rno", "PKNAME", dev)
	if err != nil {
		return "", fmt.Errorf(run.Tr("无法确定 %s 所属磁盘: %v"), dev, err)
	}
	f := strings.Fields(pk)
	if len(f) == 0 {
		// Already a disk.
		if t, _ := run.Out("lsblk", "-rno", "TYPE", dev); len(strings.Fields(t)) > 0 && strings.Fields(t)[0] == "disk" {
			return dev, nil
		}
		return "", fmt.Errorf(run.Tr("无法确定 %s 所属磁盘"), dev)
	}
	return "/dev/" + f[0], nil
}

func mib(bytes uint64) uint64 { return (bytes + (1 << 20) - 1) >> 20 }

// ParseLVBytes parses lvs --units b output like "561055268864B".
func ParseLVBytes(s string) uint64 {
	s = strings.TrimSuffix(strings.TrimSpace(s), "B")
	n, _ := strconv.ParseUint(s, 10, 64)
	return n
}

// PartDevPath builds the device path of partition n on a disk:
// /dev/sda -> /dev/sda1, /dev/nvme0n1 -> /dev/nvme0n1p1,
// /dev/mmcblk0 -> /dev/mmcblk0p1.
func PartDevPath(disk string, n int) string {
	base := disk[strings.LastIndex(disk, "/")+1:]
	if len(base) > 0 && base[len(base)-1] >= '0' && base[len(base)-1] <= '9' {
		return fmt.Sprintf("%sp%d", disk, n)
	}
	return fmt.Sprintf("%s%d", disk, n)
}

// discoverSource inspects the running system disk layout.
// bootMode is the user's --boot-mode (auto|uefi|bios): the top
// layer of the source boot-mode decision (see decideSrcBios).
func discoverSource(bootMode string) (Source, error) {
	var s Source
	rootSrc, err := run.Out("findmnt", "-no", "SOURCE", "/")
	if err != nil {
		return Source{}, fmt.Errorf(run.Tr("无法确定 / 的设备: %v"), err)
	}
	d, err := DiskOf(strings.Fields(rootSrc)[0])
	if err != nil {
		return Source{}, err
	}
	s.Disk = d
	if sz, err := run.Out("blockdev", "--getsize64", s.Disk); err == nil {
		s.DiskBytes, _ = strconv.ParseUint(strings.Fields(sz)[0], 10, 64)
	}

	// Boot mode is decided in layers (decideSrcBios): --boot-mode,
	// then the source disk's own layout, then the running firmware.
	// The layout outranks the firmware view because a system loaded
	// via direct kernel boot (KVM -kernel) has no /sys/firmware/efi
	// yet still boots from an ESP, and a CSM boot shows the
	// opposite. ESP present -> UEFI; BIOS boot partition -> legacy
	// BIOS; neither (a data-style GPT with no boot partition at all)
	// falls through to the flag and the firmware instead of dying.
	//
	// The GPT is parsed natively (ReadGPT) rather than via lsblk/sgdisk
	// so discovery does not depend on the distro's util-linux/gptfdisk
	// versions (lsblk gained the PATH column only in util-linux 2.33,
	// breaking the lsblk-based scan on e.g. CentOS 7).
	parts, err := ReadGPT(s.Disk)
	if err != nil {
		// Not GPT — a DOS/MBR table is the other valid source layout:
		// always legacy BIOS (MBR has no ESP concept). BIOS-era installs
		// such as CentOS 7 default to MBR partitioning.
		if _, merr := readMBR(s.Disk); merr == nil {
			s.Mbr = true
			run.Info("源盘 %s 使用 MBR 分区表（传统 BIOS）", s.Disk)
		} else {
			return Source{}, fmt.Errorf(run.Tr("读取源盘 %s 的分区表失败: 既不是 GPT 也不是 MBR"), s.Disk)
		}
	}
	for _, p := range parts { // empty when the source is MBR
		switch {
		case strings.EqualFold(p.TypeGUID, EspTypeGUID):
			s.EspDev = PartDevPath(s.Disk, p.Num)
			s.EspMiB = mib(p.SizeBytes())
		case strings.EqualFold(p.TypeGUID, BiosBootTypeGUID):
			s.BiosBootPart = PartDevPath(s.Disk, p.Num)
		}
	}
	bios, decided := decideSrcBios(bootMode, bootEvidence{
		hasESP: s.EspDev != "", hasEF02: s.BiosBootPart != "", mbr: s.Mbr,
		runtime: firmwareRuntime(),
	})
	if !decided {
		return Source{}, fmt.Errorf(run.Tr("无法判断源盘 %s 的启动方式：盘上没有 ESP、BIOS boot 分区或 MBR，--boot-mode 未指定，且当前固件类型未知；请用 --boot-mode=uefi|bios 明确指定"), s.Disk)
	}
	s.Bios = bios
	switch {
	case s.EspDev != "":
		s.EspUUID, _ = run.Out("blkid", "-s", "UUID", "-o", "value", s.EspDev)
	case s.BiosBootPart != "":
		run.Info("BIOS 模式，源盘 BIOS boot 分区: %s", s.BiosBootPart)
	case s.Mbr:
		// MBR source: no ESP/EF02 anywhere, BIOS mode by definition.
	default:
		// The disk carries no boot-mode evidence of its own: the
		// decision came from --boot-mode or the running firmware.
		if s.Bios {
			run.Info("源盘 %s 无 ESP/BIOS boot 分区，按 --boot-mode 或当前固件判断为 BIOS 模式", s.Disk)
		} else {
			run.Info("源盘 %s 无 ESP/BIOS boot 分区，按 --boot-mode 或当前固件判断为 UEFI 模式", s.Disk)
		}
	}

	// /boot must be a separate partition.
	bootSrc, err := run.Out("findmnt", "-no", "SOURCE", "/boot")
	if err != nil {
		return Source{}, fmt.Errorf(run.Tr("需要独立的 /boot 分区（当前没有）"))
	}
	s.BootDev = strings.Fields(bootSrc)[0]
	bootDisk, err := DiskOf(s.BootDev)
	if err != nil {
		return Source{}, err
	}
	if bootDisk != s.Disk {
		return Source{}, fmt.Errorf(run.Tr("/boot 不在系统盘 %s 上"), s.Disk)
	}
	sz, _ := run.Out("blockdev", "--getsize64", s.BootDev)
	n, _ := strconv.ParseUint(strings.Fields(sz)[0], 10, 64)
	s.BootMiB = mib(n)
	s.BootUUID, _ = run.Out("blkid", "-s", "UUID", "-o", "value", s.BootDev)
	if t, _ := run.Out("blkid", "-s", "TYPE", "-o", "value", s.BootDev); t != "" {
		s.BootFSType = strings.TrimSpace(t)
	}

	// VG of /.
	lvPath, err := run.Out("lvs", "--noheadings", "-o", "lv_path", strings.Fields(rootSrc)[0])
	if err != nil {
		return Source{}, fmt.Errorf(run.Tr("无法确定 / 对应的 LV: %v"), err)
	}
	vg, err := run.Out("lvs", "--noheadings", "-o", "vg_name", strings.Fields(lvPath)[0])
	if err != nil {
		return Source{}, fmt.Errorf(run.Tr("无法确定 VG: %v"), err)
	}
	s.VG = strings.Fields(vg)[0]
	s.VGUUID = RawUUID(VgUUIDOf(s.VG))

	// All LVs in the VG; clone the mounted ones + swap ("system LVs").
	lvNames, err := run.Out("lvs", "--noheadings", "-o", "lv_name", s.VG)
	if err != nil {
		return Source{}, fmt.Errorf(run.Tr("列 LV 失败: %v"), err)
	}
	for _, ln := range strings.Fields(lvNames) {
		lp := "/dev/" + s.VG + "/" + ln
		fstype, _ := run.Out("blkid", "-s", "TYPE", "-o", "value", lp)
		lc := LV{Name: ln, LVPath: lp, FSType: strings.Fields(fstype)[0]}
		// Record the source filesystem UUID: the clone gets a fresh UUID
		// after mkfs, and any UUID= references in the clone's fstab must
		// be remapped (Debian's default fstab uses UUID= for / and swap).
		if u, err := run.Out("blkid", "-s", "UUID", "-o", "value", lp); err == nil {
			lc.OldUUID = u
		}
		// The LV's own LVM UUID, for fstabs (Curtin's) that name
		// LVs by /dev/disk/by-id/dm-uuid-LVM-<VG UUID><LV UUID>.
		lc.OldLVUUID = RawUUID(LvUUIDOf(lp))
		if lc.FSType == "swap" {
			szStr, _ := run.Out("lvs", "--noheadings", "--units", "b", "-o", "lv_size", lp)
			lc.SrcSize = ParseLVBytes(strings.Fields(szStr)[0])
			lc.TgtSize = fmt.Sprintf("%dB", lc.SrcSize) // keep swap size
			s.LVs = append(s.LVs, lc)
			continue
		}
		mnt, err := run.Out("findmnt", "-rno", "TARGET", "-S", lp)
		if err != nil || strings.TrimSpace(mnt) == "" {
			continue // not mounted: not a system LV, skip
		}
		lc.Mount = strings.Fields(mnt)[0]
		// Record source LV size (for proportional target sizing)
		szStr, _ := run.Out("lvs", "--noheadings", "--units", "b", "-o", "lv_size", lp)
		lc.SrcSize = ParseLVBytes(strings.Fields(szStr)[0])
		usedStr, err := run.Out("df", "-B1", "--output=used", lc.Mount)
		if err != nil {
			return Source{}, fmt.Errorf(run.Tr("df %s 失败: %v"), lc.Mount, err)
		}
		lines := strings.Split(strings.TrimSpace(usedStr), "\n")
		used, _ := strconv.ParseUint(strings.TrimSpace(lines[len(lines)-1]), 10, 64)
		lc.Used = used
		// tgtSize is calculated later in cmdDiskClone (proportional to disk size).
		// Placeholder: used*1.2 as fallback.
		tgt := used * 12 / 10
		if tgt < 1<<30 {
			tgt = 1 << 30
		}
		tgtGiB := (tgt + (1 << 30) - 1) >> 30
		lc.TgtSize = fmt.Sprintf("%dG", tgtGiB)
		if lc.FSType != "ext4" && lc.FSType != "xfs" {
			return Source{}, fmt.Errorf(run.Tr("不支持的文件系统 %s（LV %s），仅支持 ext4/xfs/swap"), lc.FSType, ln)
		}
		s.LVs = append(s.LVs, lc)
	}
	if len(s.LVs) == 0 {
		return Source{}, fmt.Errorf(run.Tr("没找到可克隆的系统 LV"))
	}
	return s, nil
}

// bootEvidence carries the boot-mode evidence decideSrcBios
// weighs, strongest layer first.
type bootEvidence struct {
	hasESP  bool // source disk has an EFI system partition
	hasEF02 bool // source disk has a BIOS boot partition
	mbr     bool // source disk uses a DOS/MBR table (BIOS by definition)
	runtime int  // running firmware: 1 = UEFI, 0 = legacy BIOS, -1 = unknown
}

// decideSrcBios decides whether the source system boots via legacy
// BIOS, in layers: an explicit --boot-mode wins; then the source
// disk's own layout (ESP -> UEFI, BIOS boot partition or MBR ->
// BIOS); then the running firmware. ok is false when no layer
// decides, in which case the caller refuses with the reasons.
func decideSrcBios(bootMode string, ev bootEvidence) (bios, ok bool) {
	switch bootMode {
	case "bios":
		return true, true
	case "uefi":
		return false, true
	}
	switch {
	case ev.hasESP:
		return false, true
	case ev.hasEF02, ev.mbr:
		return true, true
	}
	switch ev.runtime {
	case 1:
		return false, true
	case 0:
		return true, true
	}
	return false, false
}

// firmwareRuntime reports how the running system was booted:
// 1 = UEFI (/sys/firmware/efi exists only on an EFI boot),
// 0 = legacy BIOS, -1 = the probe itself failed.
func firmwareRuntime() int {
	if _, err := os.Stat("/sys/firmware/efi"); err == nil {
		return 1
	} else if os.IsNotExist(err) {
		return 0
	}
	return -1
}

const EspTypeGUID = "c12a7328-f81f-11d2-ba4b-00a0c93ec93b"

// BiosBootTypeGUID is the GPT partition type GUID of the BIOS boot
// partition (EF02) holding GRUB's core.img on legacy BIOS systems.
const BiosBootTypeGUID = "21686148-6449-6e6f-744e-656564454649"

// RootOnLVM reports whether / currently sits on an LVM logical
// volume. Probe failures answer true so the LVM path produces its
// usual discovery errors.
func RootOnLVM() bool {
	rootSrc, err := run.Out("findmnt", "-no", "SOURCE", "/")
	if err != nil || len(strings.Fields(rootSrc)) == 0 {
		return true
	}
	_, err = run.Out("lvs", "--noheadings", "-o", "lv_path", strings.Fields(rootSrc)[0])
	return err == nil
}

// classifyPartition decides a partition's role from its GPT type
// GUID ("" on MBR sources), its filesystem type and its mountpoint.
func classifyPartition(typeGUID, fstype, mount string) partRole {
	switch {
	case strings.EqualFold(typeGUID, EspTypeGUID):
		return roleESP
	case strings.EqualFold(typeGUID, BiosBootTypeGUID):
		return roleBIOSBoot
	case mount == "/boot/efi" || mount == "/efi":
		// A vfat partition mounted as the ESP without the ESP type
		// GUID (hand-rolled layouts) is still boot infrastructure.
		return roleESP
	case fstype == "swap":
		return roleSwap
	case mount == "/boot":
		return roleBoot
	case mount != "":
		return roleData
	default:
		return roleSkip
	}
}

// srcPart is one source-disk partition in the common form shared
// by GPT and MBR enumeration.
type srcPart struct {
	num      int
	size     uint64
	typeGUID string // GPT only; "" for MBR
}

// discoverSourceParts inspects a running system whose / is a plain
// partition and returns the clone source description (parts=true,
// lvs = one unit per cloned partition). bootMode is the user's
// --boot-mode (auto|uefi|bios), the top layer of the source
// boot-mode decision (see decideSrcBios).
func discoverSourceParts(bootMode string) (Source, error) {
	var s Source
	s.Parts = true
	rootSrc, err := run.Out("findmnt", "-no", "SOURCE", "/")
	if err != nil {
		return Source{}, fmt.Errorf(run.Tr("无法确定 / 的设备: %v"), err)
	}
	rootDev := strings.Fields(rootSrc)[0]
	if t, err := run.Out("lsblk", "-rno", "TYPE", rootDev); err != nil || len(strings.Fields(t)) == 0 || strings.Fields(t)[0] != "part" {
		typ := ""
		if err == nil && len(strings.Fields(t)) > 0 {
			typ = strings.Fields(t)[0]
		}
		return Source{}, fmt.Errorf(run.Tr("/ 位于 %s（类型 %s）：非 LVM 整盘克隆只支持普通分区上的根文件系统（加密/软 RAID 根请先解密/拆解）"), rootDev, typ)
	}
	d, err := DiskOf(rootDev)
	if err != nil {
		return Source{}, err
	}
	s.Disk = d
	if sz, err := run.Out("blockdev", "--getsize64", s.Disk); err == nil {
		s.DiskBytes, _ = strconv.ParseUint(strings.Fields(sz)[0], 10, 64)
	}

	// Partition table + boot mode, same layered rules as the LVM
	// path (decideSrcBios):
	// ESP present -> UEFI, otherwise legacy BIOS.
	var parts []srcPart
	gptParts, gerr := ReadGPT(s.Disk)
	if gerr != nil {
		if mparts, merr := readMBR(s.Disk); merr == nil {
			s.Mbr = true
			run.Info("源盘 %s 使用 MBR 分区表（传统 BIOS）", s.Disk)
			for _, p := range mparts {
				parts = append(parts, srcPart{num: p.Num, size: uint64(p.Sectors) * 512})
			}
		} else {
			return Source{}, fmt.Errorf(run.Tr("读取源盘 %s 的分区表失败: 既不是 GPT 也不是 MBR"), s.Disk)
		}
	} else {
		for _, p := range gptParts {
			parts = append(parts, srcPart{num: p.Num, size: p.SizeBytes(), typeGUID: p.TypeGUID})
			switch {
			case strings.EqualFold(p.TypeGUID, EspTypeGUID):
				s.EspDev = PartDevPath(s.Disk, p.Num)
				s.EspMiB = mib(p.SizeBytes())
			case strings.EqualFold(p.TypeGUID, BiosBootTypeGUID):
				s.BiosBootPart = PartDevPath(s.Disk, p.Num)
			}
		}
	}
	bios, decided := decideSrcBios(bootMode, bootEvidence{
		hasESP: s.EspDev != "", hasEF02: s.BiosBootPart != "", mbr: s.Mbr,
		runtime: firmwareRuntime(),
	})
	if !decided {
		return Source{}, fmt.Errorf(run.Tr("无法判断源盘 %s 的启动方式：盘上没有 ESP、BIOS boot 分区或 MBR，--boot-mode 未指定，且当前固件类型未知；请用 --boot-mode=uefi|bios 明确指定"), s.Disk)
	}
	s.Bios = bios
	switch {
	case s.EspDev != "":
		s.EspUUID, _ = run.Out("blkid", "-s", "UUID", "-o", "value", s.EspDev)
	case s.BiosBootPart != "":
		run.Info("BIOS 模式，源盘 BIOS boot 分区: %s", s.BiosBootPart)
	case s.Mbr:
	default:
		// No boot-mode evidence on the disk itself: the decision
		// came from --boot-mode or the running firmware.
		if s.Bios {
			run.Info("源盘 %s 无 ESP/BIOS boot 分区，按 --boot-mode 或当前固件判断为 BIOS 模式", s.Disk)
		} else {
			run.Info("源盘 %s 无 ESP/BIOS boot 分区，按 --boot-mode 或当前固件判断为 UEFI 模式", s.Disk)
		}
	}
	// An ESP mounted from another disk cannot be cloned from here.
	if s.EspDev != "" {
		if efiSrc, err := run.Out("findmnt", "-no", "SOURCE", "/boot/efi"); err == nil &&
			len(strings.Fields(efiSrc)) > 0 && strings.Fields(efiSrc)[0] != s.EspDev {
			return Source{}, fmt.Errorf(run.Tr("/boot/efi 不在系统盘 %s 上"), s.Disk)
		}
	}
	// A /boot living on another disk is out of scope, like the LVM path.
	if bootSrc, err := run.Out("findmnt", "-no", "SOURCE", "/boot"); err == nil && len(strings.Fields(bootSrc)) > 0 {
		bootDisk, derr := DiskOf(strings.Fields(bootSrc)[0])
		if derr != nil {
			return Source{}, derr
		}
		if bootDisk != s.Disk {
			return Source{}, fmt.Errorf(run.Tr("/boot 不在系统盘 %s 上"), s.Disk)
		}
	}

	for _, p := range parts {
		dev := PartDevPath(s.Disk, p.num)
		fstype, _ := run.Out("blkid", "-s", "TYPE", "-o", "value", dev)
		fstype = strings.TrimSpace(fstype)
		mount := ""
		if mnt, err := run.Out("findmnt", "-rno", "TARGET", "-S", dev); err == nil {
			if f := strings.Fields(mnt); len(f) > 0 {
				mount = f[0]
			}
		}
		switch classifyPartition(p.typeGUID, fstype, mount) {
		case roleESP:
			if s.EspDev == "" { // defensive: ESP found by mount, not by type GUID
				s.EspDev, s.EspMiB = dev, mib(p.size)
				s.Bios = false
				s.EspUUID, _ = run.Out("blkid", "-s", "UUID", "-o", "value", dev)
			}
		case roleBIOSBoot:
			// GPT EF02 on an MBR-less enumeration: already recorded.
		case roleBoot:
			s.BootDev = dev
			s.BootMiB = mib(p.size)
			s.BootUUID, _ = run.Out("blkid", "-s", "UUID", "-o", "value", dev)
			s.BootFSType = fstype
		case roleSwap:
			lc := LV{Name: fmt.Sprintf("p%d", p.num), LVPath: dev, FSType: "swap", SrcSize: p.size}
			if u, err := run.Out("blkid", "-s", "UUID", "-o", "value", dev); err == nil {
				lc.OldUUID = u
			}
			lc.TgtSize = fmt.Sprintf("%dB", lc.SrcSize)
			s.LVs = append(s.LVs, lc)
		case roleData:
			if fstype != "ext4" && fstype != "xfs" {
				return Source{}, fmt.Errorf(run.Tr("不支持的文件系统 %s（分区 %s），仅支持 ext4/xfs/swap"), fstype, dev)
			}
			lc := LV{Name: fmt.Sprintf("p%d", p.num), LVPath: dev, FSType: fstype, Mount: mount, SrcSize: p.size}
			if u, err := run.Out("blkid", "-s", "UUID", "-o", "value", dev); err == nil {
				lc.OldUUID = u
			}
			usedStr, err := run.Out("df", "-B1", "--output=used", mount)
			if err != nil {
				return Source{}, fmt.Errorf(run.Tr("df %s 失败: %v"), mount, err)
			}
			lines := strings.Split(strings.TrimSpace(usedStr), "\n")
			lc.Used, _ = strconv.ParseUint(strings.TrimSpace(lines[len(lines)-1]), 10, 64)
			tgt := lc.Used * 12 / 10
			if tgt < 1<<30 {
				tgt = 1 << 30
			}
			lc.TgtSize = fmt.Sprintf("%dG", (tgt+(1<<30)-1)>>30)
			s.LVs = append(s.LVs, lc)
		default: // roleSkip
			note := ""
			if fstype != "" {
				note = ", " + fstype
			}
			s.SkippedParts = append(s.SkippedParts, fmt.Sprintf("%s (partition %d%s)", dev, p.num, note))
		}
	}

	var root *LV
	for i := range s.LVs {
		if s.LVs[i].Mount == "/" {
			root = &s.LVs[i]
		}
	}
	if root == nil {
		return Source{}, fmt.Errorf(run.Tr("没找到 / 对应的分区"))
	}
	if s.BootDev == "" {
		// /boot is a directory of the root filesystem: the ESP
		// stub and grub.cfg search for the root filesystem's UUID.
		s.BootInRoot = true
		s.BootUUID = root.OldUUID
		s.BootFSType = root.FSType
	}
	// An active swapfile must not be copied as live data: the clone
	// gets a fresh, empty one of the same size (see the copy step).
	if files := activeSwapfiles(); len(files) > 0 {
		for _, f := range files {
			for i := range s.LVs {
				if _, ok := SwapfileRel(s.LVs[i].Mount, f.path); ok {
					s.SwapfilePath, s.SwapfileSize = f.path, f.size
					break
				}
			}
			if s.SwapfilePath != "" {
				break
			}
		}
		if len(files) > 1 {
			run.Warn("检测到 %d 个在用 swapfile，仅 %s 会在 clone 内重建，其余按普通文件拷贝", len(files), s.SwapfilePath)
		}
	}
	return s, nil
}

// activeSwapfiles lists the file-type entries of /proc/swaps.
func activeSwapfiles() []swapfileInfo {
	data, err := os.ReadFile("/proc/swaps")
	if err != nil {
		return nil
	}
	var out []swapfileInfo
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 || f[1] != "file" {
			continue
		}
		kib, _ := strconv.ParseUint(f[2], 10, 64)
		out = append(out, swapfileInfo{path: f[0], size: kib * 1024})
	}
	return out
}

// SwapfileRel returns the swapfile's path relative to the mount of
// the unit that contains it ("/swapfile" form, as an rsync anchored
// pattern), or false when the file is not inside that mount.
func SwapfileRel(mount, path string) (string, bool) {
	if mount == "" {
		return "", false
	}
	if mount == "/" {
		if len(path) > 1 && strings.HasPrefix(path, "/") {
			return path, true
		}
		return "", false
	}
	if strings.HasPrefix(path, mount+"/") {
		return path[len(mount):], true
	}
	return "", false
}

// partNumber is the inverse of PartDevPath: the partition number
// of dev on disk ("/dev/sda" + "/dev/sda3" -> 3), or 0 when dev is
// not a partition of disk. Partition counts stay far below the
// scan bound on any real layout.
func partNumber(disk, dev string) int {
	if disk == "" || dev == "" {
		return 0
	}
	for n := 1; n < 256; n++ {
		if PartDevPath(disk, n) == dev {
			return n
		}
	}
	return 0
}

// LinuxSwapGUID is the GPT partition type GUID of a Linux swap
// partition (sgdisk 8200).
const LinuxSwapGUID = "0657fd6d-a4ab-43c4-84e5-0933c84b4f4f"

// Discover inspects the running system disk and returns its layout
// for backup (and, via the cmd/altroot converter, for clone).
// bootMode is the user's --boot-mode (auto|uefi|bios): the top layer
// of the source boot-mode decision (see decideSrcBios). Unlike the
// cmd/altroot originals, Discover returns errors instead of dying:
// a daemon caller must survive a discovery failure and report it.
func Discover(bootMode string) (Source, error) {
	if RootOnLVM() {
		return discoverSource(bootMode)
	}
	return discoverSourceParts(bootMode)
}

// partRole classifies one source partition for discovery.
type partRole int

const (
	roleSkip partRole = iota
	roleESP
	roleBIOSBoot
	roleBoot
	roleSwap
	roleData
)

// swapfileInfo is one active file-backed swap entry from /proc/swaps.
type swapfileInfo struct {
	path string
	size uint64 // bytes
}
