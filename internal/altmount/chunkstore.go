// Package altmount implements the read-only mount engine for
// altserver backup sets: it turns a set snapshot's manifests
// and content-addressed chunks into a FUSE filesystem, without
// ever restoring a volume. Reads are positioned (ReadAt) over
// chunk sequences, verified per chunk, and bounded in memory.
package altmount

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/dengweiquan/altroot/internal/backup"
	"github.com/dengweiquan/altroot/internal/chunk"
)

// DefaultCacheBytes bounds the decompressed block cache: 64 MiB
// is ~32 maximum-size (2 MiB) chunks. Memory for reads is
// therefore bounded by the cache budget plus one chunk in
// flight per concurrent fetch, never by the volume or file
// size — a tail read of a huge file only ever touches the
// blocks covering the requested range.
const DefaultCacheBytes = 64 << 20

// DefaultFetchConcurrency bounds parallel chunk fetches
// (file opens + gzip decompression + hashing). File descriptors
// are never held across fetches: each fetch opens, reads and
// closes exactly one chunk file, so live FDs stay within this
// bound plus a small margin.
const DefaultFetchConcurrency = 8

// Metrics counts read-path activity for one mount. They are
// logged at unmount so an operator can see whether reads were
// cache-friendly and how much data actually moved.
type Metrics struct {
	ChunkHits         int64 // chunk served from cache
	ChunkMisses       int64 // chunk fetched from disk
	ChunkDecompressed int64 // fetched chunks that needed gunzip
	StoredBytesRead   int64 // bytes read from chunk files
	RawBytesServed    int64 // verified raw bytes handed to readers
	ReadOps           int64 // ReadAt calls on chunk streams
	ReadBytes         int64 // bytes served by ReadAt calls
	ReadErrors        int64 // ReadAt calls that failed
	SparseHoleBytes   int64 // zero bytes served for sparse holes
}

// String renders the counters in one log line.
func (m *Metrics) String() string {
	return fmt.Sprintf("块缓存命中 %d，未命中 %d，解压 %d，存储读 %d 字节，原始服务 %d 字节，读操作 %d（%d 字节），读失败 %d，稀疏空洞 %d 字节",
		atomic.LoadInt64(&m.ChunkHits), atomic.LoadInt64(&m.ChunkMisses),
		atomic.LoadInt64(&m.ChunkDecompressed), atomic.LoadInt64(&m.StoredBytesRead),
		atomic.LoadInt64(&m.RawBytesServed), atomic.LoadInt64(&m.ReadOps),
		atomic.LoadInt64(&m.ReadBytes), atomic.LoadInt64(&m.ReadErrors),
		atomic.LoadInt64(&m.SparseHoleBytes))
}

// ChunkStore locates and verifies chunks in a server data
// directory. It takes the super view: a chunk is content
// addressed, so whichever pool holds a hash-verified copy is
// the right one, and pool choice never affects content.
type ChunkStore struct {
	data string

	mu    sync.Mutex
	pools []string // pool dir names, scanned lazily
}

// NewChunkStore returns a store rooted at a server data dir.
func NewChunkStore(data string) *ChunkStore {
	return &ChunkStore{data: data}
}

// scanPools (re)lists the pool directories under chunks/.
func (s *ChunkStore) scanPools() []string {
	entries, err := os.ReadDir(filepath.Join(s.data, "chunks"))
	if err != nil {
		return nil
	}
	var pools []string
	for _, e := range entries {
		if e.IsDir() {
			pools = append(pools, e.Name())
		}
	}
	sort.Strings(pools)
	return pools
}

