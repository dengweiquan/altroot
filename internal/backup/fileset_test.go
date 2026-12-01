package backup

import (
	"strings"
	"testing"
)

const emptySHA = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

func validFileset() *FilesetManifest {
	return &FilesetManifest{
		Format: FilesetFormatVersion, Name: "docs-1", Hostname: "h",
		CreatedAt: "2026-10-23T00:00:00Z", Tool: "altbackup", ToolVersion: "1.3.0",
		Files: []FileEntry{
			{Path: "/srv/docs", Type: FileKindDir, Mode: 0o755},
			{Path: "/srv/docs/a.txt", Type: FileKindFile, Size: 3, Mode: 0o644,
				SHA256: strings.Repeat("a", 64),
				Chunks: []ChunkRef{{Hash: strings.Repeat("b", 64), Size: 3, StoredSize: 23, Compressed: true}}},
			{Path: "/srv/docs/empty", Type: FileKindFile, Size: 0, Mode: 0o644, SHA256: emptySHA},
			{Path: "/srv/docs/link", Type: FileKindSymlink, Mode: 0o777, Link: "a.txt"},
		},
	}
}

func TestFilesetValidate(t *testing.T) {
	if err := validFileset().Validate(); err != nil {
		t.Fatalf("合法清单被拒: %v", err)
	}
	cases := map[string]func(m *FilesetManifest){
		"格式版本":  func(m *FilesetManifest) { m.Format = 1 },
		"集名不合法": func(m *FilesetManifest) { m.Name = "a/b" },
		"相对路径":  func(m *FilesetManifest) { m.Files[1].Path = "srv/docs/a.txt" },
		"路径含点点": func(m *FilesetManifest) { m.Files[1].Path = "/srv/../etc/passwd" },
		"路径重复":  func(m *FilesetManifest) { m.Files[2].Path = m.Files[1].Path },
		"块合计不符": func(m *FilesetManifest) { m.Files[1].Chunks[0].Size = 4 },
		"块过大":   func(m *FilesetManifest) { m.Files[1].Chunks[0].Size = 3 << 20; m.Files[1].Size = 3 << 20 },
		"坏块哈希":  func(m *FilesetManifest) { m.Files[1].Chunks[0].Hash = "zz" },
		"坏文件哈希": func(m *FilesetManifest) { m.Files[1].SHA256 = "" },
		"非空无块":  func(m *FilesetManifest) { m.Files[1].Chunks = nil },
		"链接缺目标": func(m *FilesetManifest) { m.Files[3].Link = "" },
		"目录带块":  func(m *FilesetManifest) { m.Files[0].Chunks = m.Files[1].Chunks },
		"未知类型":  func(m *FilesetManifest) { m.Files[1].Type = "fifo" },
		"存储大小零": func(m *FilesetManifest) { m.Files[1].Chunks[0].StoredSize = 0 },
	}
	for name, mut := range cases {
		m := validFileset()
		mut(m)
		if err := m.Validate(); err == nil {
			t.Errorf("%s: 期望校验失败, 却通过", name)
		}
	}
}

func TestFilesetSizes(t *testing.T) {
	m := validFileset()
	if got := m.LogicalSize(); got != 3 {
		t.Errorf("LogicalSize = %d, want 3", got)
	}
	if got := m.StoredSize(); got != 23 {
		t.Errorf("StoredSize = %d, want 23", got)
	}
	// A chunk shared by two files counts once.
	m.Files = append(m.Files, FileEntry{
		Path: "/srv/docs/copy.txt", Type: FileKindFile, Size: 3, Mode: 0o644,
		SHA256: strings.Repeat("a", 64),
		Chunks: []ChunkRef{{Hash: strings.Repeat("b", 64), Size: 3, StoredSize: 23, Compressed: true}},
	})
	if got := m.StoredSize(); got != 23 {
		t.Errorf("共享块 StoredSize = %d, want 23", got)
	}
	if got := len(m.UniqueChunks()); got != 1 {
		t.Errorf("UniqueChunks = %d, want 1", got)
	}
	s := m.Summarize()
	if s.Files != 5 || s.TotalSize != 6 || s.StoredSize != 23 {
		t.Errorf("summary = %+v", s)
	}
}
