package main

// targetvg.go: classify the volume groups that touch the clone's
// target disk, so cmdDiskClone can (a) refuse disks that are only
// one leg of a multi-disk VG — wiping them would corrupt a VG whose
// other legs live elsewhere — and (b) remove VGs lying wholly on
// the target disk before wiping: an active-but-unmounted VG does
// not show up in checkTarget's mount scan, yet its open DM devices
// make wipefs fail with "Device or resource busy", and even
// deactivated its metadata blocks the later pvcreate.

import (
	"strings"

	"github.com/dengweiquan/altroot/internal/run"
)

// pvRec is one physical volume: its device, its VG, and the disk it
// belongs to ("" when that cannot be determined).
type pvRec struct {
	pv, vg, disk string
}

// classifyTargetVGs groups PV records by VG. A VG is "contained"
// when every PV sits on the target disk, "spanned" when at least one
// PV is on the target and at least one is elsewhere (or cannot be
// located — treated as elsewhere, the conservative direction). VGs
// with no PV on the target are not returned.
func classifyTargetVGs(recs []pvRec, target string) (contained, spanned []string) {
	onTarget := map[string]bool{}
	offTarget := map[string]bool{}
	order := []string{}
	seen := map[string]bool{}
	for _, r := range recs {
		if r.vg == "" {
			continue
		}
		if !seen[r.vg] {
			seen[r.vg] = true
			order = append(order, r.vg)
		}
		if r.disk == target {
			onTarget[r.vg] = true
		} else {
			offTarget[r.vg] = true
		}
	}
	for _, vg := range order {
		if !onTarget[vg] {
			continue
		}
		if offTarget[vg] {
			spanned = append(spanned, vg)
		} else {
			contained = append(contained, vg)
		}
	}
	return contained, spanned
}

// diskOfSoft resolves a PV device to its parent disk without dying:
// "" when it cannot be determined (DM stack too deep, loop device,
// lsblk failure). Callers treat "" as "not provably on the target".
func diskOfSoft(dev string) string {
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
		return ""
	}
	if f := strings.Fields(pk); len(f) > 0 {
		return "/dev/" + f[0]
	}
	if t, _ := run.Out("lsblk", "-rno", "TYPE", dev); len(strings.Fields(t)) > 0 && strings.Fields(t)[0] == "disk" {
		return dev
	}
	return ""
}

// scanTargetVGs reads the system's PV table and classifies the VGs
// touching the target disk. On any LVM read failure it returns empty
// results: the clone needs LVM anyway and will fail loudly later;
// the classification is a safety net, not a prerequisite.
func scanTargetVGs(target string) (contained, spanned []string) {
	out, err := run.Out("pvs", "--noheadings", "-o", "pv_name,vg_name")
	if err != nil {
		return nil, nil
	}
	var recs []pvRec
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		recs = append(recs, pvRec{pv: f[0], vg: f[1], disk: diskOfSoft(f[0])})
	}
	return classifyTargetVGs(recs, target)
}
