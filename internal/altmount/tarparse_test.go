package altmount

// Hand-built tar archives: the builder below writes exact
// header bytes (checksums included) so tests control every
// field, including sparse maps and base-256 numbers that
// archive/tar cannot emit.

import (
	"bytes"
	"fmt"
	"testing"
)

type memStream struct{ b []byte }

func (m *memStream) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= int64(len(m.b)) {
		return 0, fmt.Errorf("read past end")
	}
	n := copy(p, m.b[off:])
	if n < len(p) {
		return n, fmt.Errorf("short read")
	}
	return n, nil
}

func (m *memStream) Size() int64 { return int64(len(m.b)) }

type paxRec struct{ k, v string }

type rawEntry struct {
	name    string
	typ     byte
	mode    int64
	uid     int64
	gid     int64
	size    int64 // header size field (stored size for sparse)
	mtime   int64
	link    string
	devmaj  int64
	devmin  int64
	data    []byte // stored bytes (padded to 512 by the builder)
	gnuLong bool
	paxRecs []paxRec
	// sparse10Map, when non-nil, is the GNU sparse 1.0 map
	// (count first, then offset/length pairs) written as the
	// first block(s) of the entry's data section, NUL-padded
	// to 512, followed by the fragment bytes in data: the
	// layout real GNU tar emits (the 'x' header holds only
	// records, never the map).
	sparse10Map []int64
	// oldgnu fragments; when non-empty the entry is an
	// oldgnu sparse file (typeflag must be 'S').
	oldgnu   []Fragment
	realsize int64
	base256  bool
}

func octalField(v int64, size int) []byte {
	s := fmt.Sprintf("%0*o", size-1, v)
	b := make([]byte, size)
	copy(b, s)
	return b
}

func base256Field(v int64) []byte {
	b := make([]byte, 12)
	b[0] = 0x80
	for i := 11; i >= 1; i-- {
		b[i] = byte(v)
		v >>= 8
	}
	return b
}

func tarHeader(name string, mode, uid, gid, size, mtime int64, typ byte, link string, devmaj, devmin int64, base256 bool, patch func(h []byte)) []byte {
	h := make([]byte, 512)
	copy(h[0:], name)
	copy(h[100:108], octalField(mode, 8))
	copy(h[108:116], octalField(uid, 8))
	copy(h[116:124], octalField(gid, 8))
	if base256 {
		copy(h[124:136], base256Field(size))
	} else {
		copy(h[124:136], octalField(size, 12))
	}
	copy(h[136:148], octalField(mtime, 12))
	h[156] = typ
	copy(h[157:], link)
	copy(h[257:], "ustar\x00")
	copy(h[329:337], octalField(devmaj, 8))
	copy(h[337:345], octalField(devmin, 8))
	if patch != nil {
		patch(h)
	}
	for i := 148; i < 156; i++ {
		h[i] = ' '
	}
	sum := 0
	for _, c := range h {
		sum += int(c)
	}
	copy(h[148:156], []byte(fmt.Sprintf("%06o\x00 ", sum)))
	return h
}

func paxData(recs []paxRec) []byte {
	var buf bytes.Buffer
	for _, r := range recs {
		kv := r.k + "=" + r.v + "\n"
		n := len(kv) + 1
		for {
			s := fmt.Sprintf("%d %s", n, kv)
			if len(s) == n {
				buf.WriteString(s)
				break
			}
			n = len(s)
		}
	}
	return buf.Bytes()
}

// sparse10DataSection builds a GNU sparse 1.0 data section:
// the map text (count + pairs, one decimal per line),
// NUL-padded to a 512-byte boundary, then the fragment bytes.
func sparse10DataSection(mapNums []int64, fragData []byte) []byte {
	var mb bytes.Buffer
	for _, v := range mapNums {
		fmt.Fprintf(&mb, "%d\n", v)
	}
	out := mb.Bytes()
	if r := len(out) % 512; r != 0 {
		out = append(out, make([]byte, 512-r)...)
	}
	return append(out, fragData...)
}

