package backup

// File-level backup sets (altbackup/altrestore) are a second,
// independent namespace next to the whole-system backups defined
// in manifest.go: instead of per-filesystem .tar.gz payloads, a
// file set's manifest lists individual files, each as a sequence
// of content-defined chunks (see internal/chunk). The chunks live
// in altserver's content-addressed store; the manifest is the
// set's table of contents and, with the chunks, everything
// altrestore needs. Format version 2 distinguishes it from the
// whole-system format 1; the two never mix.

import (
	"fmt"
	"path"
	"strings"

	"github.com/dengweiquan/altroot/internal/chunk"
)

// FilesetFormatVersion is the file-set manifest format version.
const FilesetFormatVersion = 2

// File entry kinds in a file set.
const (
	FileKindFile    = "file"
	FileKindDir     = "dir"
	FileKindSymlink = "symlink"
)

// ChunkRef is one content-defined chunk of a file: its storage
// address (SHA-256 of the raw chunk bytes), its raw size, and how
// many bytes it occupies in the server's chunk store (after the
// optional per-chunk gzip).
type ChunkRef struct {
	Hash       string `json:"hash"`
	Size       int    `json:"size"`
	StoredSize int64  `json:"stored_size"`
	Compressed bool   `json:"compressed"`
}

// FileEntry is one path of a file set. Path is the original
// absolute path; restore defaults to it (--to rebases it). Mode is
// the Unix mode (permission + setuid/setgid/sticky bits). UID/GID
// are restored best-effort (root only). Symlinks carry Link and
// no chunks; directories carry neither payload nor hash.
type FileEntry struct {
	Path   string     `json:"path"`
	Type   string     `json:"type"` // "file" | "dir" | "symlink"
	Size   int64      `json:"size"`
	Mode   uint32     `json:"mode"`
	Mtime  int64      `json:"mtime"` // unix seconds
	UID    int        `json:"uid"`
	GID    int        `json:"gid"`
	Link   string     `json:"link,omitempty"`
	SHA256 string     `json:"sha256,omitempty"` // whole-file, files only
	Chunks []ChunkRef `json:"chunks,omitempty"` // files only
}

// FilesetManifest is a file set's table of contents
// (<data>/filesets/<name>/manifest.json on the server).
type FilesetManifest struct {
	Format    int    `json:"format"`
	Name      string `json:"name"`
	Hostname  string `json:"hostname"`
	CreatedAt string `json:"created_at"` // RFC3339
	// Snapshot is the ID of the set snapshot this manifest was
	// committed as (phase 3); the server stamps it at commit.
	Snapshot    string      `json:"snapshot,omitempty"`
	Tool        string      `json:"tool"` // producing tool ("altbackup")
	ToolVersion string      `json:"tool_version"`
	Files       []FileEntry `json:"files"`
}

// LogicalSize sums the set's file sizes (what a restore writes).
func (m *FilesetManifest) LogicalSize() int64 {
	var t int64
	for _, f := range m.Files {
		if f.Type == FileKindFile {
			t += f.Size
		}
	}
	return t
}

// StoredSize sums the stored bytes of the set's unique chunks
// (what this set alone accounts for in the chunk store; a chunk
// shared with other sets is counted in each — reclamation is the
// garbage collector's job, not this number's).
func (m *FilesetManifest) StoredSize() int64 {
	seen := map[string]bool{}
	var t int64
	for _, f := range m.Files {
		for _, c := range f.Chunks {
			if !seen[c.Hash] {
				seen[c.Hash] = true
				t += c.StoredSize
			}
		}
	}
	return t
}

// UniqueChunks returns the set's chunk references deduplicated
// by hash, in first-use order.
func (m *FilesetManifest) UniqueChunks() []ChunkRef {
	seen := map[string]bool{}
	var out []ChunkRef
	for _, f := range m.Files {
		for _, c := range f.Chunks {
			if !seen[c.Hash] {
				seen[c.Hash] = true
				out = append(out, c)
			}
		}
	}
	return out
}

