package altmount

import (
	"bytes"
	"path/filepath"
	"testing"

	"github.com/dengweiquan/altroot/internal/backup"
)

// testTar builds a small deterministic tar and returns it
// with a chunked stream over it (1024-byte raw chunks).
// Layout (header offsets):
//
//	etc/            dir      @0
//	etc/hostname    file 5   header @512, data @1024
//	big             file 1500 header @1536, data @2048
//	sparse          oldgnu, logical 120, stored 30, frags
//	                (0,10),(100,20) header @3584, data @4096
//	etc/hostname-link hardlink -> etc/hostname @4608
//	etc/link        symlink -> hostname @5120
func testTar(t *testing.T) ([]byte, *ChunkStream, []backup.ChunkRef, *Metrics) {
	t.Helper()
	big := make([]byte, 1500)
	for i := range big {
		big[i] = byte(i % 251)
	}
	arc := buildArchive([]rawEntry{
		{name: "etc/", typ: '5', mode: 0755, uid: 0, gid: 0, mtime: 1700000000},
		{name: "etc/hostname", typ: '0', mode: 0644, uid: 1000, gid: 1000, size: 5, mtime: 1700000100, data: []byte("host\n")},
		{name: "big", typ: '0', mode: 0644, uid: 0, gid: 0, size: 1500, mtime: 1700000200, data: big},
		{name: "sparse", typ: 'S', mode: 0644, uid: 0, gid: 0, size: 30, realsize: 120,
			oldgnu: []Fragment{{LogicalOff: 0, Length: 10}, {LogicalOff: 100, Length: 20}},
			data:   append(bytes.Repeat([]byte("A"), 10), bytes.Repeat([]byte("B"), 20)...)},
		{name: "etc/hostname-link", typ: '1', mode: 0644, link: "etc/hostname"},
		{name: "etc/link", typ: '2', mode: 0777, link: "hostname"},
	})
	data := t.TempDir()
	var refs []backup.ChunkRef
	for off := 0; off < len(arc); off += 1024 {
		end := off + 1024
		if end > len(arc) {
			end = len(arc)
		}
		refs = append(refs, writeChunk(t, data, "global", arc[off:end], false))
	}
	m := &Metrics{}
	stream, err := NewChunkStream(NewChunkStore(data), NewBlockCache(0, 0), refs, m)
	if err != nil {
		t.Fatal(err)
	}
	return arc, stream, refs, m
}

func findEntry(idx *MountIndex, path string) *IndexEntry {
	for i := range idx.Entries {
		if idx.Entries[i].Path == path {
			return &idx.Entries[i]
		}
	}
	return nil
}

func TestBuildFromScan(t *testing.T) {
	arc, stream, _, _ := testTar(t)
	idx, skipped, err := buildFromScan(stream, "sys", "testset", "snap1", "lv-root.tar.gz", "cas:"+shaOf(arc), int64(len(arc)), "test-manifest")
	if err != nil {
		t.Fatal(err)
	}
	if skipped != 0 {
		t.Fatalf("skipped = %d, want 0", skipped)
	}
	if len(idx.Entries) != 6 {
		t.Fatalf("entries = %d, want 6", len(idx.Entries))
	}
	f := findEntry(idx, "etc/hostname")
	if f == nil || f.Type != "file" || f.Size != 5 || f.UID != 1000 || f.DataOff != 1024 {
		t.Fatalf("hostname entry = %+v", f)
	}
	big := findEntry(idx, "big")
	if big == nil || big.Size != 1500 || big.DataOff != 2048 {
		t.Fatalf("big entry = %+v", big)
	}
	sp := findEntry(idx, "sparse")
	if sp == nil || sp.Size != 120 || sp.Stored != 30 || len(sp.Fragments) != 2 || sp.DataOff != 4096 {
		t.Fatalf("sparse entry = %+v", sp)
	}
	hl := findEntry(idx, "etc/hostname-link")
	if hl == nil || hl.Type != "hardlink" || hl.Link != "etc/hostname" {
		t.Fatalf("hardlink entry = %+v", hl)
	}
	sy := findEntry(idx, "etc/link")
	if sy == nil || sy.Type != "symlink" || sy.Link != "hostname" {
		t.Fatalf("symlink entry = %+v", sy)
	}
}

