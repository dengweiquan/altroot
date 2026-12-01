package diskbackup

import (
	"archive/tar"
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dengweiquan/altroot/internal/backup"
)

func buildTestTar(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	mtime := time.Unix(1700000000, 0)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("tar write: %v", err)
		}
	}
	must(tw.WriteHeader(&tar.Header{Name: "etc/", Typeflag: tar.TypeDir, Mode: 0o755, ModTime: mtime}))
	must(tw.WriteHeader(&tar.Header{Name: "etc/passwd", Typeflag: tar.TypeReg, Size: 5, Mode: 0o644, ModTime: mtime}))
	if _, err := tw.Write([]byte("root\n")); err != nil {
		t.Fatalf("tar write: %v", err)
	}
	must(tw.WriteHeader(&tar.Header{Name: "etc/link", Typeflag: tar.TypeSymlink, Linkname: "passwd", Mode: 0o777, ModTime: mtime}))
	must(tw.WriteHeader(&tar.Header{Name: "etc/hard", Typeflag: tar.TypeLink, Linkname: "etc/passwd", Mode: 0o644, ModTime: mtime}))
	long := "etc/" + strings.Repeat("a", 200) + ".txt"
	must(tw.WriteHeader(&tar.Header{Name: long, Typeflag: tar.TypeReg, Size: 3, Mode: 0o644, ModTime: mtime, Format: tar.FormatPAX}))
	if _, err := tw.Write([]byte("xyz")); err != nil {
		t.Fatalf("tar write: %v", err)
	}
	must(tw.WriteHeader(&tar.Header{Name: "empty", Typeflag: tar.TypeReg, Size: 0, Mode: 0o600, ModTime: mtime}))
	must(tw.Close())
	return buf.Bytes()
}

func TestTarTap(t *testing.T) {
	raw := buildTestTar(t)
	tap := startTarTap()
	// Split writes to exercise the pipe path.
	for i := 0; i < len(raw); i += 997 {
		end := i + 997
		if end > len(raw) {
			end = len(raw)
		}
		if _, err := tap.Write(raw[i:end]); err != nil {
			t.Fatalf("tap write: %v", err)
		}
	}
	entries, err := tap.Finish()
	if err != nil {
		t.Fatalf("tap finish: %v", err)
	}
	want := []struct {
		path, typ, link string
		size            int64
	}{
		{"etc", "dir", "", 0},
		{"etc/passwd", "file", "", 5},
		{"etc/link", "symlink", "passwd", 0},
		{"etc/hard", "hardlink", "etc/passwd", 0},
		{"etc/" + strings.Repeat("a", 200) + ".txt", "file", "", 3},
		{"empty", "file", "", 0},
	}
	if len(entries) != len(want) {
		t.Fatalf("got %d entries, want %d: %+v", len(entries), len(want), entries)
	}
	for i, w := range want {
		e := entries[i]
		if e.Path != w.path || e.Type != w.typ || e.Link != w.link || e.Size != w.size {
			t.Errorf("entry %d = %+v, want path=%q type=%q link=%q size=%d", i, e, w.path, w.typ, w.link, w.size)
		}
		// Seq counts Next() calls; Go's tar reader merges the
		// PAX extended header internally, so seqs run 0..n-1.
		if e.Seq != i {
			t.Errorf("entry %d seq = %d, want %d", i, e.Seq, i)
		}
		if e.Off%512 != 0 {
			t.Errorf("entry %d off %d not 512-aligned", i, e.Off)
		}
		if i > 0 && e.Off <= entries[i-1].Off {
			t.Errorf("entry %d off %d not after previous %d", i, e.Off, entries[i-1].Off)
		}
	}
	// Independent offset check: the 512-byte block at each
	// recorded offset must be a header block. The PAX long-name
	// entry's offset points at the 'x' extended header block.
	for i, e := range entries {
		if e.Off+512 > int64(len(raw)) {
			t.Fatalf("entry %d off %d out of range", i, e.Off)
		}
		blk := raw[e.Off : e.Off+512]
		if blk[156] != 'x' && blk[156] != '0' && blk[156] != '\x00' && blk[156] != '5' && blk[156] != '1' && blk[156] != '2' {
			t.Errorf("entry %d (%s) off %d: block typeflag %q, not a header", i, e.Path, e.Off, blk[156])
		}
	}
	// The long-name entry specifically must land on its PAX header.
	long := entries[4]
	if raw[long.Off+156] != 'x' {
		t.Errorf("long-name entry off %d does not point at a PAX header (typeflag %q)", long.Off, raw[long.Off+156])
	}
	if entries[0].Off != 0 {
		t.Errorf("first entry off = %d, want 0", entries[0].Off)
	}
}

