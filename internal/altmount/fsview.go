package altmount

// The unified filesystem view: a tree built from a mount
// index (CAS volumes) or a file-set manifest (file packages),
// with one inode per file identity.
//
// Path conflicts follow the archive rule the catalog itself
// states — later entries shadow earlier ones (what a restore
// would produce). Concretely: processing entries in order,
// a new entry replaces any node already at its path, except
// dir-over-dir, which merges (children are kept, attributes
// come from the latest entry) — the same way tar extraction
// treats directories. Note this differs from the admin
// console's browse listing, which shows the FIRST entry for a
// duplicated path; the mount shows the state a restore would
// yield, and the difference is documented in the man page.
//
// Hardlinks come only from backup metadata (tar hardlink
// entries): every node in a hardlink group shares one inode
// number and one content object, captured at link time, so a
// later shadowing of the target path does not move the link
// (the old inode survives through the link, as on disk).
// Same-content deduplication never synthesizes an inode:
// two files with identical chunks are two inodes, because
// inode identity comes from tree nodes, never from content
// hashes. File packages have no hardlink records at all, so
// every file there is its own inode by construction.
//
// Attribute sources: explicit entries carry their tar header
// (or FileEntry) attributes; synthesized directories (archive
// paths without an explicit dir entry, and the per-volume
// container directories) are mode 0755, uid/gid 0, mtime 0 —
// synthetic values, documented here and in the man page, not
// silently borrowed from anywhere.

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/dengweiquan/altroot/internal/backup"
)

// FileContent is a file's readable byte range.
type FileContent interface {
	ReadAt(p []byte, off int64) (int, error)
	Size() int64
}

// NewCasContent returns the content reader for a CAS volume
// file: the shared tar stream, the entry's data offset and
// sparse fragments (nil for regular files).
func NewCasContent(stream *ChunkStream, dataOff int64, frags []Fragment, size int64, m *Metrics) FileContent {
	return &casContent{stream: stream, dataOff: dataOff, frags: frags, size: size, m: m}
}

// casContent reads a CAS volume file through the shared tar
// stream, mapping logical offsets to stored fragments (or
// zeros for sparse holes).
type casContent struct {
	stream  *ChunkStream
	dataOff int64
	frags   []Fragment // nil = regular file (single fragment)
	size    int64
	m       *Metrics
}

func (c *casContent) Size() int64 { return c.size }

// ReadAt serves exactly min(len(p), size-off) bytes or an
// error — never a short read dressed as success. Holes read
// as zeros (they are real sparse holes, not missing data);
// a fragment read that comes up short means the stream is
// corrupt and fails with an error, not zeros.
func (c *casContent) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, fmt.Errorf("读偏移为负: %d", off)
	}
	if off >= c.size {
		return 0, io.EOF
	}
	if want := int64(len(p)); off+want > c.size {
		p = p[:c.size-off]
	}
	if len(c.frags) == 0 {
		n, err := c.stream.ReadAt(p, c.dataOff+off)
		if err != nil && err != io.EOF {
			return 0, err
		}
		if n != len(p) {
			return 0, fmt.Errorf("卷流短读（要 %d，得 %d），数据损坏", len(p), n)
		}
		return n, nil
	}
	// Sparse: walk fragments and holes over [off, off+len(p)).
	n := 0
	end := off + int64(len(p))
	for n < len(p) {
		cur := off + int64(n)
		// Find the fragment covering cur, if any.
		i := sort.Search(len(c.frags), func(i int) bool {
			return c.frags[i].LogicalOff+c.frags[i].Length > cur
		})
		if i < len(c.frags) && c.frags[i].LogicalOff <= cur {
			f := c.frags[i]
			segEnd := f.LogicalOff + f.Length
			if segEnd > end {
				segEnd = end
			}
			segLen := segEnd - cur
			storedOff := c.dataOff + f.StoredOff + (cur - f.LogicalOff)
			m, err := c.stream.ReadAt(p[n:n+int(segLen)], storedOff)
			if err != nil && err != io.EOF {
				return 0, err
			}
			if m != int(segLen) {
				return 0, fmt.Errorf("卷流短读（要 %d，得 %d），数据损坏", segLen, m)
			}
			n += int(segLen)
			continue
		}
		// Hole: zeros up to the next fragment or the end.
		holeEnd := end
		if i < len(c.frags) && c.frags[i].LogicalOff < holeEnd {
			holeEnd = c.frags[i].LogicalOff
		}
		holeLen := holeEnd - cur
		for j := int64(0); j < holeLen; j++ {
			p[n+int(j)] = 0
		}
		atomic.AddInt64(&c.m.SparseHoleBytes, holeLen)
		n += int(holeLen)
	}
	return n, nil
}

