package main

import (
	"os"
	"strings"

	"github.com/dengweiquan/altroot/internal/run"
)

// fstab guard: the clone/restore only carries the system VG, so a
// source fstab entry pointing at any other local device (a data
// VG's LV, an extra disk, a source-VG LV that was not mounted and
// therefore not copied) names a device that will not exist when
// the clone boots standalone. systemd then waits out the device
// timeout and drops to emergency mode — hit in the field on
// 172.16.1.57, where a stale /backup entry stalled the clone's
// first boot until it was commented out by hand. The guard lists
// such entries and offers to comment them out of the clone's
// fstab (the original line is kept, prefixed with #).

type fstabKeep struct {
	devices   map[string]bool // exact device specs that exist in the clone
	uuids     map[string]bool // lowercase fs UUIDs present in the clone
	partuuids map[string]bool // lowercase PARTUUIDs of the clone's partitions
	lvUUIDs   map[string]bool // raw (dashless, case-sensitive) LVM UUIDs of the clone's LVs
	vgUUID    string          // raw UUID of the clone's VG ("" if unknown)
}

// Curtin (Ubuntu's installer) writes fstab entries that name LVs
// through /dev/disk/by-id/ links instead of /dev/<vg>/<lv> paths:
//
//	dm-uuid-LVM-<VG UUID><LV UUID>   (UUIDs raw/dashless)
//	dm-name-<dm-escaped VG>-<dm-escaped LV>
//
// Both embed SOURCE-side identity: the source LV/VG UUIDs do not
// exist on the clone, and the dm-name form embeds the source VG
// name. rewriteFstab re-points them through dmRemap; the guard
// recognises the rewritten (target-side) forms via fstabKeep.
const (
	dmUUIDPrefix = "/dev/disk/by-id/dm-uuid-LVM-"
	dmNamePrefix = "/dev/disk/by-id/dm-name-"
)

// dmRemap re-points by-id dm references at the clone's LVs.
// lvUUID pairs source and target LV UUIDs (raw form). When a
// pair is missing (a backup manifest written before LV UUIDs
// were recorded, or a failed query), a dm-uuid entry whose
// mountpoint is one of the cloned LVs falls back to that LV's
// plain /dev/<newVG>/<lv> path — the mountpoint can only mean
// the LV the source system had there — and a swap entry falls
// back to the single cloned swap LV when there is exactly one.
type dmRemap struct {
	srcVGName string
	newVGName string
	srcVGUUID string // raw, "" if unknown
	newVGUUID string // raw, "" if unknown
	lvUUID    map[string]string
	byMount   map[string]string
	swapSpec  string
}

// remapSpec rewrites one fstab device field. mount and fstype
// are the line's own fields (fstype still the source's — the
// swap fallback keys on it before rewriteFstab fixes types up).
func (dm *dmRemap) remapSpec(dev, mount, fstype string) string {
	if dm == nil {
		return dev
	}
	if body, ok := strings.CutPrefix(dev, dmUUIDPrefix); ok {
		if nb, hit := dm.remapUUIDBody(body); hit {
			return dmUUIDPrefix + nb
		}
		if spec, ok := dm.byMount[mount]; ok {
			return spec
		}
		if fstype == "swap" && dm.swapSpec != "" {
			return dm.swapSpec
		}
		return dev
	}
	if name, ok := strings.CutPrefix(dev, dmNamePrefix); ok {
		oldP := dmEscape(dm.srcVGName) + "-"
		if strings.HasPrefix(name, oldP) {
			return dmNamePrefix + dmEscape(dm.newVGName) + "-" + name[len(oldP):]
		}
		return dev
	}
	return dev
}

// remapUUIDBody maps a dm-uuid body (the part after "LVM-") to
// the target-side body. Two shapes occur: the full
// <VG UUID><LV UUID> concatenation, and a bare LV UUID. The VG
// part is only rewritten when it is exactly the source VG's
// UUID; anything else is not ours to touch.
func (dm *dmRemap) remapUUIDBody(body string) (string, bool) {
	for oldLV, newLV := range dm.lvUUID {
		i := strings.LastIndex(body, oldLV)
		if i < 0 {
			continue
		}
		head, tail := body[:i], body[i+len(oldLV):]
		if tail != "" {
			continue
		}
		switch {
		case head == "":
			return newLV, true
		case head == dm.srcVGUUID && dm.newVGUUID != "":
			return dm.newVGUUID + newLV, true
		}
	}
	return body, false
}

// dmBodyKnown reports whether a dm-uuid body (after "LVM-")
// names one of the clone's LVs: the LV part must be a known
// target LV UUID and the VG part empty or the clone's VG UUID.
func dmBodyKnown(body string, keep fstabKeep) bool {
	for lv := range keep.lvUUIDs {
		i := strings.LastIndex(body, lv)
		if i < 0 {
			continue
		}
		if body[i+len(lv):] == "" && (body[:i] == "" || body[:i] == keep.vgUUID) {
			return true
		}
	}
	return false
}

// remapPartUUIDSpec rewrites a PARTUUID= or /dev/disk/by-partuuid/
// device spec through partUUIDMap (lowercase old PARTUUID -> new
// PARTUUID, read from the target disk's partition table). Specs
// whose PARTUUID is not in the map — partitions that were not
// cloned — pass through unchanged; the fstab guard judges them.
func remapPartUUIDSpec(dev string, partUUIDMap map[string]string) string {
	if v, ok := strings.CutPrefix(dev, "PARTUUID="); ok {
		if nv, hit := partUUIDMap[strings.ToLower(v)]; hit {
			return "PARTUUID=" + nv
		}
		return dev
	}
	if v, ok := strings.CutPrefix(dev, "/dev/disk/by-partuuid/"); ok {
		if nv, hit := partUUIDMap[strings.ToLower(v)]; hit {
			return "/dev/disk/by-partuuid/" + nv
		}
	}
	return dev
}

