// Package chunk implements content-defined chunking (CDC) in the
// FastCDC family: a gear rolling hash over the byte stream picks
// cut points from the content itself, so inserting or deleting
// bytes only disturbs the chunks near the edit and downstream
// chunks keep their hashes (and are deduplicated). It backs the
// file-level backup store (altbackup/altrestore + altserver's
// /v1/filestore): a chunk's SHA-256 is its storage address.
//
// The gear hash state depends only on the last ~64 bytes (older
// contributions shift out of the 64-bit state), which is what
// makes the stream resynchronise after an edit. Cut selection is
// "normalized": a harder mask before the average size and an
// easier one after it, which tightens the chunk-size distribution
// around the average without a second pass.
//
// Pure standard library; the gear table is generated from a fixed
// seed so chunking is deterministic across builds and machines —
// a hard requirement, since chunk boundaries decide dedup hits
// for every client talking to a server.
package chunk

import (
	"bytes"
	"io"
)

// Default chunking parameters (scheme-wide: clients and servers
// must agree, so these are constants, not configuration).
const (
	MinSize = 64 << 10  // 64 KiB
	AvgSize = 512 << 10 // 512 KiB
	MaxSize = 2 << 20   // 2 MiB
)

// Params selects the chunk size distribution.
type Params struct {
	Min, Avg, Max int
}

// DefaultParams returns the scheme defaults.
func DefaultParams() Params { return Params{Min: MinSize, Avg: AvgSize, Max: MaxSize} }

// gear is the FastCDC gear table: one pseudo-random 64-bit value
// per byte, generated deterministically (splitmix64 over a fixed
// seed) at init so no table literal has to be trusted or shipped.
var gear [256]uint64

func init() {
	x := uint64(0x243F6A8885A308D3) // fixed seed (pi digits)
	for i := range gear {
		x += 0x9E3779B97F4A7C15
		z := x
		z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9
		z = (z ^ (z >> 27)) * 0x94D049BB133111EB
		gear[i] = z ^ (z >> 31)
	}
}

// masks returns the normalized-chunking masks: maskS (hard, used
// before the average size) carries two more bits than the average
// implies, maskL (easy, used after it) two fewer.
func (p Params) masks() (maskS, maskL uint64) {
	bits := uint(0)
	for (1 << bits) < uint64(p.Avg) {
		bits++
	}
	maskS = (uint64(1) << (bits + 2)) - 1
	maskL = (uint64(1) << (bits - 2)) - 1
	return maskS, maskL
}

// Chunker splits a stream into content-defined chunks. The
// scan state (gear hash of the current chunk's unscanned-so-far
// prefix) is carried across reads, so total work is linear in
// the stream size no matter how the reader dribbles bytes.
type Chunker struct {
	r       io.Reader
	p       Params
	buf     []byte // bytes read but not yet emitted
	tmp     []byte // reusable read buffer (allocated once)
	h       uint64 // gear hash of buf[:scanned]
	scanned int    // bytes of buf already fed to h without a cut
	eof     bool
}

// NewChunker returns a Chunker reading from r.
func NewChunker(r io.Reader, p Params) *Chunker {
	return &Chunker{r: r, p: p}
}

// advance feeds unscanned buffered bytes to the hash, up to the
// forced-cut limit. It returns the cut length when a boundary is
// decided, else 0 (more data needed, or the buffer is exhausted
// below Max without a cut).
func (c *Chunker) advance() int {
	maskS, maskL := c.p.masks()
	for c.scanned < len(c.buf) && c.scanned < c.p.Max {
		c.h = (c.h << 1) + gear[c.buf[c.scanned]]
		c.scanned++
		l := c.scanned
		if l < c.p.Min {
			continue
		}
		mask := maskL
		if l < c.p.Avg {
			mask = maskS
		}
		if c.h&mask == 0 {
			return l
		}
	}
	return 0
}

// Next returns the next chunk, or io.EOF when the stream is
// exhausted. The returned slice is overwritten by later calls;
// copy it to keep it. The final chunk of a stream may be smaller
// than Min (including for streams shorter than Min as a whole).
func (c *Chunker) Next() ([]byte, error) {
	for {
		if n := c.advance(); n > 0 {
			out := c.buf[:n]
			c.buf = c.buf[n:]
			c.h, c.scanned = 0, 0
			return out, nil
		}
		if c.scanned >= c.p.Max {
			// A full Max window without a boundary: forced cut.
			out := c.buf[:c.p.Max]
			c.buf = c.buf[c.p.Max:]
			c.h, c.scanned = 0, 0
			return out, nil
		}
		if c.eof {
			if len(c.buf) == 0 {
				return nil, io.EOF
			}
			out := c.buf
			c.buf = nil
			c.h, c.scanned = 0, 0
			return out, nil
		}
		if c.tmp == nil {
			c.tmp = make([]byte, 256<<10)
		}
		n, err := c.r.Read(c.tmp)
		if n > 0 {
			c.buf = append(c.buf, c.tmp[:n]...)
		}
		if err == io.EOF {
			c.eof = true
		} else if err != nil {
			return nil, err
		}
	}
}

// Split chunks an in-memory byte slice (tests and small inputs).
func Split(data []byte, p Params) [][]byte {
	c := NewChunker(bytes.NewReader(data), p)
	var out [][]byte
	for {
		b, err := c.Next()
		if err != nil {
			return out
		}
		cp := make([]byte, len(b))
		copy(cp, b)
		out = append(out, cp)
	}
}
