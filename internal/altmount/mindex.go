package altmount

// The mount index: a volume's FUSE-ready directory index.
//
// A mount index is bound to exactly one snapshot payload:
// (set kind, set name, fixed snapshot ID, payload name,
// payload fingerprint, payload size, snapshot-manifest hash,
// schema version). Loading checks every binding; any mismatch
// means the index is not for the volume at hand and it is
// rebuilt or refused — never served for the wrong payload.
//
// Two build paths exist, and reads never scan:
//   - Catalog fast path: a structurally valid, fingerprint-
//     bound catalog v1 supplies paths/types/sizes, and each
//     entry's header chain is parsed at its catalog offset to
//     recover the exact data offset (DataOff), uid/gid, device
//     numbers and sparse extents the catalog does not carry.
//     This is the "first open parses and caches" path for old
//     catalogs (v1 has no DataOff).
//   - Explicit scan path (`altmount prepare`): the tar stream
//     is parsed end to end and the index written as a sidecar.
//     Mounts use the sidecar when it binds; when no catalog
//     and no sidecar exist, or either is unreliable, the mount
//     FAILS and tells the operator to run `altmount prepare`
//     — it never silently falls back to a full scan on every
//     read, and it never serves a partially trusted index.
//
// The sidecar lives beside the catalog in the snapshot
// directory (<snapshot>/catalog/<payload>.mount.json) so it
// shares the snapshot's lifecycle exactly (pruned with the
// snapshot, never visible to the server's catalog loader,
// which only reads <payload>.json). Legacy snapshots have no
// snapshot directory, so their indexes stay in memory only.
// A sidecar that cannot be written (read-only data dir) only
// costs the next mount a rebuild; it never fails the mount.
//
// Attribute sources, stated once so the filesystem contract is
// auditable: mode/uid/gid/mtime/rdev come from the tar header
// chain (pax records override the base header); symlink
// targets are verbatim; hardlink targets are normalized paths
// resolved at build time; sizes are logical file sizes
// (sparse files: the expanded size); DataOff is the offset
// just past the entry's full header chain. File-package
// indexes need no sidecar: FileEntry already carries every
// attribute, and the unified view is built from it directly.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/dengweiquan/altroot/internal/backup"
)

// MountIndexVersion is the mount-index schema version.
const MountIndexVersion = 1

// IndexEntry is one path's FUSE-ready record.
type IndexEntry struct {
	Path      string            `json:"path"`
	Type      string            `json:"type"` // file | dir | symlink | hardlink | char | block | fifo
	Size      int64             `json:"size"`
	Mode      uint32            `json:"mode"`
	UID       int               `json:"uid"`
	GID       int               `json:"gid"`
	Mtime     int64             `json:"mtime"`
	Link      string            `json:"link,omitempty"` // symlink verbatim; hardlink normalized target
	DevMajor  int64             `json:"dev_major,omitempty"`
	DevMinor  int64             `json:"dev_minor,omitempty"`
	DataOff   int64             `json:"data_off"`            // tar-stream data start; -1 when not a CAS volume
	Stored    int64             `json:"stored"`              // stored bytes after DataOff (sparse: fragment sum)
	Fragments []Fragment        `json:"fragments,omitempty"` // sparse files only
	Chunks    []backup.ChunkRef `json:"chunks,omitempty"`    // file-package files only
	Seq       int               `json:"seq"`
}

// MountIndex is one volume's index.
type MountIndex struct {
	Version     int          `json:"version"`
	Kind        string       `json:"kind"` // "sys" (CAS volume) or "fs" (file package)
	Set         string       `json:"set"`
	Snapshot    string       `json:"snapshot"`
	Payload     string       `json:"payload"`      // CAS: payload file name; fs: "" (whole set)
	PayloadFP   string       `json:"payload_fp"`   // CAS: "cas:<sha>"; fs: "fs:<manifest sha>"
	PayloadSize int64        `json:"payload_size"` // CAS: stream bytes; fs: logical bytes
	ManifestSHA string       `json:"manifest_sha"` // sha256 of the snapshot manifest bytes
	Entries     []IndexEntry `json:"entries"`
}