func TestBuildFromScanThenRead(t *testing.T) {
	arc, stream, _, m := testTar(t)
	idx, _, err := buildFromScan(stream, "sys", "testset", "snap1", "lv-root.tar.gz", "cas:"+shaOf(arc), int64(len(arc)), "test-manifest")
	if err != nil {
		t.Fatal(err)
	}
	nextIno := uint64(2)
	root, err := BuildVolumeTree(idx, func(ie *IndexEntry) (FileContent, error) {
		return NewCasContent(stream, ie.DataOff, ie.Fragments, ie.Size, m), nil
	}, &nextIno)
	if err != nil {
		t.Fatal(err)
	}
	// Cross-chunk read of the 1500-byte file (chunks are
	// 1024 bytes; the file spans two).
	big := root.Children["big"]
	if big == nil {
		t.Fatal("big node missing")
	}
	buf := make([]byte, 1500)
	if n, err := big.Content.ReadAt(buf, 0); err != nil || n != 1500 {
		t.Fatalf("big read = %d, err %v", n, err)
	}
	for i := range buf {
		if buf[i] != byte(i%251) {
			t.Fatalf("big byte %d = %d", i, buf[i])
		}
	}
	// Sparse: data, hole, data.
	sp := root.Children["sparse"]
	if sp == nil {
		t.Fatal("sparse node missing")
	}
	buf = make([]byte, 120)
	if n, err := sp.Content.ReadAt(buf, 0); err != nil || n != 120 {
		t.Fatalf("sparse read = %d, err %v", n, err)
	}
	if string(buf[:10]) != "AAAAAAAAAA" || string(buf[100:]) != "BBBBBBBBBBBBBBBBBBBB" {
		t.Fatalf("sparse data wrong: %q %q", buf[:10], buf[100:])
	}
	for i := 10; i < 100; i++ {
		if buf[i] != 0 {
			t.Fatalf("sparse hole byte %d = %d, want 0", i, buf[i])
		}
	}
	// Hardlink shares the target's inode and content.
	etc := root.Children["etc"]
	if etc == nil {
		t.Fatal("etc node missing")
	}
	orig := etc.Children["hostname"]
	link := etc.Children["hostname-link"]
	if orig == nil || link == nil {
		t.Fatalf("hardlink nodes missing: %+v", etc.Children)
	}
	if orig.Inode != link.Inode {
		t.Fatalf("hardlink inode %d != target %d", link.Inode, orig.Inode)
	}
	buf = make([]byte, 5)
	if n, err := link.Content.ReadAt(buf, 0); err != nil || n != 5 || string(buf) != "host\n" {
		t.Fatalf("hardlink read = %q (%d), err %v", buf, n, err)
	}
	// Symlink target is verbatim.
	if etc.Children["link"].Entry.Link != "hostname" {
		t.Fatalf("symlink target = %q", etc.Children["link"].Entry.Link)
	}
}