// NewFsContent returns the content reader for a file-package
// file: its own chunk sequence, resolved lazily on first read.
func NewFsContent(store *ChunkStore, cache *BlockCache, chunks []backup.ChunkRef, size int64, m *Metrics) FileContent {
	return &fsContent{store: store, cache: cache, chunks: chunks, size: size, m: m}
}

// fsContent reads a file-package file through its chunk
// sequence. The ChunkStream is built lazily on first read so
// mounting a huge file set does not pay for every file's
// prefix sums up front.
type fsContent struct {
	store  *ChunkStore
	cache  *BlockCache
	chunks []backup.ChunkRef
	size   int64
	m      *Metrics

	mu       sync.Mutex
	stream   *ChunkStream
	built    bool
	buildErr error
}

func (c *fsContent) Size() int64 { return c.size }

func (c *fsContent) ReadAt(p []byte, off int64) (int, error) {
	c.mu.Lock()
	if !c.built {
		s, err := NewChunkStream(c.store, c.cache, c.chunks, c.m)
		if err != nil {
			c.buildErr = err
		} else {
			c.stream = s
		}
		c.built = true
	}
	s, err := c.stream, c.buildErr
	c.mu.Unlock()
	if err != nil {
		return 0, err
	}
	n, rerr := s.ReadAt(p, off)
	if rerr != nil && rerr != io.EOF {
		return 0, rerr
	}
	if n != len(p) && off+int64(n) < c.size {
		return 0, fmt.Errorf("文件流短读（要 %d，得 %d），数据损坏", len(p), n)
	}
	return n, nil
}

// Node is one tree node.
type Node struct {
	Name     string           // base name within the parent
	Path     string           // full path from the volume root ("" = root)
	Entry    *IndexEntry      // nil for synthesized dirs
	Attr     *IndexEntry      // attributes to report (hardlinks: the target's entry)
	Content  FileContent      // files only
	Children map[string]*Node // dirs only
	Parent   *Node
	Inode    uint64
	Nlink    uint32
	Synth    bool // synthesized directory (no archive entry)
}

func (n *Node) IsDir() bool {
	return n.Children != nil
}

// synthDirEntry returns the documented synthetic attributes
// for a directory with no archive entry.
func synthDirEntry(path string) *IndexEntry {
	return &IndexEntry{Path: path, Type: "dir", Mode: 0o755, UID: 0, GID: 0, Mtime: 0}
}

// treeBuilder accumulates a tree from index entries in order.
// nextIno is a shared counter across all volumes of one mount
// (the FUSE mount root itself always takes kernel inode 1, so
// volume trees allocate from 2 up and never collide).
type treeBuilder struct {
	root    *Node
	nextIno *uint64
	byPath  map[string]*Node // current visible node per path
}

func newTreeBuilder(nextIno *uint64) *treeBuilder {
	var local uint64 = 2
	if nextIno == nil {
		nextIno = &local
	}
	rootIno := *nextIno
	*nextIno++
	root := &Node{
		Name: "", Path: "", Entry: synthDirEntry(""),
		Attr: synthDirEntry(""), Children: map[string]*Node{},
		Inode: rootIno, Nlink: 2, Synth: true,
	}
	return &treeBuilder{root: root, nextIno: nextIno, byPath: map[string]*Node{"": root}}
}

// unregister removes a subtree's paths from byPath (used when
// a node is shadowed: its descendants stop being visible, so
// a later hardlink must not resolve to them).
func (b *treeBuilder) unregister(n *Node) {
	delete(b.byPath, n.Path)
	for _, ch := range n.Children {
		b.unregister(ch)
	}
}

// lookup finds the current visible node for a path, or nil.
func (b *treeBuilder) lookup(path string) *Node {
	return b.byPath[path]
}

