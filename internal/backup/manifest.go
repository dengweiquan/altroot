// Package backup defines the network-backup package format shared by
// the altroot client (backup/restore) and altserver: a manifest
// plus one payload per filesystem — either a single .tar.gz file
// (blob form; the only form the local-directory mode uses) or, in
// server mode, the raw tar stream held as content-defined chunks
// in the server's chunk store (chunked form, see FileInfo). See
// docs/altserver-design.md.
package backup

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/dengweiquan/altroot/internal/chunk"
)

// FormatVersion is the current manifest format version.
const FormatVersion = 1

// Source layouts a backup can describe. The partitions layout
// reuses LVs/FileInfo as generic filesystem units: each entry is
// one source partition (named "p<N>"), and its payload keeps
// Kind "lv" with LV set to the unit name.
const (
	LayoutLVM        = "lvm"
	LayoutPartitions = "partitions"
)

// LVInfo describes one logical volume of the backed-up system.
// Swap volumes are recorded (Swap=true) but carry no payload file:
// restore recreates them with mkswap.
type LVInfo struct {
	Name      string `json:"name"`
	FSType    string `json:"fstype"`
	Mount     string `json:"mount"`
	SizeBytes uint64 `json:"size_bytes"`
	UsedBytes uint64 `json:"used_bytes"`
	Swap      bool   `json:"swap"`
	UUID      string `json:"uuid,omitempty"` // original filesystem UUID (restore fstab rewrite)
	// LVUUID is the original LVM UUID of the LV, raw (dashless)
	// form as embedded in /dev/disk/by-id/dm-uuid-LVM-…
	// references; restore rewrites those with it. Absent in
	// manifests written before the field existed.
	LVUUID string `json:"lv_uuid,omitempty"`
}

// FileInfo describes one payload file of the backup.
//
// A payload has one of two storage forms. The original form is a
// single .tar.gz blob: SHA256 and SizeBytes describe the stored
// file itself. The chunked form (server-mode backups since the
// file-backup phase 2) stores the payload as the RAW tar stream
// split into content-defined chunks in altserver's chunk store:
// Chunks is the stream's chunk sequence, SHA256 is the whole
// stream's hash and SizeBytes the stream's (logical) length. The
// local-directory mode always uses the blob form.
type FileInfo struct {
	Name      string     `json:"name"`             // payload file name, e.g. "lv-root.tar.gz"
	Kind      string     `json:"kind"`             // "lv" | "boot" | "esp"
	LV        string     `json:"lv,omitempty"`     // LV name when Kind == "lv"
	SHA256    string     `json:"sha256"`           // hex: of the stored file (blob) or of the tar stream (chunked)
	SizeBytes int64      `json:"size_bytes"`       // stored file size (blob) or stream size (chunked)
	Chunks    []ChunkRef `json:"chunks,omitempty"` // chunked form only
}

// Chunked reports whether the payload uses the chunk-store form.
func (f *FileInfo) Chunked() bool { return len(f.Chunks) > 0 }

// Manifest is the backup's table of contents (manifest.json).
type Manifest struct {
	Format    int    `json:"format"`
	Name      string `json:"name"`
	Hostname  string `json:"hostname"`
	CreatedAt string `json:"created_at"` // RFC3339
	// Snapshot is the ID of the set snapshot this manifest was
	// committed as (phase 3). The server stamps it at commit;
	// client-built manifests leave it empty and pre-snapshot
	// manifests do not carry it at all.
	Snapshot string `json:"snapshot,omitempty"`
	// ClientIP is the source IP the committing client connected
	// from (the commit request's RemoteAddr, host part). Like
	// Snapshot the server stamps it at commit; client-built
	// manifests leave it empty and manifests committed before
	// the field existed do not carry it at all.
	ClientIP       string `json:"client_ip,omitempty"`
	AltrootVersion string `json:"altroot_version"`
	DistroID       string `json:"distro_id"`
	DistroFamily   string `json:"distro_family"`
	Kernel         string `json:"kernel"`
	BootMode       string `json:"boot_mode"`        // "uefi" | "bios"
	Layout         string `json:"layout,omitempty"` // "lvm" | "partitions"; "" (pre-layout backups) means "lvm"
	SourceVG       string `json:"source_vg"`
	// SourceVGUUID is the source VG's UUID in raw (dashless)
	// form — the VG half of dm-uuid-LVM-… fstab references.
	// Absent in manifests written before the field existed.
	SourceVGUUID string `json:"source_vg_uuid,omitempty"`
	SourceDisk   string `json:"source_disk"`
	BootMiB      uint64 `json:"boot_mib"`
	EspMiB       uint64 `json:"esp_mib"`
	BootUUID     string `json:"boot_uuid,omitempty"`   // original /boot filesystem UUID
	BootFSType   string `json:"boot_fstype,omitempty"` // original /boot filesystem type ("" in pre-0.10.4 backups)
	EspUUID      string `json:"esp_uuid,omitempty"`    // original ESP UUID
	// Partitions layout only: /boot lives inside the root
	// filesystem (no separate /boot partition, no boot payload).
	BootInRoot bool `json:"boot_in_root,omitempty"`
	// Partitions layout only: partition numbers of /boot and the
	// ESP on the source disk (0 when absent). Restore rebuilds the
	// source device paths from them so fstab entries that name
	// /boot or the ESP by device path can be remapped.
	BootPart int `json:"boot_part,omitempty"`
	EspPart  int `json:"esp_part,omitempty"`
	// An active swapfile inside a backed-up filesystem: its
	// content is NOT stored (the tar excludes it); restore
	// recreates it empty with mkswap, like the disk clone.
	SwapfilePath string     `json:"swapfile_path,omitempty"`
	SwapfileSize uint64     `json:"swapfile_size,omitempty"`
	LVs          []LVInfo   `json:"lvs"`
	Files        []FileInfo `json:"files"`
}