func pad512(buf *bytes.Buffer, n int) {
	if r := n % 512; r != 0 {
		buf.Write(make([]byte, 512-r))
	}
}

func writeEntry(buf *bytes.Buffer, e rawEntry) {
	if e.gnuLong {
		buf.Write(tarHeader("././@LongLink", 0644, 0, 0, int64(len(e.name)), 0, 'L', "", 0, 0, false, nil))
		buf.WriteString(e.name)
		pad512(buf, len(e.name))
	}
	if len(e.paxRecs) > 0 || e.sparse10Map != nil {
		data := paxData(e.paxRecs)
		buf.Write(tarHeader("pax", 0644, 0, 0, int64(len(data)), 0, 'x', "", 0, 0, false, nil))
		buf.Write(data)
		pad512(buf, len(data))
	}
	// For sparse 1.0 entries the header size field is the
	// whole data section (map block(s) + fragment bytes),
	// not the fragment sum: derive it here so test literals
	// only state fragments.
	dataOut := e.data
	sizeOut := e.size
	if e.sparse10Map != nil {
		dataOut = sparse10DataSection(e.sparse10Map, e.data)
		sizeOut = int64(len(dataOut))
	}
	var patch func(h []byte)
	if len(e.oldgnu) > 0 {
		frags := e.oldgnu
		rs := e.realsize
		if rs == 0 {
			rs = e.size
		}
		patch = func(h []byte) {
			for i := 0; i < 4 && i < len(frags); i++ {
				off := 386 + i*24
				copy(h[off:off+12], octalField(frags[i].LogicalOff, 12))
				copy(h[off+12:off+24], octalField(frags[i].Length, 12))
			}
			if len(frags) > 4 {
				h[482] = '1'
			}
			copy(h[483:495], octalField(rs, 12))
		}
	}
	buf.Write(tarHeader(e.name, e.mode, e.uid, e.gid, sizeOut, e.mtime, e.typ, e.link, e.devmaj, e.devmin, e.base256, patch))
	// oldgnu extension blocks (21 entries each, isExtended
	// at 504, no checksum on extension blocks).
	if len(e.oldgnu) > 4 {
		rest := e.oldgnu[4:]
		for len(rest) > 0 {
			blk := make([]byte, 512)
			n := len(rest)
			if n > 21 {
				n = 21
			}
			for i := 0; i < n; i++ {
				off := i * 24
				copy(blk[off:off+12], octalField(rest[i].LogicalOff, 12))
				copy(blk[off+12:off+24], octalField(rest[i].Length, 12))
			}
			if len(rest) > 21 {
				blk[504] = '1'
			}
			buf.Write(blk)
			rest = rest[n:]
		}
	}
	buf.Write(dataOut)
	pad512(buf, len(dataOut))
}

func buildArchive(entries []rawEntry) []byte {
	var buf bytes.Buffer
	for _, e := range entries {
		writeEntry(&buf, e)
	}
	buf.Write(make([]byte, 1024)) // two zero blocks
	return buf.Bytes()
}

