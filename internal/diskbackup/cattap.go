package diskbackup

import (
	"archive/tar"
	"io"
	"strings"
	"sync"

	"github.com/dengweiquan/altroot/internal/backup"
)

// tarTap records a catalog from the tar stream being packed, as
// the bytes flow past. It sits as a tee on the chunker's input:
// the packer writes the same bytes to the chunker and to the tap,
// and a parser goroutine turns the copy into catalog entries.
//
// The tap is fail-open by design. Any failure — the parser
// hitting a malformed header, the pipe breaking, the packer
// abandoning the stream early — only costs the catalog: Write
// degrades to a no-op and Finish reports the error, and the
// caller drops the catalog and continues the backup without it.
// A catalog failure must never fail a backup.
type tarTap struct {
	pw   *io.PipeWriter
	done chan tapResult
	once sync.Once
	res  tapResult

	mu     sync.Mutex
	broken bool
}

type tapResult struct {
	entries []backup.CatalogEntry
	err     error
}

// tapCountingReader counts the bytes the tar parser consumes.
// Note the count just before a Next() call is NOT an entry's
// header offset: Next() lazily skips the previous entry's
// unread data at the start of the next Next() call, so a
// pre-Next sample lags by the previous entry's data area
// (the 1.9.0 catalog defect). recordTarEntries therefore
// tracks offsets arithmetically instead of sampling.
type tapCountingReader struct {
	r io.Reader
	n int64
}

func (c *tapCountingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func tapEntryType(hdr *tar.Header) string {
	switch hdr.Typeflag {
	case tar.TypeDir:
		return "dir"
	case tar.TypeReg, tar.TypeRegA:
		return "file"
	case tar.TypeSymlink:
		return "symlink"
	case tar.TypeLink:
		return "hardlink"
	default:
		return "other"
	}
}

// isSparseHeader reports whether a tar header describes a sparse
// file: old-GNU sparse ('S') or any pax sparse variant (the
// GNU.sparse.* records survive in PAXRecords). Sparse entries
// report their logical size while the stream holds only their
// fragments, so their data length cannot be derived from the
// header size.
func isSparseHeader(hdr *tar.Header) bool {
	if hdr.Typeflag == tar.TypeGNUSparse {
		return true
	}
	for k := range hdr.PAXRecords {
		if strings.HasPrefix(k, "GNU.sparse.") {
			return true
		}
	}
	return false
}

// paddedTarSize rounds a tar data length up to a 512-byte block
// boundary (size 0 stays 0).
func paddedTarSize(size int64) int64 {
	return (size + 511) / 512 * 512
}

func recordTarEntries(r io.Reader) ([]backup.CatalogEntry, error) {
	cr := &tapCountingReader{r: r}
	tr := tar.NewReader(cr)
	var out []backup.CatalogEntry
	// pos is the true offset of the next entry's first header
	// block. The 1.9.0 defect sampled the counter BEFORE Next():
	// archive/tar's Next() lazily skips the previous entry's
	// unread data at the START of the next Next() call, so a
	// pre-Next sample lags the true header offset by exactly
	// the previous entry's data area (rec(N) = true(N) -
	// padded_data(N-1); entries after size-0 entries looked
	// correct only because their lag was 0). Track pos
	// arithmetically instead: after Next() returns, the counter
	// sits at pos + the header-chain bytes Next() just
	// consumed, so the next entry starts at the counter plus
	// this entry's padded data length. The chain start (not
	// the file header) is the offset readers expect: a
	// positioned read opens at Off and calls Next(), which
	// must land on the entry's own chain.
	pos := int64(0)
	for seq := 0; ; seq++ {
		hdr, err := tr.Next()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		p := backup.NormalizeTarPath(hdr.Name)
		if p != "" {
			out = append(out, backup.CatalogEntry{
				Path: p, Type: tapEntryType(hdr), Size: hdr.Size,
				Mode: uint32(hdr.Mode), Mtime: hdr.ModTime.Unix(),
				Link: hdr.Linkname, Off: pos, Seq: seq,
			})
		}
		if isSparseHeader(hdr) {
			// A sparse entry's logical size is not its
			// stored length, so the arithmetic advance would
			// overshoot. Drain the entry through the reader
			// instead: it consumes exactly the stored bytes
			// (fragments plus map blocks; holes are
			// synthesized, never read from the stream), and
			// the next header starts at the next 512
			// boundary after them. This costs the logical
			// expansion of the sparse file (holes as zeros);
			// sparse files are rare in system backups, and
			// the alternative — a wrong offset for every
			// later entry — breaks the whole volume's
			// catalog fast path.
			if _, err := io.Copy(io.Discard, tr); err != nil {
				return nil, err
			}
			pos = paddedTarSize(cr.n)
			continue
		}
		pos = cr.n + paddedTarSize(hdr.Size)
	}
}

func startTarTap() *tarTap {
	pr, pw := io.Pipe()
	t := &tarTap{pw: pw, done: make(chan tapResult, 1)}
	go func() {
		entries, err := recordTarEntries(pr)
		// The tar reader stops at the archive's two zero end
		// blocks and never reads what follows — but the packer
		// may still be inside one large Write carrying those
		// blocks plus trailing padding (GNU tar pads its final
		// record to the blocking factor). If this goroutine
		// exited here, that Write would block forever and hang
		// the backup. Drain the pipe until the writer closes
		// it, so every in-flight Write completes; bytes past
		// the archive end are padding by definition and never
		// entries, and the catalog above is already fixed.
		_, _ = io.Copy(io.Discard, pr)
		t.done <- tapResult{entries: entries, err: err}
	}()
	return t
}

// Write feeds the tap. It never fails the caller: once the pipe
// breaks, further writes are discarded and the tap is dead.
func (t *tarTap) Write(p []byte) (int, error) {
	t.mu.Lock()
	broken := t.broken
	t.mu.Unlock()
	if broken {
		return len(p), nil
	}
	n, err := t.pw.Write(p)
	if err != nil {
		t.mu.Lock()
		t.broken = true
		t.mu.Unlock()
		return len(p), nil
	}
	return n, nil
}

// Finish closes the tap and waits for the parser. It is safe to
// call more than once, and safe to call on an error path where
// the packer stopped early: closing the pipe lets the parser
// finish with what it has (or an error), never blocks.
func (t *tarTap) Finish() ([]backup.CatalogEntry, error) {
	t.once.Do(func() {
		t.pw.Close()
		t.res = <-t.done
	})
	return t.res.entries, t.res.err
}