func TestBuildFromCatalog(t *testing.T) {
	arc, stream, _, _ := testTar(t)
	cat := &backup.Catalog{
		Version: backup.CatalogVersion, Payload: "lv-root.tar.gz",
		PayloadFP: "cas:" + shaOf(arc), PayloadSize: int64(len(arc)),
		Entries: []backup.CatalogEntry{
			{Path: "etc", Type: "dir", Size: 0, Mode: 0755, Mtime: 1700000000, Off: 0, Seq: 0},
			{Path: "etc/hostname", Type: "file", Size: 5, Mode: 0644, Mtime: 1700000100, Off: 512, Seq: 1},
			{Path: "big", Type: "file", Size: 1500, Mode: 0644, Mtime: 1700000200, Off: 1536, Seq: 2},
			{Path: "sparse", Type: "file", Size: 120, Mode: 0644, Off: 3584, Seq: 3},
			{Path: "etc/hostname-link", Type: "hardlink", Size: 0, Mode: 0644, Link: "etc/hostname", Off: 4608, Seq: 4},
			{Path: "etc/link", Type: "symlink", Size: 0, Mode: 0777, Link: "hostname", Off: 5120, Seq: 5},
		},
	}
	idx, skipped, err := buildFromCatalog(cat, stream, "sys", "testset", "snap1", "lv-root.tar.gz", "cas:"+shaOf(arc), int64(len(arc)), "test-manifest")
	if err != nil {
		t.Fatal(err)
	}
	if skipped != 0 {
		t.Fatalf("skipped = %d, want 0", skipped)
	}
	// The fast path must recover DataOff, uid, and sparse
	// fragments that the catalog never stored.
	f := findEntry(idx, "etc/hostname")
	if f == nil || f.DataOff != 1024 || f.UID != 1000 {
		t.Fatalf("catalog hostname = %+v", f)
	}
	sp := findEntry(idx, "sparse")
	if sp == nil || sp.DataOff != 4096 || len(sp.Fragments) != 2 || sp.Size != 120 {
		t.Fatalf("catalog sparse = %+v", sp)
	}
	// A tampered catalog (wrong size) is unreliable, not
	// silently trusted.
	cat.Entries[1].Size = 6
	if _, _, err := buildFromCatalog(cat, stream, "sys", "testset", "snap1", "lv-root.tar.gz", "cas:"+shaOf(arc), int64(len(arc)), "test-manifest"); err == nil {
		t.Fatal("tampered catalog: want error")
	}
}

// TestBuildFromCatalogSparse10 proves the catalog fast path
// shares the D-10.1 fix: buildFromCatalog parses each entry at
// its catalog offset through parseEntryAt (the same resolve()
// as the full scan), so a pax sparse 1.0 entry must yield the
// same fragments and DataOff here as in a scan. This answers
// the 1.9.0-catalog question at the code level: the catalog
// path and the scan path run identical sparse code, so the
// fix covers both (a live 1.9.0 catalog set mount remains
// unverified: no such set exists on the resident).
func TestBuildFromCatalogSparse10(t *testing.T) {
	fragData := append(bytes.Repeat([]byte("p"), 512), bytes.Repeat([]byte("q"), 512)...)
	arc := buildArchive([]rawEntry{
		{name: "GNUSparseFile.7/sparse10", typ: '0', mode: 0644, data: fragData, paxRecs: []paxRec{
			{"GNU.sparse.major", "1"},
			{"GNU.sparse.minor", "0"},
			{"GNU.sparse.name", "etc/sparse10"},
			{"GNU.sparse.realsize", "16384"},
		}, sparse10Map: []int64{3, 0, 512, 8192, 512, 16384, 0}},
	})
	// Chunk the archive like testTar does (1024-byte chunks).
	data := t.TempDir()
	var refs []backup.ChunkRef
	for off := 0; off < len(arc); off += 1024 {
		end := off + 1024
		if end > len(arc) {
			end = len(arc)
		}
		refs = append(refs, writeChunk(t, data, "global", arc[off:end], false))
	}
	m := &Metrics{}
	stream, err := NewChunkStream(NewChunkStore(data), NewBlockCache(0, 0), refs, m)
	if err != nil {
		t.Fatal(err)
	}
	// Chain layout: 'x' @0, 'x' data @512, real header @1024,
	// map @1536 (1 block), fragments @2048.
	cat := &backup.Catalog{
		Version: backup.CatalogVersion, Payload: "lv-root.tar.gz",
		PayloadFP: "cas:" + shaOf(arc), PayloadSize: int64(len(arc)),
		Entries: []backup.CatalogEntry{
			{Path: "etc/sparse10", Type: "file", Size: 16384, Mode: 0644, Mtime: 1700000000, Off: 0, Seq: 0},
		},
	}
	idx, _, err := buildFromCatalog(cat, stream, "sys", "testset", "snap1", "lv-root.tar.gz", "cas:"+shaOf(arc), int64(len(arc)), "test-manifest")
	if err != nil {
		t.Fatal(err)
	}
	f := findEntry(idx, "etc/sparse10")
	if f == nil || f.Size != 16384 || f.Stored != 1024 || f.DataOff != 2048 || len(f.Fragments) != 2 {
		t.Fatalf("catalog sparse 1.0 = %+v", f)
	}
	if f.Fragments[1].LogicalOff != 8192 || f.Fragments[1].StoredOff != 512 || f.Fragments[1].Length != 512 {
		t.Fatalf("catalog sparse 1.0 fragments = %+v", f.Fragments)
	}
}

