package filestore

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/dengweiquan/altroot/internal/backup"
	"github.com/dengweiquan/altroot/internal/chunk"
)

func buildTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	src := filepath.Join(root, "src")
	if err := os.MkdirAll(filepath.Join(src, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("alpha"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "sub", "b.bin"), bytes.Repeat([]byte("B"), 1000), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "skip.tmp"), []byte("tmp"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a.txt", filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}
	return src
}

func TestScanTree(t *testing.T) {
	src := buildTree(t)
	m, skipped, err := Scan([]string{src}, []string{"*.tmp"}, "s", "host", "altbackup", "1.3.0", chunk.DefaultParams())
	if err != nil {
		t.Fatal(err)
	}
	if len(skipped) != 0 {
		t.Fatalf("skipped = %v", skipped)
	}
	byPath := map[string]backup.FileEntry{}
	for _, e := range m.Files {
		byPath[e.Path] = e
		if e.Path == filepath.Join(src, "skip.tmp") {
			t.Fatal("被排除的文件不应出现在清单里")
		}
	}
	if e := byPath[src]; e.Type != backup.FileKindDir {
		t.Fatalf("根目录条目 = %+v", e)
	}
	a := byPath[filepath.Join(src, "a.txt")]
	if a.Type != backup.FileKindFile || a.Size != 5 || len(a.Chunks) != 1 {
		t.Fatalf("a.txt 条目 = %+v", a)
	}
	if a.Chunks[0].Hash != a.SHA256 && a.Size > 0 {
		// single-chunk file: chunk hash == whole-file hash
		t.Fatalf("单块文件块哈希应与整文件哈希一致")
	}
	link := byPath[filepath.Join(src, "link")]
	if link.Type != backup.FileKindSymlink || link.Link != "a.txt" {
		t.Fatalf("符号链接条目 = %+v", link)
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("扫描产出的清单应可校验: %v", err)
	}
}

func TestMatchExclude(t *testing.T) {
	cases := []struct {
		pats []string
		path string
		want bool
	}{
		{[]string{"*.tmp"}, "/a/b/c.tmp", true},
		{[]string{"*.tmp"}, "/a/b/c.txt", false},
		{[]string{"cache"}, "/a/cache/f", true},
		{[]string{"/var/cache"}, "/var/cache/f", true},
		{[]string{"/var/cache"}, "/other/cache/f", false},
		{[]string{"cache/"}, "/a/b/cache", true},
		{[]string{"cache/"}, "/a/b/cache/f", true},
		{[]string{"cache/"}, "/a/b/cachex/f", false},
	}
	for _, c := range cases {
		if got := MatchExclude(c.pats, c.path); got != c.want {
			t.Errorf("MatchExclude(%v, %s) = %v, want %v", c.pats, c.path, got, c.want)
		}
	}
}

func TestRebase(t *testing.T) {
	if got := Rebase("", "/etc/hosts"); got != "/etc/hosts" {
		t.Errorf("Rebase 空 = %s", got)
	}
	if got := Rebase("/tmp/out", "/etc/hosts"); got != "/tmp/out/etc/hosts" {
		t.Errorf("Rebase = %s", got)
	}
}

// fakeStore serves stored chunks from memory for restore tests.
type fakeStore struct {
	stored map[string][]byte
	refs   map[string]backup.ChunkRef
}

func storeFor(content []byte, compress bool) (*fakeStore, backup.FileEntry) {
	fs := &fakeStore{stored: map[string][]byte{}, refs: map[string]backup.ChunkRef{}}
	stored := StoreChunk(content, compress)
	sum := shaOfBytes(content)
	ref := backup.ChunkRef{Hash: sum, Size: len(content), StoredSize: int64(len(stored)), Compressed: compress}
	fs.stored[sum] = stored
	fs.refs[sum] = ref
	e := backup.FileEntry{
		Path: "/x/file", Type: backup.FileKindFile, Size: int64(len(content)),
		Mode: 0o640, SHA256: sum, Chunks: []backup.ChunkRef{ref},
	}
	return fs, e
}

func shaOfBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (fs *fakeStore) fetch(hash string) ([]byte, error) {
	b, ok := fs.stored[hash]
	if !ok {
		return nil, os.ErrNotExist
	}
	return b, nil
}

func TestRestoreSemantics(t *testing.T) {
	content := bytes.Repeat([]byte("restore me "), 500)
	fs, e := storeFor(content, true)
	dst := filepath.Join(t.TempDir(), "out", "file")

	// Fresh restore.
	oc, err := RestoreFile(dst, e, false, fs.fetch)
	if err != nil || oc != Restored {
		t.Fatalf("首次恢复: oc=%v err=%v", oc, err)
	}
	got, _ := os.ReadFile(dst)
	if !bytes.Equal(got, content) {
		t.Fatal("恢复内容不符")
	}
	if info, _ := os.Stat(dst); info.Mode().Perm() != 0o640 {
		t.Fatalf("恢复 mode = %v, want 0640", info.Mode().Perm())
	}
	// Existing + no overwrite: skipped, content untouched.
	if err := os.WriteFile(dst, []byte("local edit"), 0o644); err != nil {
		t.Fatal(err)
	}
	oc, err = RestoreFile(dst, e, false, fs.fetch)
	if err != nil || oc != Skipped {
		t.Fatalf("默认不覆盖: oc=%v err=%v", oc, err)
	}
	if got, _ := os.ReadFile(dst); string(got) != "local edit" {
		t.Fatal("不覆盖时本地文件被改动")
	}
	// Overwrite restores the backed-up content.
	oc, err = RestoreFile(dst, e, true, fs.fetch)
	if err != nil || oc != Restored {
		t.Fatalf("--overwrite: oc=%v err=%v", oc, err)
	}
	if got, _ := os.ReadFile(dst); !bytes.Equal(got, content) {
		t.Fatal("覆盖后内容不符")
	}
}

func TestRestoreCorruptChunkLeavesNothing(t *testing.T) {
	content := []byte("precious")
	fs, e := storeFor(content, false)
	// Corrupt the stored bytes: reassembly must fail and the
	// destination must not appear.
	fs.stored[e.Chunks[0].Hash] = []byte("corrupt!")
	dst := filepath.Join(t.TempDir(), "file")
	oc, err := RestoreFile(dst, e, false, fs.fetch)
	if err == nil || oc != Failed {
		t.Fatalf("损坏块: oc=%v err=%v, want Failed+err", oc, err)
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatal("校验失败时目标位置不应留下文件")
	}
}

func TestRestoreSymlinkNoFollow(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "link")
	e := backup.FileEntry{Path: "/x/link", Type: backup.FileKindSymlink, Link: "/nonexistent/target", Mode: 0o777}
	oc, err := RestoreSymlink(dst, e, false)
	if err != nil || oc != Restored {
		t.Fatalf("链接恢复: oc=%v err=%v", oc, err)
	}
	got, err := os.Readlink(dst)
	if err != nil || got != "/nonexistent/target" {
		t.Fatalf("链接目标 = %q, %v", got, err)
	}
	oc, _ = RestoreSymlink(dst, e, false)
	if oc != Skipped {
		t.Fatalf("已存在链接默认应跳过, oc=%v", oc)
	}
}