func TestTarParseBasic(t *testing.T) {
	arc := buildArchive([]rawEntry{
		{name: "etc/", typ: '5', mode: 0755, uid: 0, gid: 0, mtime: 1700000000},
		{name: "etc/hostname", typ: '0', mode: 0644, uid: 1000, gid: 1000, size: 5, mtime: 1700000100, data: []byte("host\n")},
		{name: "etc/link", typ: '2', mode: 0777, link: "hostname"},
		{name: "dev/null", typ: '3', mode: 0666, devmaj: 1, devmin: 3},
		{name: "run/pipe", typ: '6', mode: 0644},
	})
	entries, err := scanAll(&memStream{b: arc})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 5 {
		t.Fatalf("entries = %d, want 5", len(entries))
	}
	f := entries[1]
	// Layout: dir header (0), file header (512), file data
	// (1024). DataOff points at the data, not the header.
	if f.Path != "etc/hostname" || f.Type != "file" || f.Size != 5 || f.UID != 1000 || f.DataOff != 1024 {
		t.Fatalf("file entry = %+v", f)
	}
	// DataOff must point at the file's bytes, not at the
	// header: read them back through the stream.
	got := make([]byte, 5)
	if _, err := (&memStream{b: arc}).ReadAt(got, f.DataOff); err != nil || string(got) != "host\n" {
		t.Fatalf("data at DataOff = %q, err %v", got, err)
	}
	if entries[2].Type != "symlink" || entries[2].Link != "hostname" {
		t.Fatalf("symlink = %+v", entries[2])
	}
	if entries[3].Type != "other" || entries[3].DevMajor != 1 || entries[3].DevMinor != 3 {
		t.Fatalf("char device = %+v", entries[3])
	}
	if entries[4].Type != "other" || entries[4].RawType != '6' {
		t.Fatalf("fifo = %+v", entries[4])
	}
}

func TestTarParsePaxAndLongNames(t *testing.T) {
	long := "a/very/long/path/that/exceeds/the/classic/one/hundred/byte/tar/header/name/field/limit/file.txt"
	arc := buildArchive([]rawEntry{
		{name: "x", typ: '0', mode: 0644, size: 3, data: []byte("pax"), paxRecs: []paxRec{
			{"path", long},
			{"uid", "4242"},
			{"mtime", "1700000200"},
		}},
		{name: long, typ: '0', mode: 0644, size: 3, data: []byte("gnu"), gnuLong: true},
	})
	entries, err := scanAll(&memStream{b: arc})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Path != long || entries[0].UID != 4242 || entries[0].Mtime != 1700000200 {
		t.Fatalf("pax entry = %+v", entries)
	}
	if entries[1].Path != long || string(arc[entries[1].DataOff:entries[1].DataOff+3]) != "gnu" {
		t.Fatalf("gnu longname entry = %+v", entries[1])
	}
}

func TestTarParseBase256(t *testing.T) {
	arc := buildArchive([]rawEntry{
		{name: "big", typ: '0', mode: 0644, size: 7, data: []byte("base256"), base256: true},
	})
	entries, err := scanAll(&memStream{b: arc})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Size != 7 {
		t.Fatalf("base256 entry = %+v", entries)
	}
}

func TestTarParseOldgnuSparse(t *testing.T) {
	// 5 fragments: 4 in the main header, 1 in an extension
	// block. Logical size 1000, stored 5+10+20+30+40=105.
	frags := []Fragment{
		{LogicalOff: 0, Length: 5},
		{LogicalOff: 100, Length: 10},
		{LogicalOff: 300, Length: 20},
		{LogicalOff: 500, Length: 30},
		{LogicalOff: 900, Length: 40},
	}
	data := bytes.Repeat([]byte("x"), 105)
	arc := buildArchive([]rawEntry{
		{name: "sparse", typ: 'S', mode: 0644, size: 105, realsize: 1000, oldgnu: frags, data: data},
	})
	entries, err := scanAll(&memStream{b: arc})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %d", len(entries))
	}
	e := entries[0]
	if e.Size != 1000 || e.StoredSize != 105 || len(e.Fragments) != 5 {
		t.Fatalf("sparse entry = %+v", e)
	}
	storedOffs := []int64{0, 5, 15, 35, 65}
	for i, f := range frags {
		if e.Fragments[i].LogicalOff != f.LogicalOff || e.Fragments[i].Length != f.Length || e.Fragments[i].StoredOff != storedOffs[i] {
			t.Fatalf("fragment %d = %+v, want logical %d len %d stored %d", i, e.Fragments[i], f.LogicalOff, f.Length, storedOffs[i])
		}
	}
	// DataOff must skip the extension block: header(512) +
	// extension(512) = 1024.
	if e.DataOff != 1024 {
		t.Fatalf("DataOff = %d, want 1024", e.DataOff)
	}
}