// LayoutKind returns the backup's source layout; manifests written
// before the field existed have no layout and are LVM backups.
func (m *Manifest) LayoutKind() string {
	if m.Layout == "" {
		return LayoutLVM
	}
	return m.Layout
}

// TotalSize sums the payload sizes. For blob payloads this is
// the stored bytes; for chunked payloads the tar stream's logical
// bytes (what a restore moves before verification).
func (m *Manifest) TotalSize() int64 {
	var t int64
	for _, f := range m.Files {
		t += f.SizeBytes
	}
	return t
}

// StoredTotal sums the bytes the set occupies in its store: the
// blob sizes plus, for chunked payloads, the stored bytes of
// their unique chunks (a chunk shared between payloads of the
// same set counts once; sharing across sets is the pool's
// business, not this number's).
func (m *Manifest) StoredTotal() int64 {
	var t int64
	seen := map[string]bool{}
	for _, f := range m.Files {
		if !f.Chunked() {
			t += f.SizeBytes
			continue
		}
		for _, c := range f.Chunks {
			if !seen[c.Hash] {
				seen[c.Hash] = true
				t += c.StoredSize
			}
		}
	}
	return t
}

var (
	nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	fileRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

// ValidName reports whether s is a legal backup name. The charset
// deliberately excludes path separators and "..".
func ValidName(s string) bool {
	return nameRe.MatchString(s) && !strings.Contains(s, "..")
}

// ValidFileName reports whether s is a legal payload file name.
func ValidFileName(s string) bool {
	return fileRe.MatchString(s) && !strings.Contains(s, "..")
}

var shaRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Validate checks the manifest's internal consistency. The server runs
// it at commit time; the client runs it before upload.
func (m *Manifest) Validate() error {
	if m.Format != FormatVersion {
		return fmt.Errorf("不支持的备份格式版本 %d（本版本支持 %d）", m.Format, FormatVersion)
	}
	if !ValidName(m.Name) {
		return fmt.Errorf("备份名不合法: %q", m.Name)
	}
	if m.BootMode != "uefi" && m.BootMode != "bios" {
		return fmt.Errorf("boot_mode 不合法: %q", m.BootMode)
	}
	switch m.LayoutKind() {
	case LayoutLVM:
		if m.SourceVG == "" {
			return fmt.Errorf("manifest 缺 source_vg")
		}
	case LayoutPartitions:
		// No VG exists in this layout; SourceVG stays empty. The
		// source disk is required: restore rebuilds the source
		// device paths from it and the partition numbers.
		if m.SourceDisk == "" {
			return fmt.Errorf("manifest 缺 source_disk")
		}
	default:
		return fmt.Errorf("layout 不合法: %q", m.Layout)
	}
	lvNames := map[string]bool{}
	for _, lv := range m.LVs {
		lvNames[lv.Name] = true
	}
	seen := map[string]bool{}
	for _, f := range m.Files {
		if !ValidFileName(f.Name) {
			return fmt.Errorf("payload 文件名不合法: %q", f.Name)
		}
		if seen[f.Name] {
			return fmt.Errorf("payload 文件重名: %q", f.Name)
		}
		seen[f.Name] = true
		if !shaRe.MatchString(f.SHA256) {
			return fmt.Errorf("payload %s 的 sha256 不合法", f.Name)
		}
		if f.SizeBytes <= 0 {
			return fmt.Errorf("payload %s 的大小不合法: %d", f.Name, f.SizeBytes)
		}
		if f.Chunked() {
			// Chunked form: SHA256/SizeBytes describe the raw tar
			// stream; the chunk sizes must add up to the stream.
			var sum int64
			for _, c := range f.Chunks {
				if !ValidHash(c.Hash) {
					return fmt.Errorf("payload %s 的块哈希不合法", f.Name)
				}
				if c.Size <= 0 || c.Size > chunk.MaxSize {
					return fmt.Errorf("payload %s 的块大小不合法: %d", f.Name, c.Size)
				}
				if c.StoredSize <= 0 {
					return fmt.Errorf("payload %s 的块存储大小不合法: %d", f.Name, c.StoredSize)
				}
				sum += int64(c.Size)
			}
			if sum != f.SizeBytes {
				return fmt.Errorf("payload %s 的块大小合计 %d 与流大小 %d 不符", f.Name, sum, f.SizeBytes)
			}
		}
		switch f.Kind {
		case "lv":
			if !lvNames[f.LV] {
				return fmt.Errorf("payload %s 引用了未声明的 LV %q", f.Name, f.LV)
			}
		case "boot", "esp":
		default:
			return fmt.Errorf("payload %s 的 kind 不合法: %q", f.Name, f.Kind)
		}
	}
	return nil
}
