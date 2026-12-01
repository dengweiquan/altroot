package altmount

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/dengweiquan/altroot/internal/backup"
)

func shaOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// writeChunk stores raw bytes under <data>/chunks/<pool>/,
// gzip-compressed when asked, and returns its ChunkRef.
func writeChunk(t *testing.T, data, pool string, raw []byte, compress bool) backup.ChunkRef {
	t.Helper()
	hash := shaOf(raw)
	dir := filepath.Join(data, "chunks", pool, hash[:2])
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	stored := raw
	if compress {
		var buf bytes.Buffer
		w := gzip.NewWriter(&buf)
		if _, err := w.Write(raw); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		stored = buf.Bytes()
	}
	if err := os.WriteFile(filepath.Join(dir, hash), stored, 0644); err != nil {
		t.Fatal(err)
	}
	return backup.ChunkRef{Hash: hash, Size: len(raw), StoredSize: int64(len(stored)), Compressed: compress}
}

func TestChunkStreamPositioning(t *testing.T) {
	data := t.TempDir()
	// Three chunks: raw, gzipped, raw — in two pools, to
	// prove pool location does not matter (hash-addressed).
	r1 := writeChunk(t, data, "global", []byte("0123456789"), false)
	r2 := writeChunk(t, data, "other", []byte("ABCDEFGHIJ"), true)
	r3 := writeChunk(t, data, "global", []byte("klmnopqrst"), false)
	m := &Metrics{}
	stream, err := NewChunkStream(NewChunkStore(data), NewBlockCache(0, 0), []backup.ChunkRef{r1, r2, r3}, m)
	if err != nil {
		t.Fatal(err)
	}
	if stream.Size() != 30 {
		t.Fatalf("size = %d, want 30", stream.Size())
	}
	// Cross-chunk read: last 5 of chunk 1 + all of chunk 2.
	buf := make([]byte, 15)
	if n, err := stream.ReadAt(buf, 5); err != nil || n != 15 || string(buf) != "56789ABCDEFGHIJ" {
		t.Fatalf("cross-chunk read = %q (%d), err %v", buf, n, err)
	}
	// End-of-stream read: clamps, no error for the bytes
	// served (io.ReaderAt EOF only when nothing is read).
	buf = make([]byte, 10)
	if n, err := stream.ReadAt(buf, 25); err != nil || n != 5 || string(buf[:5]) != "pqrst" {
		t.Fatalf("tail read = %q (%d), err %v", buf[:5], n, err)
	}
	// Past the end: EOF, zero bytes.
	if n, err := stream.ReadAt(buf, 30); err == nil || n != 0 {
		t.Fatalf("past-end read = %d, err %v, want EOF", n, err)
	}
	// A second identical read is a cache hit: 3 chunks
	// fetched once, then all hits.
	buf = make([]byte, 30)
	if _, err := stream.ReadAt(buf, 0); err != nil {
		t.Fatal(err)
	}
	if m.ChunkMisses != 3 {
		t.Fatalf("misses = %d, want 3", m.ChunkMisses)
	}
	if m.ChunkHits == 0 {
		t.Fatalf("hits = %d, want > 0", m.ChunkHits)
	}
	if m.ChunkDecompressed != 1 {
		t.Fatalf("decompressed = %d, want 1", m.ChunkDecompressed)
	}
}

func TestChunkStreamCorrupt(t *testing.T) {
	data := t.TempDir()
	good := writeChunk(t, data, "global", []byte("0123456789"), false)
	// A chunk file whose bytes do not match its address.
	badHash := shaOf([]byte("different!"))
	dir := filepath.Join(data, "chunks", "global", badHash[:2])
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, badHash), []byte("tampered!!"), 0644); err != nil {
		t.Fatal(err)
	}
	bad := backup.ChunkRef{Hash: badHash, Size: 10, StoredSize: 10, Compressed: false}
	m := &Metrics{}
	stream, err := NewChunkStream(NewChunkStore(data), NewBlockCache(0, 0), []backup.ChunkRef{good, bad}, m)
	if err != nil {
		t.Fatal(err)
	}
	// Reading across the corrupt chunk fails as a whole,
	// even though the first chunk is fine: no partial bytes.
	buf := make([]byte, 20)
	if n, err := stream.ReadAt(buf, 0); err == nil || n != 0 {
		t.Fatalf("corrupt read = %d, err %v, want error with 0 bytes", n, err)
	}
	// A missing chunk is the same story.
	missing := backup.ChunkRef{Hash: shaOf([]byte("never stored")), Size: 5, StoredSize: 5}
	stream2, err := NewChunkStream(NewChunkStore(data), NewBlockCache(0, 0), []backup.ChunkRef{missing}, m)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := stream2.ReadAt(make([]byte, 5), 0); err == nil || n != 0 {
		t.Fatalf("missing read = %d, err %v, want error", n, err)
	}
}

func TestBlockCacheEviction(t *testing.T) {
	data := t.TempDir()
	// Budget for exactly two 10-byte chunks.
	refs := []backup.ChunkRef{
		writeChunk(t, data, "global", []byte("aaaaaaaaaa"), false),
		writeChunk(t, data, "global", []byte("bbbbbbbbbb"), false),
		writeChunk(t, data, "global", []byte("cccccccccc"), false),
	}
	m := &Metrics{}
	cache := NewBlockCache(20, 0)
	stream, err := NewChunkStream(NewChunkStore(data), cache, refs, m)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 30)
	if _, err := stream.ReadAt(buf, 0); err != nil || string(buf) != "aaaaaaaaaabbbbbbbbbbcccccccccc" {
		t.Fatalf("read = %q, err %v", buf, err)
	}
	// Re-reading the first chunk must re-fetch (evicted by
	// the third), but still return correct bytes.
	missesBefore := m.ChunkMisses
	buf = make([]byte, 10)
	if _, err := stream.ReadAt(buf, 0); err != nil || string(buf) != "aaaaaaaaaa" {
		t.Fatalf("re-read = %q, err %v", buf, err)
	}
	if m.ChunkMisses <= missesBefore {
		t.Fatalf("misses did not grow after eviction: %d", m.ChunkMisses)
	}
}