func TestTarParsePaxSparse01(t *testing.T) {
	// 0.1 style: GNU.sparse.map + numblocks + size. The map
	// lives in the extended header for 0.x (unlike 1.0).
	arc := buildArchive([]rawEntry{
		{name: "s01", typ: '0', mode: 0644, size: 150, data: bytes.Repeat([]byte("a"), 150), paxRecs: []paxRec{
			{"GNU.sparse.map", "0,100,200,50"},
			{"GNU.sparse.numblocks", "2"},
			{"GNU.sparse.size", "250"},
		}},
	})
	entries, err := scanAll(&memStream{b: arc})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Size != 250 || entries[0].StoredSize != 150 || len(entries[0].Fragments) != 2 {
		t.Fatalf("pax 0.1 entry = %+v", entries[0])
	}
}

// sparse10Case is one real-layout GNU sparse 1.0 entry: the
// 'x' header holds only records, the map is the first block(s)
// of the data section, and a trailing marker entry proves the
// scanner advances past map + fragments to the next header.
type sparse10Case struct {
	name     string
	paxName  string // GNU.sparse.name (real path)
	realsize int64
	mapNums  []int64
	fragData []byte // fragment bytes in map order
	wantFrag []Fragment
}

func runSparse10Case(t *testing.T, c sparse10Case) {
	t.Helper()
	fragSum := int64(0)
	for _, f := range c.wantFrag {
		fragSum += f.Length
	}
	arc := buildArchive([]rawEntry{
		{name: "GNUSparseFile.123/" + c.name, typ: '0', mode: 0644, data: c.fragData, paxRecs: []paxRec{
			{"GNU.sparse.major", "1"},
			{"GNU.sparse.minor", "0"},
			{"GNU.sparse.name", c.paxName},
			{"GNU.sparse.realsize", fmt.Sprintf("%d", c.realsize)},
		}, sparse10Map: c.mapNums},
		{name: "after.txt", typ: '0', mode: 0644, size: 5, data: []byte("after")},
	})
	entries, err := scanAll(&memStream{b: arc})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("%s: entries = %d, want 2", c.name, len(entries))
	}
	e := entries[0]
	if e.Path != c.paxName {
		t.Fatalf("%s: path = %q, want %q", c.name, e.Path, c.paxName)
	}
	if e.Type != "file" || e.Size != c.realsize || e.StoredSize != fragSum {
		t.Fatalf("%s: entry = %+v, want size %d stored %d", c.name, e, c.realsize, fragSum)
	}
	if len(e.Fragments) != len(c.wantFrag) {
		t.Fatalf("%s: fragments = %+v, want %+v", c.name, e.Fragments, c.wantFrag)
	}
	for i, f := range c.wantFrag {
		if e.Fragments[i] != f {
			t.Fatalf("%s: fragment %d = %+v, want %+v", c.name, i, e.Fragments[i], f)
		}
	}
	// DataOff must point at the first fragment's bytes, not
	// at the map block.
	if len(c.fragData) > 0 {
		got := make([]byte, 16)
		if _, err := (&memStream{b: arc}).ReadAt(got, e.DataOff); err != nil {
			t.Fatalf("%s: read at DataOff: %v", c.name, err)
		}
		if !bytes.Equal(got, c.fragData[:16]) {
			t.Fatalf("%s: data at DataOff = %q, want %q", c.name, got, c.fragData[:16])
		}
	}
	// The trailing entry must parse: the scanner advanced
	// past map + fragments exactly.
	if entries[1].Path != "after.txt" || string(arc[entries[1].DataOff:entries[1].DataOff+5]) != "after" {
		t.Fatalf("%s: trailing entry = %+v", c.name, entries[1])
	}
}