// Regression for the 1.9.0 catalog offset defect: the tap used
// to sample its byte counter BEFORE Next(), but Next() lazily
// skips the previous entry's unread data, so every recorded
// offset lagged the true header by exactly the previous
// entry's padded data length (rec(N) = true(N) -
// padded_data(N-1)). This test pins EXACT offsets from a
// hand-computed layout, not just alignment or header
// typeflags (the old checks passed despite the defect, because
// a data block's byte 156 is usually 0x00, which the old
// typeflag set accepted). Layout, all plain headers:
//
//	interfaces  file 63B  -> header 0,    data 512  -> next 1024
//	if-pre-up.d dir      -> header 1024, no data    -> next 1536
//	big         file 2000B-> header 1536, data 2048 -> next 4096
//	empty       file 0B   -> header 4096, no data   -> next 4608
//	after-empty file 10B  -> header 4608, data 512
//
// The dir (after a non-empty file) and empty (after a
// multi-block file) catch the lag; after-empty guards the
// previously-correct case (after a size-0 entry, lag is 0).
func TestTarTapOffsetsExact(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	mtime := time.Unix(1700000000, 0)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("tar write: %v", err)
		}
	}
	writeFile := func(name string, data []byte) {
		t.Helper()
		must(tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Size: int64(len(data)), Mode: 0o644, ModTime: mtime}))
		if len(data) > 0 {
			if _, err := tw.Write(data); err != nil {
				t.Fatalf("tar write: %v", err)
			}
		}
	}
	writeFile("interfaces", bytes.Repeat([]byte("x"), 63))
	must(tw.WriteHeader(&tar.Header{Name: "if-pre-up.d/", Typeflag: tar.TypeDir, Mode: 0o755, ModTime: mtime}))
	writeFile("big", bytes.Repeat([]byte("y"), 2000))
	writeFile("empty", nil)
	writeFile("after-empty", bytes.Repeat([]byte("z"), 10))
	must(tw.Close())
	raw := buf.Bytes()

	tap := startTarTap()
	if _, err := tap.Write(raw); err != nil {
		t.Fatalf("tap write: %v", err)
	}
	entries, err := tap.Finish()
	if err != nil {
		t.Fatalf("tap finish: %v", err)
	}
	want := []struct {
		path string
		off  int64
	}{
		{"interfaces", 0},
		{"if-pre-up.d", 1024},
		{"big", 1536},
		{"empty", 4096},
		{"after-empty", 4608},
	}
	if len(entries) != len(want) {
		t.Fatalf("got %d entries, want %d: %+v", len(entries), len(want), entries)
	}
	for i, w := range want {
		e := entries[i]
		if e.Path != w.path {
			t.Errorf("entry %d path = %q, want %q", i, e.Path, w.path)
		}
		if e.Off != w.off {
			t.Errorf("entry %d (%s) off = %d, want %d (true header offset)", i, e.Path, e.Off, w.off)
		}
		// The block at the recorded offset must be this
		// entry's own header: the name field must match.
		if e.Off+512 > int64(len(raw)) {
			t.Fatalf("entry %d off %d out of range", i, e.Off)
		}
		name := raw[e.Off : e.Off+100]
		if j := bytes.IndexByte(name, 0); j >= 0 {
			name = name[:j]
		}
		if strings.TrimSuffix(string(name), "/") != w.path {
			t.Errorf("entry %d (%s) off %d: header name %q, want %q", i, e.Path, e.Off, name, w.path)
		}
	}
}

