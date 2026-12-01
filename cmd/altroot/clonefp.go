package main

// clonefp.go: the clone fingerprint. A whole-disk clone records
// what it is a clone OF in a small JSON file at the root of the
// cloned root filesystem. `clone --sync` (clonesync.go) refuses
// to touch a target whose fingerprint is missing or names a
// different source: syncing a live system onto the wrong disk
// is the one unforgivable failure mode of an incremental clone,
// and a VG name alone can collide across machines.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// cloneFPName is the fingerprint file's name at the root of the
// cloned root filesystem.
const cloneFPName = ".altroot-clone.json"

const cloneFPKind = "altroot-disk-clone"

// cloneFingerprint is the on-disk record a clone leaves in its
// root filesystem.
type cloneFingerprint struct {
	Kind         string `json:"kind"`
	ToolVersion  string `json:"tool_version"`
	SourceVG     string `json:"source_vg"`
	SourceVGUUID string `json:"source_vg_uuid"`
	SourceDisk   string `json:"source_disk"`
	TargetVG     string `json:"target_vg"`
	TargetDisk   string `json:"target_disk"`
	CreatedAt    string `json:"created_at"` // RFC3339
	LastSyncAt   string `json:"last_sync_at,omitempty"`
	SyncCount    int    `json:"sync_count,omitempty"`
}

// loadCloneFingerprint reads the fingerprint from a mounted
// clone root. A missing file is a distinct, expected case
// (pre-fingerprint clones, restored disks, foreign VGs) and is
// reported as (nil, nil).
func loadCloneFingerprint(rootMnt string) (*cloneFingerprint, error) {
	raw, err := os.ReadFile(filepath.Join(rootMnt, cloneFPName))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var fp cloneFingerprint
	if err := json.Unmarshal(raw, &fp); err != nil {
		return nil, fmt.Errorf("克隆指纹 %s 无法解析: %w", cloneFPName, err)
	}
	return &fp, nil
}

// write installs the fingerprint at a mounted clone root.
func (fp *cloneFingerprint) write(rootMnt string) error {
	raw, err := json.MarshalIndent(fp, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(rootMnt, cloneFPName+".tmp")
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(rootMnt, cloneFPName))
}

// checkCloneFingerprint verifies a loaded fingerprint against
// the live source VG (name + UUID) and the target VG the user
// asked to sync. Pure function; the caller dies on the error.
func checkCloneFingerprint(fp *cloneFingerprint, srcVG, srcVGUUID, tgtVG string) error {
	if fp == nil {
		return fmt.Errorf("没有克隆指纹")
	}
	if fp.Kind != cloneFPKind {
		return fmt.Errorf("指纹类型 %q 不是 altroot 整盘克隆", fp.Kind)
	}
	if fp.SourceVG != srcVG {
		return fmt.Errorf("指纹记录的源 VG 是 %s，当前系统 VG 是 %s", fp.SourceVG, srcVG)
	}
	if fp.SourceVGUUID != "" && srcVGUUID != "" && fp.SourceVGUUID != srcVGUUID {
		return fmt.Errorf("指纹记录的源 VG UUID 是 %s，当前 VG %s 的 UUID 是 %s（同名 VG 不是同一个 VG）",
			fp.SourceVGUUID, srcVG, srcVGUUID)
	}
	if fp.TargetVG != tgtVG {
		return fmt.Errorf("指纹记录的目标 VG 是 %s，本次要同步的是 %s", fp.TargetVG, tgtVG)
	}
	return nil
}