// TestAssembleStream covers the whole-disk restore reassembly:
// verified chunks in order reproduce the stream; a missing or
// corrupt chunk fails before any byte count is trusted.
func TestAssembleStream(t *testing.T) {
	data := bytes.Repeat([]byte("stream-content-0123456789"), 5000)
	parts := chunk.Split(data, chunk.Params{Min: 1024, Avg: 4096, Max: 16384})
	if len(parts) < 3 {
		t.Fatalf("分块数 = %d, want ≥3", len(parts))
	}
	store := map[string][]byte{}
	var refs []backup.ChunkRef
	for _, p := range parts {
		h := shaOfBytes(p)
		store[h] = StoreChunk(p, true)
		refs = append(refs, backup.ChunkRef{Hash: h, Size: len(p), StoredSize: int64(len(store[h])), Compressed: true})
	}
	fetch := func(hash string) ([]byte, error) {
		b, ok := store[hash]
		if !ok {
			return nil, os.ErrNotExist
		}
		return b, nil
	}
	var buf bytes.Buffer
	gotSHA, n, err := AssembleStream(&buf, refs, fetch)
	if err != nil {
		t.Fatal(err)
	}
	if n != int64(len(data)) || gotSHA != shaOfBytes(data) || !bytes.Equal(buf.Bytes(), data) {
		t.Fatalf("重组不符: n=%d sha=%s", n, gotSHA)
	}
	// Missing chunk: fetch fails → assembly fails.
	delete(store, refs[1].Hash)
	if _, _, err := AssembleStream(&bytes.Buffer{}, refs, fetch); err == nil {
		t.Fatal("缺块时重组应失败")
	}
	// Corrupt stored bytes: decode verification must catch it.
	store[refs[1].Hash] = []byte("garbage-not-gzip")
	if _, _, err := AssembleStream(&bytes.Buffer{}, refs, fetch); err == nil {
		t.Fatal("块损坏时重组应失败")
	}
}