func TestTarParsePaxSparse10Real(t *testing.T) {
	// D-10.1 regression: real GNU tar 1.0 streams, reproduced
	// byte-for-byte from resident volumes (locale-archive,
	// secmod.db, lastlog) plus the shapes the failure list
	// implies (.so-like small hole, all-zero file, and a
	// multi-block map).
	t.Run("locale-archive", func(t *testing.T) {
		fragData := append(
			append(bytes.Repeat([]byte("A"), 12288),
				bytes.Repeat([]byte("B"), 4096)...),
			append(bytes.Repeat([]byte("C"), 4096),
				append(bytes.Repeat([]byte("D"), 4096),
					append(bytes.Repeat([]byte("E"), 4096),
						bytes.Repeat([]byte("F"), 2946528)...)...)...)...)
		runSparse10Case(t, sparse10Case{
			name: "locale-archive", paxName: "usr/lib/locale/locale-archive", realsize: 3048928,
			mapNums:  []int64{7, 0, 12288, 16384, 4096, 65536, 4096, 77824, 4096, 90112, 4096, 102400, 2946528, 3048928, 0},
			fragData: fragData,
			wantFrag: []Fragment{
				{LogicalOff: 0, StoredOff: 0, Length: 12288},
				{LogicalOff: 16384, StoredOff: 12288, Length: 4096},
				{LogicalOff: 65536, StoredOff: 16384, Length: 4096},
				{LogicalOff: 77824, StoredOff: 20480, Length: 4096},
				{LogicalOff: 90112, StoredOff: 24576, Length: 4096},
				{LogicalOff: 102400, StoredOff: 28672, Length: 2946528},
			},
		})
	})
	t.Run("secmod-no-terminator", func(t *testing.T) {
		// Count pairs, all real: not every GNU tar emits the
		// final (end, 0) pair (older tars do not).
		fragData := append(bytes.Repeat([]byte("a"), 512),
			append(bytes.Repeat([]byte("b"), 512),
				bytes.Repeat([]byte("c"), 4608)...)...)
		runSparse10Case(t, sparse10Case{
			name: "secmod.db", paxName: "etc/openldap/certs/secmod.db", realsize: 16384,
			mapNums:  []int64{3, 0, 512, 8192, 512, 11776, 4608},
			fragData: fragData,
			wantFrag: []Fragment{
				{LogicalOff: 0, StoredOff: 0, Length: 512},
				{LogicalOff: 8192, StoredOff: 512, Length: 512},
				{LogicalOff: 11776, StoredOff: 1024, Length: 4608},
			},
		})
	})
	t.Run("lastlog-small", func(t *testing.T) {
		fragData := append(bytes.Repeat([]byte("x"), 8192),
			bytes.Repeat([]byte("y"), 4988)...)
		runSparse10Case(t, sparse10Case{
			name: "lastlog", paxName: "var/log/lastlog", realsize: 291708,
			mapNums:  []int64{3, 16384, 8192, 286720, 4988, 291708, 0},
			fragData: fragData,
			wantFrag: []Fragment{
				{LogicalOff: 16384, StoredOff: 0, Length: 8192},
				{LogicalOff: 286720, StoredOff: 8192, Length: 4988},
			},
		})
	})
	t.Run("so-small-hole", func(t *testing.T) {
		// A mostly-regular file with one small hole, as GNU
		// tar marks .so/.db files sparse.
		fragData := append(bytes.Repeat([]byte("s"), 50000),
			bytes.Repeat([]byte("t"), 20000)...)
		runSparse10Case(t, sparse10Case{
			name: "libfoo.so.1", paxName: "usr/lib/libfoo.so.1", realsize: 70100,
			mapNums:  []int64{3, 0, 50000, 50100, 20000, 70100, 0},
			fragData: fragData,
			wantFrag: []Fragment{
				{LogicalOff: 0, StoredOff: 0, Length: 50000},
				{LogicalOff: 50100, StoredOff: 50000, Length: 20000},
			},
		})
	})
	t.Run("all-zero", func(t *testing.T) {
		// An all-zero file's map is a single (realsize, 0)
		// pair: no fragments, the whole file is a hole.
		runSparse10Case(t, sparse10Case{
			name: "zero.bin", paxName: "var/zero.bin", realsize: 1048576,
			mapNums:  []int64{1, 1048576, 0},
			fragData: nil,
			wantFrag: nil,
		})
	})
	t.Run("multi-block-map", func(t *testing.T) {
		// 80 fragments: the map text exceeds one block, so
		// the parser must span blocks (and skip two of them
		// for DataOff).
		var mapNums []int64
		mapNums = append(mapNums, 81)
		var fragData []byte
		var wantFrag []Fragment
		var stored int64
		for i := int64(0); i < 80; i++ {
			off := i * 1024
			mapNums = append(mapNums, off, 16)
			fragData = append(fragData, bytes.Repeat([]byte{byte('a' + i%26)}, 16)...)
			wantFrag = append(wantFrag, Fragment{LogicalOff: off, StoredOff: stored, Length: 16})
			stored += 16
		}
		mapNums = append(mapNums, 80*1024, 0)
		runSparse10Case(t, sparse10Case{
			name: "many.bin", paxName: "var/many.bin", realsize: 80 * 1024,
			mapNums: mapNums, fragData: fragData, wantFrag: wantFrag,
		})
	})
}