// manifestSHA returns the hex SHA-256 of manifest bytes.
func manifestSHA(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// sidecarPath returns the sidecar path for a snapshot payload,
// or "" when the snapshot has no materialized directory
// (legacy snapshots: in-memory index only).
func sidecarPath(snapshotDir, payload string) string {
	if snapshotDir == "" {
		return ""
	}
	return filepath.Join(snapshotDir, "catalog", payload+".mount.json")
}

// bindingError is an index/sidecar binding failure: the index
// exists but is not for the volume at hand.
type bindingError struct{ msg string }

func (e *bindingError) Error() string { return e.msg }

// validateBinding checks an index against its expected binding.
func (idx *MountIndex) validateBinding(kind, set, snapshot, payload, payloadFP string, payloadSize int64, manSHA string) error {
	if idx.Version != MountIndexVersion {
		return &bindingError{fmt.Sprintf("挂载索引版本不受支持: %d", idx.Version)}
	}
	if idx.Kind != kind || idx.Set != set || idx.Snapshot != snapshot || idx.Payload != payload {
		return &bindingError{"挂载索引不属于该快照/卷"}
	}
	if idx.PayloadFP != payloadFP || idx.PayloadSize != payloadSize {
		return &bindingError{"挂载索引指纹与卷不符（已不是该卷）"}
	}
	if idx.ManifestSHA != manSHA {
		return &bindingError{"挂载索引与快照清单不符"}
	}
	for i, e := range idx.Entries {
		if e.Path == "" || backup.NormalizeTarPath(e.Path) != e.Path {
			return &bindingError{fmt.Sprintf("挂载索引第 %d 条路径不合法: %q", i, e.Path)}
		}
		switch e.Type {
		case "file", "dir", "symlink", "hardlink", "char", "block", "fifo":
		default:
			return &bindingError{fmt.Sprintf("挂载索引第 %d 条类型不合法: %q", i, e.Type)}
		}
		if e.Size < 0 || e.Stored < 0 || e.DataOff < -1 {
			return &bindingError{fmt.Sprintf("挂载索引第 %d 条大小/偏移不合法", i)}
		}
	}
	return nil
}

// loadSidecar reads and binding-checks a sidecar. It returns
// (nil, nil) when no sidecar exists.
func loadSidecar(path, kind, set, snapshot, payload, payloadFP string, payloadSize int64, manSHA string) (*MountIndex, error) {
	if path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var idx MountIndex
	if err := json.Unmarshal(raw, &idx); err != nil {
		return nil, &bindingError{fmt.Sprintf("挂载索引无法解析: %v", err)}
	}
	if err := idx.validateBinding(kind, set, snapshot, payload, payloadFP, payloadSize, manSHA); err != nil {
		return nil, err
	}
	return &idx, nil
}

// writeSidecar persists an index atomically. Failures are
// returned (the caller logs them) but never fail a mount.
func writeSidecar(path string, idx *MountIndex) error {
	if path == "" {
		return nil
	}
	raw, err := json.Marshal(idx)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// tarEntryToIndex converts a parsed tar entry to an index
// entry, refining the coarse "other" type into the exact
// special-file type from the header.
func tarEntryToIndex(e *TarEntry) (IndexEntry, bool) {
	ie := IndexEntry{
		Path: e.Path, Size: e.Size, Mode: e.Mode, UID: e.UID,
		GID: e.GID, Mtime: e.Mtime, Link: e.Link,
		DevMajor: e.DevMajor, DevMinor: e.DevMinor,
		DataOff: e.DataOff, Stored: e.StoredSize,
		Fragments: e.Fragments, Seq: e.Seq,
	}
	switch e.Type {
	case "file", "dir", "symlink", "hardlink":
		ie.Type = e.Type
	case "other":
		switch e.RawType {
		case '3':
			ie.Type = "char"
		case '4':
			ie.Type = "block"
		case '6':
			ie.Type = "fifo"
		default:
			// Unknown typeflags (volume headers, vendor
			// extensions) are omitted from the mount:
			// they cannot be presented honestly.
			return ie, false
		}
	default:
		return ie, false
	}
	return ie, true
}

// buildFromCatalog builds an index from a validated catalog
// plus per-entry header-chain parses. Any disagreement
// between the catalog and the stream (path, type, size)
// makes the catalog unreliable and fails the build — the
// caller then directs the operator to `altmount prepare`.
func buildFromCatalog(cat *backup.Catalog, stream readAtStream, kind, set, snapshot, payload, payloadFP string, payloadSize int64, manSHA string) (*MountIndex, int, error) {
	if err := cat.Validate(); err != nil {
		return nil, 0, fmt.Errorf("目录索引结构无效: %v", err)
	}
	if cat.Payload != payload || cat.PayloadFP != payloadFP || cat.PayloadSize != payloadSize {
		return nil, 0, fmt.Errorf("目录索引指纹与卷不符（已不是该卷）")
	}
	idx := &MountIndex{
		Version: MountIndexVersion, Kind: kind, Set: set,
		Snapshot: snapshot, Payload: payload, PayloadFP: payloadFP,
		PayloadSize: payloadSize, ManifestSHA: manSHA,
	}
	skipped := 0
	for _, ce := range cat.Entries {
		if ce.Off < 0 {
			return nil, 0, fmt.Errorf("目录索引含未知偏移（gzip 卷无法定位），请用 altmount prepare 重建索引")
		}
		te, err := parseEntryAt(stream, ce.Off)
		if err != nil {
			return nil, 0, fmt.Errorf("目录索引偏移 %d 处解析失败: %v", ce.Off, err)
		}
		if te.Path != ce.Path {
			return nil, 0, fmt.Errorf("目录索引路径 %q 与流中 %q 不符", ce.Path, te.Path)
		}
		if te.Size != ce.Size {
			return nil, 0, fmt.Errorf("目录索引条目 %q 大小 %d 与流中 %d 不符", ce.Path, ce.Size, te.Size)
		}
		// Type cross-check, allowing the catalog's coarse
		// "other" to refine into a special-file type.
		if ce.Type != "other" && tarCoarseType(te) != ce.Type {
			return nil, 0, fmt.Errorf("目录索引条目 %q 类型 %q 与流中 %q 不符", ce.Path, ce.Type, te.Type)
		}
		ie, ok := tarEntryToIndex(te)
		if !ok {
			skipped++
			continue
		}
		idx.Entries = append(idx.Entries, ie)
	}
	return idx, skipped, nil
}

// tarCoarseType maps a parsed entry to the catalog's coarse
// vocabulary (special files all read "other" there).
func tarCoarseType(te *TarEntry) string {
	if te.Type == "char" || te.Type == "block" || te.Type == "fifo" {
		return "other"
	}
	return te.Type
}

// buildFromScan parses the whole stream into an index.
func buildFromScan(stream readAtStream, kind, set, snapshot, payload, payloadFP string, payloadSize int64, manSHA string) (*MountIndex, int, error) {
	entries, err := scanAll(stream)
	if err != nil {
		return nil, 0, err
	}
	idx := &MountIndex{
		Version: MountIndexVersion, Kind: kind, Set: set,
		Snapshot: snapshot, Payload: payload, PayloadFP: payloadFP,
		PayloadSize: payloadSize, ManifestSHA: manSHA,
	}
	skipped := 0
	for _, te := range entries {
		if te.Path == "" {
			continue // archive root entry: not a tree node
		}
		ie, ok := tarEntryToIndex(te)
		if !ok {
			skipped++
			continue
		}
		idx.Entries = append(idx.Entries, ie)
	}
	return idx, skipped, nil
}

// buildFromFileEntries builds a file-set index directly from
// FileEntry records: no tar parsing, no sidecar. Duplicate
// paths cannot occur (the manifest validator forbids them).
func buildFromFileEntries(m *backup.FilesetManifest, manSHA string) *MountIndex {
	idx := &MountIndex{
		Version: MountIndexVersion, Kind: "fs", Set: m.Name,
		Snapshot: m.Snapshot, Payload: "", PayloadFP: "fs:" + manSHA,
		PayloadSize: m.LogicalSize(), ManifestSHA: manSHA,
	}
	for _, f := range m.Files {
		// FileEntry paths are absolute originals (/etc/passwd);
		// the mount presents them under the mount root, so the
		// leading slash is stripped (etc/passwd). Validation
		// forbids "/" itself, so this never yields "".
		rel := f.Path
		if len(rel) > 0 && rel[0] == '/' {
			rel = rel[1:]
		}
		// Defensive: a hand-made manifest could carry a
		// trailing slash on a directory; the tree builder
		// splits on "/" and would see an empty base name.
		rel = strings.TrimSuffix(rel, "/")
		if rel == "" {
			continue
		}
		ie := IndexEntry{
			Path: rel, Size: f.Size, Mode: f.Mode,
			UID: f.UID, GID: f.GID, Mtime: f.Mtime,
			Link: f.Link, DataOff: -1, Seq: len(idx.Entries),
		}
		switch f.Type {
		case backup.FileKindFile:
			ie.Type = "file"
			ie.Stored = f.Size
			ie.Chunks = f.Chunks
		case backup.FileKindDir:
			ie.Type = "dir"
		case backup.FileKindSymlink:
			ie.Type = "symlink"
		default:
			continue
		}
		idx.Entries = append(idx.Entries, ie)
	}
	return idx
}