// locate returns one chunk's stored file path, or "" when no
// pool holds it. The pool list is cached and rescanned once
// on a miss, so a pool created mid-mount is still found.
func (s *ChunkStore) locate(hash string) string {
	s.mu.Lock()
	pools := s.pools
	s.mu.Unlock()
	if pools == nil {
		pools = s.scanPools()
		s.mu.Lock()
		s.pools = pools
		s.mu.Unlock()
	}
	for _, pool := range pools {
		p := filepath.Join(s.data, "chunks", pool, hash[:2], hash)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	// Miss: rescan once in case a pool appeared mid-mount.
	pools = s.scanPools()
	s.mu.Lock()
	s.pools = pools
	s.mu.Unlock()
	for _, pool := range pools {
		p := filepath.Join(s.data, "chunks", pool, hash[:2], hash)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// decodeChunk verifies a stored chunk body against its address,
// mirroring the server's decodeChunk exactly: gunzip when the
// reference says so, bound the raw size, and require the
// SHA-256 of the raw bytes to equal the address. Any failure
// is a hard error — never a partial or zero-filled chunk.
func decodeChunk(stored []byte, ref backup.ChunkRef) ([]byte, error) {
	raw := stored
	if ref.Compressed {
		gz, err := gzip.NewReader(bytes.NewReader(stored))
		if err != nil {
			return nil, fmt.Errorf("块 %s 解压失败: %v", ref.Hash[:12], err)
		}
		raw, err = io.ReadAll(io.LimitReader(gz, chunk.MaxSize+1))
		if err != nil {
			return nil, fmt.Errorf("块 %s 解压失败: %v", ref.Hash[:12], err)
		}
		if err := gz.Close(); err != nil {
			return nil, fmt.Errorf("块 %s 解压失败: %v", ref.Hash[:12], err)
		}
	}
	if len(raw) == 0 || len(raw) > chunk.MaxSize {
		return nil, fmt.Errorf("块 %s 大小不合法: %d", ref.Hash[:12], len(raw))
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != ref.Hash {
		return nil, fmt.Errorf("块 %s 哈希不符（内容与地址不一致）", ref.Hash[:12])
	}
	if len(raw) != ref.Size {
		return nil, fmt.Errorf("块 %s 大小不符（清单 %d，实际 %d）", ref.Hash[:12], ref.Size, len(raw))
	}
	return raw, nil
}

// fetch reads and verifies one chunk, bypassing the cache.
// It is the only place that touches chunk files.
func (s *ChunkStore) fetch(ref backup.ChunkRef, m *Metrics) ([]byte, error) {
	p := s.locate(ref.Hash)
	if p == "" {
		return nil, fmt.Errorf("块 %s 不存在（已被回收或数据损坏）", ref.Hash[:12])
	}
	stored, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("读块 %s 失败: %v", ref.Hash[:12], err)
	}
	atomic.AddInt64(&m.StoredBytesRead, int64(len(stored)))
	if ref.Compressed {
		atomic.AddInt64(&m.ChunkDecompressed, 1)
	}
	raw, err := decodeChunk(stored, ref)
	if err != nil {
		return nil, err
	}
	return raw, nil
}

// ---- bounded block cache with singleflight ----

type cacheEntry struct {
	hash string
	data []byte
	elem *listElem
}

// listElem is a minimal doubly-linked list element so the
// cache does not depend on container/list semantics beyond
// what it uses.
type listElem struct {
	prev, next *listElem
	key        string
}

// BlockCache is an LRU cache over verified chunk bytes with a
// byte budget. Concurrent fetches of the same chunk coalesce:
// only one goroutine fetches, the rest wait for its result.
// The budget bounds memory; a single chunk (<= chunk.MaxSize)
// always fits, so an insert never evicts the chunk it just
// added.
type BlockCache struct {
	budget   int64
	mu       sync.Mutex
	byHash   map[string]*cacheEntry
	head     *listElem // most recently used
	tail     *listElem // least recently used
	bytes    int64
	inflight map[string]*inflightCall

	sem chan struct{} // bounds concurrent fetches
}

type inflightCall struct {
	done chan struct{}
	data []byte
	err  error
}

// NewBlockCache returns a cache with the given byte budget
// (0 = DefaultCacheBytes) and fetch concurrency
// (0 = DefaultFetchConcurrency).
func NewBlockCache(budget int64, concurrency int) *BlockCache {
	if budget <= 0 {
		budget = DefaultCacheBytes
	}
	if concurrency <= 0 {
		concurrency = DefaultFetchConcurrency
	}
	return &BlockCache{
		budget:   budget,
		byHash:   map[string]*cacheEntry{},
		inflight: map[string]*inflightCall{},
		sem:      make(chan struct{}, concurrency),
	}
}

func (c *BlockCache) touch(e *cacheEntry) {
	if e.elem == c.head {
		return
	}
	// Unlink.
	if e.elem.prev != nil {
		e.elem.prev.next = e.elem.next
	}
	if e.elem.next != nil {
		e.elem.next.prev = e.elem.prev
	}
	if c.tail == e.elem {
		c.tail = e.elem.prev
	}
	// Insert at head.
	e.elem.prev = nil
	e.elem.next = c.head
	if c.head != nil {
		c.head.prev = e.elem
	}
	c.head = e.elem
	if c.tail == nil {
		c.tail = e.elem
	}
}

func (c *BlockCache) evictLocked() {
	for c.bytes > c.budget && c.tail != nil {
		victim := c.tail
		ent := c.byHash[victim.key]
		c.tail = victim.prev
		if c.tail != nil {
			c.tail.next = nil
		} else {
			c.head = nil
		}
		if ent != nil {
			c.bytes -= int64(len(ent.data))
			delete(c.byHash, victim.key)
		}
	}
}

// get returns verified raw bytes for a chunk reference, from
// cache or by fetching (coalesced across concurrent callers).
// A fetch error is returned to every waiter; nothing partial
// is ever cached.
func (c *BlockCache) get(store *ChunkStore, ref backup.ChunkRef, m *Metrics) ([]byte, error) {
	c.mu.Lock()
	if ent, ok := c.byHash[ref.Hash]; ok {
		c.touch(ent)
		data := ent.data
		c.mu.Unlock()
		atomic.AddInt64(&m.ChunkHits, 1)
		atomic.AddInt64(&m.RawBytesServed, int64(len(data)))
		return data, nil
	}
	if call, ok := c.inflight[ref.Hash]; ok {
		c.mu.Unlock()
		<-call.done
		if call.err != nil {
			return nil, call.err
		}
		atomic.AddInt64(&m.ChunkHits, 1)
		atomic.AddInt64(&m.RawBytesServed, int64(len(call.data)))
		return call.data, nil
	}
	call := &inflightCall{done: make(chan struct{})}
	c.inflight[ref.Hash] = call
	c.mu.Unlock()

	// Leader: fetch under the concurrency bound.
	c.sem <- struct{}{}
	data, err := store.fetch(ref, m)
	<-c.sem
	atomic.AddInt64(&m.ChunkMisses, 1)

	c.mu.Lock()
	delete(c.inflight, ref.Hash)
	call.data, call.err = data, err
	close(call.done)
	if err == nil {
		ent := &cacheEntry{hash: ref.Hash, data: data, elem: &listElem{key: ref.Hash}}
		c.byHash[ref.Hash] = ent
		c.bytes += int64(len(data))
		c.touch(ent)
		c.evictLocked()
	}
	c.mu.Unlock()

	if err != nil {
		return nil, err
	}
	atomic.AddInt64(&m.RawBytesServed, int64(len(data)))
	return data, nil
}

// ---- positioned chunk stream ----

// ChunkStream is a ReadAt view over an ordered chunk sequence
// (a file's content, or a CAS tar stream). Offsets are logical
// stream bytes; chunk boundaries are resolved by length-prefix
// sums with binary search, so a read only ever fetches the
// chunks covering its range — never the whole stream.
type ChunkStream struct {
	store  *ChunkStore
	cache  *BlockCache
	refs   []backup.ChunkRef
	prefix []int64 // prefix[i] = logical start of chunk i; len = len(refs)+1
	size   int64
	m      *Metrics
}

// NewChunkStream builds a stream over refs. It validates the
// sequence shape (hashes, sizes) but reads no chunk data.
func NewChunkStream(store *ChunkStore, cache *BlockCache, refs []backup.ChunkRef, m *Metrics) (*ChunkStream, error) {
	prefix := make([]int64, len(refs)+1)
	for i, r := range refs {
		if !backup.ValidHash(r.Hash) {
			return nil, fmt.Errorf("块 %d 哈希不合法", i)
		}
		if r.Size <= 0 || r.Size > chunk.MaxSize {
			return nil, fmt.Errorf("块 %d 大小不合法: %d", i, r.Size)
		}
		prefix[i+1] = prefix[i] + int64(r.Size)
	}
	return &ChunkStream{store: store, cache: cache, refs: refs, prefix: prefix, size: prefix[len(refs)], m: m}, nil
}

// Size returns the stream's logical length.
func (s *ChunkStream) Size() int64 { return s.size }

// ReadAt reads len(p) bytes at off, or fewer only at end of
// stream (io.EOF). A chunk that fails verification fails the
// whole read — a short read is never presented as success.
func (s *ChunkStream) ReadAt(p []byte, off int64) (int, error) {
	atomic.AddInt64(&s.m.ReadOps, 1)
	if off < 0 {
		atomic.AddInt64(&s.m.ReadErrors, 1)
		return 0, fmt.Errorf("读偏移为负: %d", off)
	}
	if off >= s.size {
		return 0, io.EOF
	}
	// Clamp to the stream end: reads past the end are EOF,
	// not errors, per io.ReaderAt.
	if want := int64(len(p)); off+want > s.size {
		p = p[:s.size-off]
	}
	// Binary search the first chunk covering off.
	idx := sort.Search(len(s.refs), func(i int) bool { return s.prefix[i+1] > off })
	if idx >= len(s.refs) {
		return 0, io.EOF
	}
	n := 0
	for n < len(p) {
		cur := off + int64(n)
		// Advance idx while the cursor passed this chunk.
		for idx < len(s.refs) && cur >= s.prefix[idx+1] {
			idx++
		}
		if idx >= len(s.refs) {
			break
		}
		data, err := s.cache.get(s.store, s.refs[idx], s.m)
		if err != nil {
			atomic.AddInt64(&s.m.ReadErrors, 1)
			if n > 0 {
				// A partial read followed by a corrupt
				// chunk must not look like success: the
				// caller gets the error, not n bytes.
				return 0, err
			}
			return 0, err
		}
		chunkOff := cur - s.prefix[idx]
		take := int64(len(data)) - chunkOff
		if take > int64(len(p)-n) {
			take = int64(len(p) - n)
		}
		copy(p[n:n+int(take)], data[chunkOff:chunkOff+take])
		n += int(take)
	}
	atomic.AddInt64(&s.m.ReadBytes, int64(n))
	if n < len(p) {
		// Only reachable at the stream end (clamped above),
		// but never silently: report EOF.
		return n, io.EOF
	}
	return n, nil
}