// Multi-volume: the client runs one tap per volume payload, so
// each volume's catalog must carry exact offsets independently.
// Two streams with different layouts through separate taps.
func TestTarTapOffsetsMultiVolume(t *testing.T) {
	build := func(t *testing.T, files []struct {
		name string
		data []byte
	}) []byte {
		t.Helper()
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		mtime := time.Unix(1700000000, 0)
		for _, f := range files {
			if err := tw.WriteHeader(&tar.Header{Name: f.name, Typeflag: tar.TypeReg, Size: int64(len(f.data)), Mode: 0o644, ModTime: mtime}); err != nil {
				t.Fatalf("tar write: %v", err)
			}
			if len(f.data) > 0 {
				if _, err := tw.Write(f.data); err != nil {
					t.Fatalf("tar write: %v", err)
				}
			}
		}
		if err := tw.Close(); err != nil {
			t.Fatalf("tar close: %v", err)
		}
		return buf.Bytes()
	}
	runTap := func(t *testing.T, raw []byte) []backup.CatalogEntry {
		t.Helper()
		tap := startTarTap()
		if _, err := tap.Write(raw); err != nil {
			t.Fatalf("tap write: %v", err)
		}
		entries, err := tap.Finish()
		if err != nil {
			t.Fatalf("tap finish: %v", err)
		}
		return entries
	}
	// Volume A: a(600B) -> header 0, data 1024 -> b at 1536.
	volA := build(t, []struct {
		name string
		data []byte
	}{
		{"a", bytes.Repeat([]byte("a"), 600)},
		{"b", bytes.Repeat([]byte("b"), 1)},
	})
	// Volume B: x(0B) -> header 0 -> y(512B) at 512 -> z(513B) at 1536.
	volB := build(t, []struct {
		name string
		data []byte
	}{
		{"x", nil},
		{"y", bytes.Repeat([]byte("y"), 512)},
		{"z", bytes.Repeat([]byte("z"), 513)},
	})
	for name, want := range map[string]struct {
		raw  []byte
		offs []int64
	}{
		"volA": {volA, []int64{0, 1536}},
		"volB": {volB, []int64{0, 512, 1536}},
	} {
		entries := runTap(t, want.raw)
		if len(entries) != len(want.offs) {
			t.Fatalf("%s: got %d entries, want %d", name, len(entries), len(want.offs))
		}
		for i, off := range want.offs {
			if entries[i].Off != off {
				t.Errorf("%s: entry %d (%s) off = %d, want %d", name, i, entries[i].Path, entries[i].Off, off)
			}
		}
	}
}