// FilesetSummary is the wire form of one file set in list
// responses (JSON API and altbackup list).
type FilesetSummary struct {
	Name        string `json:"name"`
	Hostname    string `json:"hostname"`
	CreatedAt   string `json:"created_at"`
	ToolVersion string `json:"tool_version"`
	Files       int    `json:"files"`
	TotalSize   int64  `json:"total_size"`  // logical bytes
	StoredSize  int64  `json:"stored_size"` // unique-chunk stored bytes
	Owner       string `json:"owner,omitempty"`
	// Snapshot/Latest appear only in per-snapshot listings
	// (GET /v1/filestore/{name}/snapshots): the snapshot's ID
	// and whether it is the set's current latest.
	Snapshot string `json:"snapshot,omitempty"`
	Latest   bool   `json:"latest,omitempty"`
}

// Summarize reduces a manifest to its list summary.
func (m *FilesetManifest) Summarize() FilesetSummary {
	return FilesetSummary{
		Name: m.Name, Hostname: m.Hostname, CreatedAt: m.CreatedAt,
		ToolVersion: m.ToolVersion, Files: len(m.Files),
		TotalSize: m.LogicalSize(), StoredSize: m.StoredSize(),
	}
}

// ValidHash reports whether s is a lowercase hex SHA-256.
func ValidHash(s string) bool { return shaRe.MatchString(s) }

// Validate checks a file-set manifest's internal consistency.
// The server runs it at commit; the client before upload.
func (m *FilesetManifest) Validate() error {
	if m.Format != FilesetFormatVersion {
		return fmt.Errorf("不支持的文件集格式版本 %d（本版本支持 %d）", m.Format, FilesetFormatVersion)
	}
	if !ValidName(m.Name) {
		return fmt.Errorf("文件集名不合法: %q", m.Name)
	}
	seen := map[string]bool{}
	for _, f := range m.Files {
		if !path.IsAbs(f.Path) || f.Path != path.Clean(f.Path) || f.Path == "/" {
			return fmt.Errorf("文件集路径不合法: %q", f.Path)
		}
		if seen[f.Path] {
			return fmt.Errorf("文件集路径重名: %q", f.Path)
		}
		seen[f.Path] = true
		switch f.Type {
		case FileKindDir:
			if len(f.Chunks) > 0 || f.SHA256 != "" {
				return fmt.Errorf("目录 %s 不应带块或哈希", f.Path)
			}
		case FileKindSymlink:
			if f.Link == "" {
				return fmt.Errorf("符号链接 %s 缺目标", f.Path)
			}
			if len(f.Chunks) > 0 || f.SHA256 != "" {
				return fmt.Errorf("符号链接 %s 不应带块或哈希", f.Path)
			}
		case FileKindFile:
			if !ValidHash(f.SHA256) {
				return fmt.Errorf("文件 %s 的 sha256 不合法", f.Path)
			}
			var sum int64
			for _, c := range f.Chunks {
				if !ValidHash(c.Hash) {
					return fmt.Errorf("文件 %s 的块哈希不合法", f.Path)
				}
				if c.Size <= 0 || c.Size > chunk.MaxSize {
					return fmt.Errorf("文件 %s 的块大小不合法: %d", f.Path, c.Size)
				}
				if c.StoredSize <= 0 {
					return fmt.Errorf("文件 %s 的块存储大小不合法: %d", f.Path, c.StoredSize)
				}
				sum += int64(c.Size)
			}
			if sum != f.Size {
				return fmt.Errorf("文件 %s 的块大小合计 %d 与文件大小 %d 不符", f.Path, sum, f.Size)
			}
			if f.Size > 0 && len(f.Chunks) == 0 {
				return fmt.Errorf("文件 %s 非空但没有块", f.Path)
			}
		default:
			return fmt.Errorf("文件 %s 的类型不合法: %q", f.Path, f.Type)
		}
		if strings.Contains(f.Path, "\x00") {
			return fmt.Errorf("文件集路径含 NUL: %q", f.Path)
		}
	}
	return nil
}