var pseudoFSTypes = map[string]bool{
	"proc": true, "sysfs": true, "tmpfs": true, "devpts": true,
	"devtmpfs": true, "cgroup": true, "cgroup2": true, "overlay": true,
	"mqueue": true, "debugfs": true, "securityfs": true, "pstore": true,
	"bpf": true, "tracefs": true, "fusectl": true, "configfs": true,
	"ramfs": true, "autofs": true, "binfmt_misc": true, "nsfs": true,
	"efivarfs": true, "nfs": true, "nfs4": true, "cifs": true,
	"smb3": true, "sshfs": true, "fuse.sshfs": true, "ceph": true,
	"glusterfs": true, "swap": true,
}

// scanFstabRisk classifies each fstab line. It returns the
// rewritten content (flagged lines commented) and the flagged
// original lines. labelOK resolves a LABEL= spec to "the labelled
// filesystem is part of the clone" (nil = never).
func scanFstabRisk(content string, keep fstabKeep, labelOK func(string) bool) (string, []string) {
	var flagged []string
	var out []string
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			out = append(out, line)
			continue
		}
		f := strings.Fields(line)
		if len(f) < 3 || fstabLineSafe(f, keep, labelOK) {
			out = append(out, line)
			continue
		}
		flagged = append(flagged, line)
		out = append(out, "# altroot: device not cloned, commented out: "+line)
	}
	return strings.Join(out, "\n"), flagged
}

func fstabLineSafe(f []string, keep fstabKeep, labelOK func(string) bool) bool {
	dev, mount, fstype := f[0], f[1], f[2]
	// Core mounts are always part of the clone.
	switch mount {
	case "/", "/boot", "/boot/efi", "/efi", "none", "swap":
		return true
	}
	if pseudoFSTypes[fstype] {
		return true
	}
	if len(f) > 3 {
		opts := f[3]
		// nofail/noauto/_netdev mounts never stall a boot.
		if strings.Contains(opts, "nofail") || strings.Contains(opts, "noauto") ||
			strings.Contains(opts, "_netdev") || strings.Contains(opts, "bind") {
			return true
		}
	}
	if strings.Contains(dev, ":/") { // NFS-style server:/path
		return true
	}
	if keep.devices[dev] {
		return true
	}
	if u, ok := strings.CutPrefix(dev, "UUID="); ok {
		return keep.uuids[strings.ToLower(u)]
	}
	if u, ok := strings.CutPrefix(dev, "/dev/disk/by-uuid/"); ok {
		return keep.uuids[strings.ToLower(u)]
	}
	if u, ok := strings.CutPrefix(dev, "PARTUUID="); ok {
		return keep.partuuids[strings.ToLower(u)]
	}
	if u, ok := strings.CutPrefix(dev, "/dev/disk/by-partuuid/"); ok {
		return keep.partuuids[strings.ToLower(u)]
	}
	if l, ok := strings.CutPrefix(dev, "LABEL="); ok {
		return labelOK != nil && labelOK(l)
	}
	if l, ok := strings.CutPrefix(dev, "/dev/disk/by-label/"); ok {
		return labelOK != nil && labelOK(l)
	}
	if body, ok := strings.CutPrefix(dev, dmUUIDPrefix); ok {
		return dmBodyKnown(body, keep)
	}
	if name, ok := strings.CutPrefix(dev, dmNamePrefix); ok {
		// The dm-name suffix IS the device-mapper name, which
		// the caller already lists in keep.devices.
		return keep.devices["/dev/mapper/"+name]
	}
	return false
}

// guardFstab applies scanFstabRisk to the clone's fstab on disk:
// it reports risky entries and, with the user's consent (or -y),
// writes the commented version back. keep names the devices and
// filesystem UUIDs that exist in the clone; the caller builds it
// for its layout (LVM: the new VG's devices; partitions: the new
// partition devices) and pre-fills the clone's UUIDs.
func guardFstab(fstabPath string, keep fstabKeep, uuidMap map[string]string) {
	data, err := os.ReadFile(fstabPath)
	if err != nil {
		return
	}
	labelOK := func(label string) bool {
		dev, err := run.Out("blkid", "-L", label)
		if err != nil || dev == "" {
			return false
		}
		u, _ := run.Out("blkid", "-s", "UUID", "-o", "value", dev)
		_, ok := uuidMap[strings.ToLower(strings.TrimSpace(u))]
		return ok
	}
	out, flagged := scanFstabRisk(string(data), keep, labelOK)
	if len(flagged) == 0 {
		return
	}
	run.Warn("clone 的 fstab 里有 %d 条挂载指向未克隆的设备，新系统启动时会卡住等待该设备:", len(flagged))
	for _, l := range flagged {
		run.Info("  " + l)
	}
	if !run.Confirm("ALTROOT_YES", "把这些条目在 clone 的 fstab 里注释掉？") {
		run.Warn("保留原样：从克隆盘单独启动前，请先手工处理这些 fstab 条目")
		return
	}
	if err := os.WriteFile(fstabPath, []byte(out), 0644); err != nil {
		run.Warn("写 fstab 失败: %v", err)
		return
	}
	run.Info("已在 clone 的 fstab 里注释 %d 条未克隆挂载（原行保留，去掉行首 # 即可恢复）", len(flagged))
}