func TestSidecarRoundTrip(t *testing.T) {
	_, stream, _, _ := testTar(t)
	idx, _, err := buildFromScan(stream, "sys", "testset", "snap1", "lv-root.tar.gz", "cas:x", 100, "man-sha")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "lv-root.tar.gz.mount.json")
	if err := writeSidecar(path, idx); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadSidecar(path, "sys", "testset", "snap1", "lv-root.tar.gz", "cas:x", 100, "man-sha")
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Entries) != len(idx.Entries) {
		t.Fatalf("sidecar entries = %d, want %d", len(loaded.Entries), len(idx.Entries))
	}
	// A binding mismatch (different manifest) must not load.
	if _, err := loadSidecar(path, "sys", "testset", "snap1", "lv-root.tar.gz", "cas:x", 100, "other-manifest"); err == nil {
		t.Fatal("binding mismatch: want error")
	}
}

func TestBuildFromFileEntries(t *testing.T) {
	data := t.TempDir()
	r1 := writeChunk(t, data, "global", []byte("hello"), false)
	m := &backup.FilesetManifest{
		Format: 2, Name: "fs1",
		Files: []backup.FileEntry{
			{Path: "/etc/motd", Type: "file", Size: 5, Mode: 0644, Mtime: 1700000000, UID: 0, GID: 0, Chunks: []backup.ChunkRef{r1}},
			{Path: "/etc/", Type: "dir", Mode: 0755},
			{Path: "/etc/link", Type: "symlink", Mode: 0777, Link: "motd"},
		},
	}
	idx := buildFromFileEntries(m, "man-sha")
	if len(idx.Entries) != 3 {
		t.Fatalf("entries = %d, want 3", len(idx.Entries))
	}
	f := findEntry(idx, "etc/motd")
	if f == nil || f.Type != "file" || len(f.Chunks) != 1 || f.Chunks[0].Hash != r1.Hash {
		t.Fatalf("file entry = %+v", f)
	}
	// Absolute paths are stripped to volume-relative paths.
	if findEntry(idx, "/etc/motd") != nil {
		t.Fatal("leading slash not stripped")
	}
	// The file-package view reads through the chunk store.
	nextIno := uint64(2)
	root, err := BuildVolumeTree(idx, func(ie *IndexEntry) (FileContent, error) {
		return NewFsContent(NewChunkStore(data), NewBlockCache(0, 0), ie.Chunks, ie.Size, &Metrics{}), nil
	}, &nextIno)
	if err != nil {
		t.Fatal(err)
	}
	node := root.Children["etc"].Children["motd"]
	buf := make([]byte, 5)
	if n, err := node.Content.ReadAt(buf, 0); err != nil || n != 5 || string(buf) != "hello" {
		t.Fatalf("fs read = %q (%d), err %v", buf, n, err)
	}
}
