package altmount

// The FUSE filesystem: a static read-only tree over mount
// indexes, served with hanwen/go-fuse/v2 in strict direct
// mount mode (no libfuse.so, no fusermount helper — the
// property P0 validated).
//
// Mount flags are ro,nodev,nosuid,noexec (kernel-enforced:
// modification attempts never reach userspace), and
// allow_other is never enabled, so only the mounting user
// can see the mount. Special files are visible with their
// type and device numbers but open with ENXIO: a backup
// holds no live device, and a fifo has no writer coming.
// Symlinks resolve to their verbatim targets. Extended
// attributes and ACLs are not surfaced (the mount is not a
// metadata-complete restore — see the man page); getattr
// reports mtime from the archive and atime/ctime as mtime,
// because the archive preserves mtime only.
//
// Pin release discipline lives with the caller: the server
// must be Wait()ed for (the FUSE session's true end — a
// lazy unmount detaches the mountpoint but keeps the session
// alive until the last reference drops) and every in-flight
// read drained before the pin file is removed.

import (
	"context"
	"io"
	"sort"
	"sync/atomic"
	"syscall"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
)

// fuseFS is the mounted filesystem's shared state.
type fuseFS struct {
	root     *Node
	metrics  *Metrics
	inflight int64 // reads in progress (pin release waits for 0)
	logf     func(string, ...any)
}

func (f *fuseFS) trackReadStart() { atomic.AddInt64(&f.inflight, 1) }
func (f *fuseFS) trackReadEnd()   { atomic.AddInt64(&f.inflight, -1) }
func (f *fuseFS) InflightCount() int64 {
	return atomic.LoadInt64(&f.inflight)
}

// fullMode renders an index entry's mode with type bits.
func fullMode(n *Node) uint32 {
	perms := uint32(0)
	if n.Attr != nil {
		perms = n.Attr.Mode & 0o7777
	}
	switch {
	case n.IsDir():
		return syscall.S_IFDIR | perms
	case n.Attr != nil && n.Attr.Type == "symlink":
		return syscall.S_IFLNK | perms
	case n.Attr != nil && n.Attr.Type == "char":
		return syscall.S_IFCHR | perms
	case n.Attr != nil && n.Attr.Type == "block":
		return syscall.S_IFBLK | perms
	case n.Attr != nil && n.Attr.Type == "fifo":
		return syscall.S_IFIFO | perms
	default:
		return syscall.S_IFREG | perms
	}
}

// makedev encodes a Linux device number (the common case —
// majors/minors under 256, as found in backups).
func makedev(major, minor int64) uint32 {
	return uint32((major << 8) | minor)
}

// fuseNode adapts a tree Node to go-fuse.
type fuseNode struct {
	fs.Inode
	f *fuseFS
	n *Node
}

var (
	_ fs.NodeGetattrer  = (*fuseNode)(nil)
	_ fs.NodeLookuper   = (*fuseNode)(nil)
	_ fs.NodeReaddirer  = (*fuseNode)(nil)
	_ fs.NodeOpener     = (*fuseNode)(nil)
	_ fs.NodeReader     = (*fuseNode)(nil)
	_ fs.NodeReadlinker = (*fuseNode)(nil)
)

func (n *fuseNode) Getattr(ctx context.Context, fh fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	fillAttr(&out.Attr, n.n)
	return 0
}

// storedBytes returns a CAS file's stored byte count.
func (c *casContent) storedBytes() int64 {
	if len(c.frags) == 0 {
		return c.size
	}
	var total int64
	for _, f := range c.frags {
		total += f.Length
	}
	return total
}

func (n *fuseNode) Lookup(ctx context.Context, name string, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	ch, ok := n.n.Children[name]
	if !ok {
		return nil, syscall.ENOENT
	}
	// Skip "." and "..": go-fuse never asks for them, but
	// refuse explicitly rather than serving the parent.
	if name == "." || name == ".." {
		return nil, syscall.ENOENT
	}
	child := n.NewInode(ctx, &fuseNode{f: n.f, n: ch}, fs.StableAttr{Mode: fullMode(ch), Ino: ch.Inode})
	fillAttr(&out.Attr, ch)
	return child, 0
}

// fillAttr fills a fuse Attr from a tree node (shared by
// Getattr and Lookup's entry attributes).
func fillAttr(out *fuse.Attr, nd *Node) {
	out.Mode = fullMode(nd)
	out.Nlink = nd.Nlink
	if nd.Attr != nil {
		out.Uid = uint32(nd.Attr.UID)
		out.Gid = uint32(nd.Attr.GID)
		out.Mtime = uint64(nd.Attr.Mtime)
		out.Atime = out.Mtime
		out.Ctime = out.Mtime
	}
	switch {
	case nd.IsDir():
		out.Size = 4096
	case nd.Attr != nil && nd.Attr.Type == "symlink":
		out.Size = uint64(len(nd.Attr.Link))
	case nd.Attr != nil && nd.Attr.Type == "file":
		out.Size = uint64(nd.Attr.Size)
		stored := nd.Attr.Size
		if nd.Content != nil {
			if cc, ok := nd.Content.(*casContent); ok {
				stored = cc.storedBytes()
			}
		}
		out.Blocks = uint64((stored + 511) / 512)
	case nd.Attr != nil && (nd.Attr.Type == "char" || nd.Attr.Type == "block"):
		out.Rdev = makedev(nd.Attr.DevMajor, nd.Attr.DevMinor)
	}
}