// A real GNU sparse tar stream: the tap must record the sparse
// file with its logical size and keep offsets correct past the
// sparse fragments. Explicit file order (sparse first) so the
// offsets are deterministic regardless of directory order.
// Note the old-GNU sparse header surfaces as type 'S', which the
// tap maps to "other" — the same rule the server's scanned index
// uses, so a client catalog and a backfilled catalog agree.
func TestTarTapSparse(t *testing.T) {
	if _, err := exec.LookPath("tar"); err != nil {
		t.Skip("GNU tar not available")
	}
	dir := t.TempDir()
	// 1 MiB logical file with a single small data extent: the
	// sparse map keeps the stream small while the size stays big.
	f, err := os.Create(filepath.Join(dir, "a-sparse.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("DATA")); err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(1024 * 1024); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := os.WriteFile(filepath.Join(dir, "z-after.txt"), []byte("after"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("tar", "--numeric-owner", "--sparse", "-cf", "-", "-C", dir, "a-sparse.bin", "z-after.txt")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("GNU tar: %v", err)
	}
	tap := startTarTap()
	if _, err := tap.Write(out); err != nil {
		t.Fatalf("tap write: %v", err)
	}
	entries, err := tap.Finish()
	if err != nil {
		t.Fatalf("tap finish: %v", err)
	}
	var sparse, after *backup.CatalogEntry
	for i := range entries {
		if entries[i].Path == "a-sparse.bin" {
			sparse = &entries[i]
		}
		if entries[i].Path == "z-after.txt" {
			after = &entries[i]
		}
	}
	if sparse == nil || after == nil {
		t.Fatalf("missing entries: %+v", entries)
	}
	if sparse.Type != "other" || sparse.Size != 1024*1024 {
		t.Errorf("sparse entry = %+v, want other of 1 MiB (logical size)", *sparse)
	}
	if after.Off <= sparse.Off {
		t.Errorf("z-after.txt off %d not past sparse off %d", after.Off, sparse.Off)
	}
	// Exact offset, computed by an independent block walk of
	// the stream: old-GNU sparse headers carry the STORED
	// length in the size field, so the walk advances past
	// exactly the stored blocks. (The stored length depends
	// on filesystem hole granularity — the 4 written bytes
	// dirty a whole block — so it is walked, not hardcoded.)
	// The tap's z-after.txt offset must equal the walked
	// header position: not the header-plus-logical-size the
	// naive arithmetic advance would give, and not the
	// pre-Next sample the 1.9.0 code gave (landing in the
	// fragment data block). The name check (not just a
	// typeflag) proves the offset lands on z-after.txt's own
	// header.
	walkPos := int64(0)
	walkedAfter := int64(-1)
	for walkPos+512 <= int64(len(out)) {
		blk := out[walkPos : walkPos+512]
		if bytes.Equal(blk, make([]byte, 512)) {
			break
		}
		name := blk[:100]
		if j := bytes.IndexByte(name, 0); j >= 0 {
			name = name[:j]
		}
		szField := bytes.Trim(blk[124:136], "\x00 ")
		var sz int64
		for _, c := range szField {
			if c < '0' || c > '7' {
				t.Fatalf("bad size field %q", szField)
			}
			sz = sz*8 + int64(c-'0')
		}
		if string(name) == "z-after.txt" {
			walkedAfter = walkPos
		}
		walkPos += 512 + (sz+511)/512*512
	}
	if walkedAfter < 0 {
		t.Fatalf("walker did not find z-after.txt in stream")
	}
	if after.Off != walkedAfter {
		t.Errorf("z-after.txt off = %d, want walked header offset %d", after.Off, walkedAfter)
	}
	if after.Off+512 > int64(len(out)) {
		t.Fatalf("z-after.txt off %d out of range %d", after.Off, len(out))
	}
	name := out[after.Off : after.Off+100]
	if j := bytes.IndexByte(name, 0); j >= 0 {
		name = name[:j]
	}
	if string(name) != "z-after.txt" {
		t.Errorf("z-after.txt header name = %q, want %q", name, "z-after.txt")
	}
	if tf := out[after.Off+156]; tf != '0' && tf != '\x00' {
		t.Errorf("z-after.txt header typeflag %q, want '0'", tf)
	}
	// The sparse entry's own offset must point at its 'S' header.
	if tf := out[sparse.Off+156]; tf != 'S' {
		t.Errorf("sparse header typeflag %q, want 'S'", tf)
	}
}

// Regression: a GNU tar stream ends with blocking-factor padding
// past the archive's two zero end blocks. A single Write carrying
// the whole stream must return — the parser drains the padding
// instead of exiting at archive EOF and leaving the Write stuck.
// Without the drain this test hangs (guarded by the timeout so
// the suite fails instead of hanging).
func TestTarTapDrainsTrailingPadding(t *testing.T) {
	if _, err := exec.LookPath("tar"); err != nil {
		t.Skip("GNU tar not available")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("tar", "--numeric-owner", "-cf", "-", "-C", dir, "a.txt")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("GNU tar: %v", err)
	}
	if len(out) <= 2048 {
		t.Fatalf("expected blocking-factor padding, stream only %d bytes", len(out))
	}
	tap := startTarTap()
	wrote := make(chan struct{})
	go func() {
		_, _ = tap.Write(out)
		close(wrote)
	}()
	select {
	case <-wrote:
	case <-time.After(10 * time.Second):
		t.Fatal("tap.Write blocked on trailing padding (parser stopped draining)")
	}
	entries, err := tap.Finish()
	if err != nil {
		t.Fatalf("tap finish: %v", err)
	}
	if len(entries) != 1 || entries[0].Path != "a.txt" {
		t.Fatalf("entries = %+v, want single a.txt", entries)
	}
}

func TestTarTapBrokenStream(t *testing.T) {
	tap := startTarTap()
	if _, err := tap.Write([]byte("this is not a tar stream at all, just garbage bytes........")); err != nil {
		t.Fatalf("tap write: %v", err)
	}
	if _, err := tap.Finish(); err == nil {
		t.Fatalf("expected tap error for garbage stream, got nil")
	}
}

func TestTarTapWriteAfterBreakIsNoop(t *testing.T) {
	tap := startTarTap()
	// Close the pipe from the reader side by finishing with no
	// data: the parser exits, then further writes must not fail
	// or block.
	if _, err := tap.Finish(); err != nil {
		t.Fatalf("empty tap finish: %v", err)
	}
	if n, err := tap.Write([]byte("more")); err != nil || n != 4 {
		t.Fatalf("write after break = (%d, %v), want (4, nil)", n, err)
	}
}
