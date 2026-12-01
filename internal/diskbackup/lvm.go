package diskbackup

import (
	"strings"

	"github.com/dengweiquan/altroot/internal/run"
)

// VgUUIDOf returns a VG's UUID ("" when unreadable).
func VgUUIDOf(vg string) string {
	out, err := run.Out("vgs", "--noheadings", "-o", "vg_uuid", vg)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// LvUUIDOf returns an LV's LVM UUID ("" when unreadable).
func LvUUIDOf(dev string) string {
	out, err := run.Out("lvs", "--noheadings", "-o", "lv_uuid", dev)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// RawUUID strips the dashes from an LVM UUID's display form.
// device-mapper embeds VG and LV UUIDs in dm-uuid strings in
// this raw (dashless) form, and unlike filesystem UUIDs the
// alphanumeric characters are case-significant — never fold
// case on values passed through here.
func RawUUID(s string) string {
	return strings.ReplaceAll(strings.TrimSpace(s), "-", "")
}