// TestParseEntryAtSparse10 pins the catalog fast path to the
// same fix: buildFromCatalog parses each entry at its catalog
// offset through parseEntryAt, which runs the same resolve()
// as the full scan. A 1.0 entry must therefore yield identical
// fragments through both paths (the full buildFromCatalog
// case is covered in mindex_test.go).
func TestParseEntryAtSparse10(t *testing.T) {
	fragData := append(bytes.Repeat([]byte("p"), 512),
		bytes.Repeat([]byte("q"), 512)...)
	arc := buildArchive([]rawEntry{
		{name: "GNUSparseFile.7/s.db", typ: '0', mode: 0644, data: fragData, paxRecs: []paxRec{
			{"GNU.sparse.major", "1"},
			{"GNU.sparse.minor", "0"},
			{"GNU.sparse.name", "etc/s.db"},
			{"GNU.sparse.realsize", "16384"},
		}, sparse10Map: []int64{2, 0, 512, 8192, 512}},
	})
	// Entry chain starts at 0: 'x' header (512) + 'x' data
	// (512) + real header (512) = map at 1536.
	te, err := parseEntryAt(&memStream{b: arc}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if te.Path != "etc/s.db" || te.Size != 16384 || te.StoredSize != 1024 || len(te.Fragments) != 2 {
		t.Fatalf("parseEntryAt sparse 1.0 = %+v", te)
	}
	if te.DataOff != 1536+512 {
		t.Fatalf("parseEntryAt DataOff = %d, want %d (past the map block)", te.DataOff, 1536+512)
	}
	if te.Fragments[1].LogicalOff != 8192 || te.Fragments[1].StoredOff != 512 {
		t.Fatalf("parseEntryAt fragments = %+v", te.Fragments)
	}
}

func TestTarParseCorrupt(t *testing.T) {
	arc := buildArchive([]rawEntry{
		{name: "ok", typ: '0', mode: 0644, size: 2, data: []byte("ok")},
	})
	// Corrupt the checksum: flip a byte in the name.
	bad := append([]byte(nil), arc...)
	bad[0] = 'X'
	if _, err := scanAll(&memStream{b: bad}); err == nil {
		t.Fatal("bad checksum: want error")
	}
	// Truncate mid-data.
	if _, err := scanAll(&memStream{b: arc[:512+1]}); err == nil {
		t.Fatal("truncated archive: want error")
	}
	// A single zero block followed by a real entry is damage,
	// not a clean end.
	var buf bytes.Buffer
	buf.Write(arc[:512+512]) // first entry + its data block
	buf.Write(make([]byte, 512))
	buf.Write(arc[:512]) // a header where the second zero block should be
	if _, err := scanAll(&memStream{b: buf.Bytes()}); err == nil {
		t.Fatal("zero block then header: want error")
	}
}
