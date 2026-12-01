// Catalog is a volume's directory index, generated from the actual
// tar stream at pack time and stored bound to one snapshot
// payload. It exists so the console can open a volume without
// re-scanning the volume's blocks: browsing reads the catalog,
// never the volume content.
//
// A catalog is a faithful record of the tar headers the packer
// actually wrote — never a re-scan of the source directory, so
// exclude rules, path rewrites and pack failures cannot make it
// disagree with the archive. Offsets are byte positions in the
// DECOMPRESSED tar stream (the same convention browseIndex uses
// for its Off field); for gzip-wrapped streams offsets are -1
// because positions in the compressed stream name nothing.
//
// Binding: a catalog is only ever served for the payload it was
// built from. PayloadFP is the browse fingerprint of that
// payload ("cas:<stream SHA-256>" for chunked payloads,
// "blob:<size>:<mtime>" for blob payloads) and PayloadSize its
// logical stream length; a catalog whose fingerprint or size
// does not match the payload at hand is treated as absent and
// browsing falls back to a scan.
//
// A correct fingerprint only proves the catalog was not mismatched
// or corrupted; it does not by itself prove every record matches
// the archive. Same-source generation, server-side structural
// validation and restore-time data verification are all kept:
// "the directory is browsable" and "all data is independently
// verified" are separate claims.
package backup

import (
	"fmt"
	"path"
	"strings"
)

// CatalogVersion is the only catalog format version written and
// accepted so far.
const CatalogVersion = 1

// CatalogEntry is one tar header of a volume, as recorded at pack
// time. The vocabulary of Type matches browseEntry: file, dir,
// symlink, hardlink, other.
type CatalogEntry struct {
	Path  string `json:"path"`
	Type  string `json:"type"`
	Size  int64  `json:"size"`
	Mode  uint32 `json:"mode"`
	Mtime int64  `json:"mtime"`
	Link  string `json:"link,omitempty"` // symlink/hardlink target
	Off   int64  `json:"off"`            // tar-stream offset of the header; -1 when unknown
	Seq   int    `json:"seq"`            // ordinal among ALL tar headers, skipped ones included
}

// Catalog is one payload's directory index.
type Catalog struct {
	Version     int            `json:"version"`
	Payload     string         `json:"payload"`      // payload file name, e.g. "lv-root.tar.gz"
	PayloadFP   string         `json:"payload_fp"`   // browse fingerprint of the payload
	PayloadSize int64          `json:"payload_size"` // logical tar-stream bytes
	Entries     []CatalogEntry `json:"entries"`
}

// NormalizeTarPath strips the "./" prefix GNU tar writes with
// `-C dir .` and any trailing slash, returning "" for the root
// entry itself. Paths escaping the root are dropped (""). This
// is the single shared normalizer for catalog generation,
// catalog validation and console browsing.
func NormalizeTarPath(name string) string {
	for strings.HasPrefix(name, "./") {
		name = name[2:]
	}
	name = strings.TrimPrefix(name, "/")
	name = strings.TrimSuffix(name, "/")
	if name == "" || name == "." {
		return ""
	}
	cleaned := path.Clean(name)
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return ""
	}
	return cleaned
}

// Validate checks a catalog's structure only: version, payload
// name, fingerprint presence, entry shapes and offset order. It
// does not check the catalog against any payload — the caller
// compares PayloadFP/PayloadSize with the payload at hand.
// Duplicate paths are allowed: a tar stream may legitimately
// carry the same path twice (later entries shadow earlier ones),
// and the scanned index records them the same way.
func (c *Catalog) Validate() error {
	if c.Version != CatalogVersion {
		return fmt.Errorf("catalog 版本不受支持: %d", c.Version)
	}
	if !ValidFileName(c.Payload) {
		return fmt.Errorf("catalog 的 payload 名不合法: %q", c.Payload)
	}
	if c.PayloadFP == "" {
		return fmt.Errorf("catalog 缺少 payload 指纹")
	}
	if c.PayloadSize < 0 {
		return fmt.Errorf("catalog 的 payload 大小不合法: %d", c.PayloadSize)
	}
	seenKnown, seenUnknown := false, false
	prevSeq := -1
	prevOff := int64(-1)
	for i, e := range c.Entries {
		if e.Path == "" || NormalizeTarPath(e.Path) != e.Path {
			return fmt.Errorf("catalog 第 %d 条路径不合法: %q", i, e.Path)
		}
		switch e.Type {
		case "file", "dir", "symlink", "hardlink", "other":
		default:
			return fmt.Errorf("catalog 第 %d 条类型不合法: %q", i, e.Type)
		}
		if e.Size < 0 {
			return fmt.Errorf("catalog 第 %d 条大小不合法: %d", i, e.Size)
		}
		if e.Seq <= prevSeq {
			return fmt.Errorf("catalog 条目序号不递增（第 %d 条）", i)
		}
		prevSeq = e.Seq
		if e.Off >= 0 {
			seenKnown = true
		} else if e.Off == -1 {
			seenUnknown = true
		} else {
			return fmt.Errorf("catalog 第 %d 条偏移不合法: %d", i, e.Off)
		}
		if e.Off >= 0 && e.Off <= prevOff {
			return fmt.Errorf("catalog 偏移不递增（第 %d 条）", i)
		}
		if e.Off >= 0 {
			prevOff = e.Off
		}
	}
	if seenKnown && seenUnknown {
		return fmt.Errorf("catalog 偏移混杂已知与未知")
	}
	return nil
}
