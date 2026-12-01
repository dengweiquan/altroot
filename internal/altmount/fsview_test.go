package altmount

import (
	"io"
	"testing"
)

type memContent struct {
	data []byte
}

func (m *memContent) Size() int64 { return int64(len(m.data)) }

func (m *memContent) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= int64(len(m.data)) {
		return 0, io.EOF
	}
	return copy(p, m.data[off:]), nil
}

func treeFrom(t *testing.T, entries []IndexEntry) *Node {
	t.Helper()
	idx := &MountIndex{Version: MountIndexVersion, Entries: entries}
	nextIno := uint64(2)
	root, err := BuildVolumeTree(idx, func(ie *IndexEntry) (FileContent, error) {
		if ie.Type == "file" {
			return &memContent{data: []byte("content-of-" + ie.Path)}, nil
		}
		return nil, nil
	}, &nextIno)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func TestTreeLastWins(t *testing.T) {
	// Two files at the same path: the later one wins, and
	// its attributes (mode) are the visible ones.
	root := treeFrom(t, []IndexEntry{
		{Path: "a", Type: "file", Size: 1, Mode: 0644, Seq: 0},
		{Path: "a", Type: "file", Size: 2, Mode: 0600, Seq: 1},
	})
	n := root.Children["a"]
	if n == nil || n.Attr.Mode != 0600 || n.Entry.Size != 2 {
		t.Fatalf("last-wins node = %+v", n)
	}
	// A file shadowing a directory drops the whole subtree.
	root = treeFrom(t, []IndexEntry{
		{Path: "d", Type: "dir", Mode: 0755, Seq: 0},
		{Path: "d/inner", Type: "file", Size: 1, Mode: 0644, Seq: 1},
		{Path: "d", Type: "file", Size: 3, Mode: 0644, Seq: 2},
	})
	n = root.Children["d"]
	if n == nil || n.IsDir() || len(n.Children) != 0 {
		t.Fatalf("file-over-dir node = %+v", n)
	}
	// A directory over a directory merges: children kept,
	// attributes refreshed.
	root = treeFrom(t, []IndexEntry{
		{Path: "d", Type: "dir", Mode: 0755, Seq: 0},
		{Path: "d/inner", Type: "file", Size: 1, Mode: 0644, Seq: 1},
		{Path: "d", Type: "dir", Mode: 0700, Seq: 2},
	})
	n = root.Children["d"]
	if n == nil || !n.IsDir() || n.Children["inner"] == nil || n.Attr.Mode != 0700 {
		t.Fatalf("dir-over-dir node = %+v", n)
	}
}

func TestTreeHardlinkCapture(t *testing.T) {
	// The link captures the target node at link time: a
	// later shadowing of the target must not change what
	// the link shows.
	root := treeFrom(t, []IndexEntry{
		{Path: "orig", Type: "file", Size: 1, Mode: 0644, Seq: 0},
		{Path: "link", Type: "hardlink", Link: "orig", Seq: 1},
		{Path: "orig", Type: "file", Size: 2, Mode: 0600, Seq: 2},
	})
	orig := root.Children["orig"]
	link := root.Children["link"]
	if orig == nil || link == nil {
		t.Fatal("nodes missing")
	}
	if link.Inode == orig.Inode {
		t.Fatalf("link inode %d equals shadowed target %d; must keep the original inode", link.Inode, orig.Inode)
	}
	if link.Attr.Mode != 0644 {
		t.Fatalf("link mode = %o, want 0644 (original)", link.Attr.Mode)
	}
	// Dangling links and links to directories are build
	// errors, matching browse's strictness.
	idx := &MountIndex{Version: MountIndexVersion, Entries: []IndexEntry{
		{Path: "dangling", Type: "hardlink", Link: "nope", Seq: 0},
	}}
	nextIno := uint64(2)
	if _, err := BuildVolumeTree(idx, func(*IndexEntry) (FileContent, error) { return nil, nil }, &nextIno); err == nil {
		t.Fatal("dangling hardlink: want error")
	}
	idx = &MountIndex{Version: MountIndexVersion, Entries: []IndexEntry{
		{Path: "d", Type: "dir", Mode: 0755, Seq: 0},
		{Path: "linkdir", Type: "hardlink", Link: "d", Seq: 1},
	}}
	if _, err := BuildVolumeTree(idx, func(*IndexEntry) (FileContent, error) { return nil, nil }, &nextIno); err == nil {
		t.Fatal("hardlink to dir: want error")
	}
}

func TestTreeSyntheticDirs(t *testing.T) {
	root := treeFrom(t, []IndexEntry{
		{Path: "a/b/c", Type: "file", Size: 1, Mode: 0644, Seq: 0},
	})
	a := root.Children["a"]
	if a == nil || !a.Synth || a.Attr.Mode != 0755 || a.Attr.UID != 0 || a.Attr.Mtime != 0 {
		t.Fatalf("synthetic dir a = %+v", a)
	}
	b := a.Children["b"]
	if b == nil || !b.Synth {
		t.Fatalf("synthetic dir b = %+v", b)
	}
	if b.Children["c"] == nil {
		t.Fatal("file c missing under synthetic dirs")
	}
	// Same content, distinct inodes: content dedup never
	// merges identities.
	root = treeFrom(t, []IndexEntry{
		{Path: "x", Type: "file", Size: 1, Mode: 0644, Seq: 0},
		{Path: "y", Type: "file", Size: 1, Mode: 0644, Seq: 1},
	})
	if root.Children["x"].Inode == root.Children["y"].Inode {
		t.Fatal("distinct files share an inode")
	}
}