// ensureParent walks/creates intermediate directories for
// path, returning the parent node. Missing ancestors are
// synthesized (documented synthetic attributes).
func (b *treeBuilder) ensureParent(path string) (*Node, string, error) {
	slash := strings.LastIndex(path, "/")
	var dir, base string
	if slash < 0 {
		dir, base = "", path
	} else {
		dir, base = path[:slash], path[slash+1:]
	}
	cur := b.root
	if dir != "" {
		parts := strings.Split(dir, "/")
		acc := ""
		for _, part := range parts {
			if acc == "" {
				acc = part
			} else {
				acc += "/" + part
			}
			next := cur.Children[part]
			if next == nil {
				se := synthDirEntry(acc)
				next = &Node{
					Name: part, Path: acc, Entry: se, Attr: se,
					Children: map[string]*Node{}, Parent: cur,
					Inode: *b.nextIno, Nlink: 2, Synth: true,
				}
				*b.nextIno++
				cur.Children[part] = next
				b.byPath[acc] = next
			} else if !next.IsDir() {
				return nil, "", fmt.Errorf("路径 %q 的父级 %q 不是目录", path, acc)
			}
			cur = next
		}
	}
	return cur, base, nil
}

// add inserts one index entry, applying last-wins shadowing
// and hardlink sharing.
func (b *treeBuilder) add(ie *IndexEntry, content FileContent) error {
	parent, base, err := b.ensureParent(ie.Path)
	if err != nil {
		return err
	}
	// Hardlinks share the target's node identity.
	if ie.Type == "hardlink" {
		target := b.lookup(ie.Link)
		if target == nil {
			return fmt.Errorf("硬链接 %q 的目标 %q 不存在", ie.Path, ie.Link)
		}
		if target.IsDir() {
			return fmt.Errorf("硬链接 %q 的目标 %q 是目录", ie.Path, ie.Link)
		}
		if target.Content == nil {
			return fmt.Errorf("硬链接 %q 的目标 %q 不是文件", ie.Path, ie.Link)
		}
		node := &Node{
			Name: base, Path: ie.Path, Entry: ie,
			Attr: target.Attr, Content: target.Content,
			Parent: parent, Inode: target.Inode,
		}
		if old := parent.Children[base]; old != nil {
			b.unregister(old)
		}
		parent.Children[base] = node
		b.byPath[ie.Path] = node
		return nil
	}

	// Dir-over-dir merges (children kept, attrs from latest).
	if ie.Type == "dir" {
		if old := parent.Children[base]; old != nil && old.IsDir() {
			old.Entry = ie
			old.Attr = ie
			old.Synth = false
			b.byPath[ie.Path] = old
			return nil
		}
	}
	// Everything else replaces whatever was there.
	if old := parent.Children[base]; old != nil {
		b.unregister(old)
	}
	node := &Node{
		Name: base, Path: ie.Path, Entry: ie, Attr: ie,
		Parent: parent, Inode: *b.nextIno,
	}
	*b.nextIno++
	if ie.Type == "dir" {
		node.Children = map[string]*Node{}
		node.Nlink = 2
	} else if ie.Type == "file" {
		node.Content = content
	}
	parent.Children[base] = node
	b.byPath[ie.Path] = node
	return nil
}

// finish computes link counts: files count their inode
// occurrences (hardlink group size); dirs get 2 + subdirs.
func (b *treeBuilder) finish() {
	occ := map[uint64]int{}
	var walk func(n *Node)
	walk = func(n *Node) {
		if n.IsDir() {
			subdirs := 0
			for _, ch := range n.Children {
				if ch.IsDir() {
					subdirs++
				}
			}
			n.Nlink = uint32(2 + subdirs)
			for _, ch := range n.Children {
				walk(ch)
			}
		} else {
			occ[n.Inode]++
		}
	}
	walk(b.root)
	var apply func(n *Node)
	apply = func(n *Node) {
		if !n.IsDir() {
			n.Nlink = uint32(occ[n.Inode])
		}
		for _, ch := range n.Children {
			apply(ch)
		}
	}
	apply(b.root)
}

// buildVolumeTree builds the tree for one volume's index.
// contentFor maps an index entry to its file content (CAS
// entries share one tar stream; file-package entries carry
// their own chunks). nextIno is the mount-wide inode counter.
func BuildVolumeTree(idx *MountIndex, contentFor func(*IndexEntry) (FileContent, error), nextIno *uint64) (*Node, error) {
	b := newTreeBuilder(nextIno)
	for i := range idx.Entries {
		ie := &idx.Entries[i]
		var content FileContent
		if ie.Type == "file" {
			c, err := contentFor(ie)
			if err != nil {
				return nil, fmt.Errorf("条目 %q 内容准备失败: %v", ie.Path, err)
			}
			content = c
		}
		if err := b.add(ie, content); err != nil {
			return nil, err
		}
	}
	b.finish()
	return b.root, nil
}
