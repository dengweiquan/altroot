package altmount

import (
	"context"
	"errors"
	"io"
	"syscall"
	"testing"
)

// stubContent is a FileContent with explicit end-of-file
// behavior: reads at or past size return (0, io.EOF), exactly
// what casContent returns for a sparse file's terminal read
// (2026-10-26 EL7 sparse leg: the kernel forwards at-EOF
// reads for large files, and the handler must answer clean
// EOF, not EIO).
type stubContent struct {
	data []byte
	err  error
}

func (s stubContent) Size() int64 { return int64(len(s.data)) }

func (s stubContent) ReadAt(p []byte, off int64) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	if off < 0 {
		return 0, errors.New("negative offset")
	}
	if off >= int64(len(s.data)) {
		return 0, io.EOF
	}
	if want := int64(len(p)); off+want > int64(len(s.data)) {
		p = p[:int64(len(s.data))-off]
	}
	return copy(p, s.data[off:]), nil
}

func testFuseNode(c FileContent) *fuseNode {
	return &fuseNode{
		f: &fuseFS{metrics: &Metrics{}, logf: func(string, ...any) {}},
		n: &Node{Content: c, Attr: &IndexEntry{Type: "file"}},
	}
}

func TestFuseReadAtEOF(t *testing.T) {
	n := testFuseNode(stubContent{data: []byte("abc")})
	ctx := context.Background()
	// In-range read.
	res, errno := n.Read(ctx, nil, make([]byte, 3), 0)
	if errno != 0 {
		t.Fatalf("read at 0: errno = %v, want 0", errno)
	}
	if res.Size() != 3 {
		t.Fatalf("read at 0: size = %d, want 3", res.Size())
	}
	// Straddling read clamps to the end.
	res, errno = n.Read(ctx, nil, make([]byte, 8), 2)
	if errno != 0 || res.Size() != 1 {
		t.Fatalf("read at 2: errno = %v size = %d, want 0/1", errno, res.Size())
	}
	// At-EOF read is clean EOF: no error, zero bytes.
	for _, off := range []int64{3, 10} {
		res, errno = n.Read(ctx, nil, make([]byte, 4), off)
		if errno != 0 {
			t.Fatalf("read at %d: errno = %v, want 0 (clean EOF)", off, errno)
		}
		if res == nil || res.Size() != 0 {
			t.Fatalf("read at %d: size = %d, want 0", off, res.Size())
		}
	}
}

func TestFuseReadRealErrorStillEIO(t *testing.T) {
	n := testFuseNode(stubContent{data: []byte("abc"), err: errors.New("boom")})
	_, errno := n.Read(context.Background(), nil, make([]byte, 4), 0)
	if errno != syscall.EIO {
		t.Fatalf("real error: errno = %v, want EIO", errno)
	}
}