func (n *fuseNode) Readdir(ctx context.Context) (fs.DirStream, syscall.Errno) {
	names := make([]string, 0, len(n.n.Children))
	for name := range n.n.Children {
		names = append(names, name)
	}
	sort.Strings(names)
	entries := make([]fuse.DirEntry, 0, len(names))
	for _, name := range names {
		ch := n.n.Children[name]
		entries = append(entries, fuse.DirEntry{
			Mode: fullMode(ch), Name: name, Ino: ch.Inode,
		})
	}
	return fs.NewListDirStream(entries), 0
}

func (n *fuseNode) Open(ctx context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	// Write intent never reaches here (the mount is ro), but
	// refuse it explicitly all the same.
	if flags&syscall.O_ACCMODE != syscall.O_RDONLY {
		return nil, 0, syscall.EROFS
	}
	// Special files have no live device or writer behind
	// them. On Linux the kernel itself mediates these
	// opens before the daemon is consulted (device opens
	// are refused with EACCES; fifo opens follow normal
	// pipe semantics and may wait for a writer), so the
	// ENXIO below is a second layer, reached only where
	// the kernel ever consults the daemon.
	if n.n.Attr != nil {
		switch n.n.Attr.Type {
		case "char", "block", "fifo":
			return nil, 0, syscall.ENXIO
		}
	}
	// Nil handle: reads dispatch to this node's Read.
	return nil, 0, 0
}

func (n *fuseNode) Read(ctx context.Context, fh fs.FileHandle, dest []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	if n.n.Content == nil {
		// Not a readable file (dir, symlink, special): the
		// kernel normally never reads these; refuse plainly.
		return nil, syscall.EINVAL
	}
	n.f.trackReadStart()
	defer n.f.trackReadEnd()
	m, err := n.n.Content.ReadAt(dest, off)
	if err == io.EOF {
		// Clean end of file, not a failure: the kernel
		// forwards at-EOF reads for large (notably sparse)
		// files, and answering EIO makes every
		// read-to-completion tool (sha256sum, cp) report
		// a spurious error after all bytes were delivered
		// correctly (2026-10-26 EL7 sparse leg).
		return fuse.ReadResultData(dest[:m]), 0
	}
	if err != nil {
		n.f.logf("读 %q（偏移 %d）失败: %v", n.n.Path, off, err)
		return nil, syscall.EIO
	}
	return fuse.ReadResultData(dest[:m]), 0
}

func (n *fuseNode) Readlink(ctx context.Context) ([]byte, syscall.Errno) {
	if n.n.Attr == nil || n.n.Attr.Type != "symlink" {
		return nil, syscall.EINVAL
	}
	return []byte(n.n.Attr.Link), 0
}

// assembleMountRoot builds the mount root from volume trees:
// whole-set mounts get one subdir per volume; a single-volume
// mount puts the volume's tree directly under the root.
// Volume tree roots are discarded (their children re-parent);
// the mount root itself is a synthetic directory.
func AssembleMountRoot(volTrees map[string]*Node, single string) *Node {
	rootEntry := synthDirEntry("")
	root := &Node{
		Name: "", Path: "", Entry: rootEntry, Attr: rootEntry,
		Children: map[string]*Node{}, Inode: 1, Nlink: 2, Synth: true,
	}
	attach := func(parent *Node, tree *Node) {
		for name, ch := range tree.Children {
			ch.Parent = parent
			parent.Children[name] = ch
		}
	}
	if single != "" {
		attach(root, volTrees[single])
	} else {
		names := make([]string, 0, len(volTrees))
		for name := range volTrees {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			se := synthDirEntry(name)
			dir := &Node{
				Name: name, Path: name, Entry: se, Attr: se,
				Children: map[string]*Node{}, Parent: root,
				Inode: 0, Nlink: 2, Synth: true, // inode fixed below
			}
			attach(dir, volTrees[name])
			root.Children[name] = dir
		}
	}
	// Fix up link counts and placeholder inodes for the
	// synthetic container dirs (volume tree inodes already
	// came from the shared counter; container dirs take fresh
	// ones above the highest used inode).
	var maxIno uint64 = 1
	var walkMax func(n *Node)
	walkMax = func(n *Node) {
		if n.Inode > maxIno {
			maxIno = n.Inode
		}
		for _, ch := range n.Children {
			walkMax(ch)
		}
	}
	for _, ch := range root.Children {
		walkMax(ch)
	}
	next := maxIno + 1
	var fix func(n *Node)
	fix = func(n *Node) {
		if n.Synth && n.Inode == 0 {
			n.Inode = next
			next++
		}
		subdirs := 0
		for _, ch := range n.Children {
			if ch.IsDir() {
				subdirs++
			}
		}
		if n.IsDir() {
			n.Nlink = uint32(2 + subdirs)
		}
		for _, ch := range n.Children {
			fix(ch)
		}
	}
	fix(root)
	return root
}

// Mount serves root at mountpoint in strict direct mode with
// ro,nodev,nosuid,noexec and no allow_other. It returns the
// server; the caller drives Unmount/Wait and the pin release.
func Mount(mountpoint string, root *Node, m *Metrics, logf func(string, ...any)) (*fuse.Server, *fuseFS, error) {
	f := &fuseFS{root: root, metrics: m, logf: logf}
	fn := &fuseNode{f: f, n: root}
	opts := &fs.Options{
		MountOptions: fuse.MountOptions{
			DirectMountStrict: true,
			DirectMountFlags:  uintptr(syscall.MS_RDONLY | syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_NOEXEC),
			FsName:            "altmount",
		},
	}
	server, err := fs.Mount(mountpoint, fn, opts)
	if err != nil {
		return nil, nil, err
	}
	return server, f, nil
}
