package altmount

// Low-level tar stream parsing for mounts.
//
// The mount index needs more than archive/tar's high-level view:
// the exact byte offset where each entry's data starts (DataOff)
// in the UNCOMPRESSED stream, numeric uid/gid, device numbers,
// and true sparse extents. archive/tar hides all three (it
// expands sparse content, and its header offsets name the first
// block of an entry's header chain, not its data). So this file
// parses 512-byte header blocks directly.
//
// DataOff is the offset where an entry's file content starts:
// just past its complete header chain (the real header, plus
// any pax extended header, GNU longname/longlink blocks, and
// old-GNU sparse extension blocks belonging to it), and, for
// pax sparse 1.0 entries, just past the sparse map block(s)
// that GNU tar stores at the start of the data section (see
// parsePAXSparse10). It is NEVER computed as headerOff+512:
// a pax header's data, a long name, sparse extensions, or a
// sparse 1.0 map all push the content further out, and
// guessing wrong serves the wrong bytes.
//
// Supported header forms: ustar/V7 (plain and prefix), GNU
// longname ('L') and longlink ('K'), pax extended ('x') and
// global ('g') headers, old-GNU sparse ('S', with extension
// blocks) and pax sparse 0.0/0.1/1.0. Numeric fields accept
// octal ASCII and base-256 (GNU large-number) encodings.
// Header checksums are verified; a bad checksum, a dangling
// hardlink, or a malformed sparse map fails the parse — a
// mount never serves bytes from a stream it cannot account
// for exactly.

import (
	"bytes"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/dengweiquan/altroot/internal/backup"
)

const tarBlock = 512

// Fragment is one stored data fragment of a (possibly sparse)
// file: LogicalOff..LogicalOff+Length of the logical file live
// at DataOff+StoredOff.. in the tar stream. Fragments are
// stored in logical order, contiguously from StoredOff 0.
type Fragment struct {
	LogicalOff int64
	StoredOff  int64
	Length     int64
}

// TarEntry is one real tar entry, fully resolved.
type TarEntry struct {
	Path     string // normalized; "" for the archive root entry (skipped by callers)
	Type     string // "file" | "dir" | "symlink" | "hardlink" | "other"
	RawType  byte
	Size     int64  // logical size (files; sparse files: the expanded size)
	Mode     uint32 // permission + setuid/setgid/sticky bits from the header
	UID      int
	GID      int
	Mtime    int64
	Link     string // symlink target verbatim; hardlink target normalized
	DevMajor int64
	DevMinor int64
	DataOff  int64 // tar-stream offset where the entry's content starts (pax sparse 1.0: first fragment, past the map)
	// StoredSize is the bytes the entry occupies in the stream
	// after DataOff (before 512-padding): Size for regular
	// files, the fragment sum for sparse files, 0 for entries
	// without data.
	StoredSize int64
	Fragments  []Fragment // non-nil only for sparse files
	Seq        int        // ordinal among real entries (root entries included)
	HeaderOff  int64      // offset of the first header block of the chain
}

// readAtStream is the positioned readable a scanner works on.
type readAtStream interface {
	ReadAt(p []byte, off int64) (int, error)
	Size() int64
}

// tarScanner walks a tar stream sequentially, parsing one
// entry chain per Next call.
type tarScanner struct {
	s   readAtStream
	pos int64 // next header-chain offset
	seq int
}

// newTarScanner returns a scanner over a stream.
func newTarScanner(s readAtStream) *tarScanner {
	return &tarScanner{s: s}
}

// readBlock reads one full 512-byte block at off.
func (sc *tarScanner) readBlock(off int64) ([tarBlock]byte, error) {
	var b [tarBlock]byte
	n, err := sc.s.ReadAt(b[:], off)
	if err != nil && err != io.EOF {
		return b, fmt.Errorf("读 tar 头失败（偏移 %d）: %v", off, err)
	}
	if n != tarBlock {
		return b, fmt.Errorf("tar 流在偏移 %d 处截断（剩 %d 字节，不足一个头块）", off, n)
	}
	return b, nil
}

// isZeroBlock reports whether a block is all NUL.
func isZeroBlock(b [tarBlock]byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

// parseNumeric parses a tar numeric field: octal ASCII
// (leading spaces/zeros, NUL/space terminated) or base-256
// (first byte 0x80, big-endian two's complement).
func parseNumeric(f []byte) (int64, error) {
	if len(f) == 0 {
		return 0, fmt.Errorf("空数字字段")
	}
	if f[0]&0x80 != 0 {
		// Base-256: ignore the marker bit, big-endian.
		var n int64
		for i, c := range f {
			if i == 0 {
				c &^= 0x80
			}
			n = n<<8 | int64(c)
		}
		return n, nil
	}
	s := strings.Trim(string(f), "\x00 ")
	if s == "" {
		return 0, nil
	}
	// GNU tar may pad with spaces inside; strip them.
	s = strings.ReplaceAll(s, " ", "")
	n, err := strconv.ParseInt(s, 8, 64)
	if err != nil {
		return 0, fmt.Errorf("数字字段 %q 不是八进制: %v", s, err)
	}
	return n, nil
}

// parseString reads a NUL-terminated string field.
func parseString(f []byte) string {
	if i := strings.IndexByte(string(f), 0); i >= 0 {
		return string(f[:i])
	}
	return string(f)
}

// verifyChecksum checks a header block's checksum: the sum of
// all bytes with the checksum field itself as spaces must
// equal the stored value (unsigned or signed byte sum — old
// tars differ, GNU tar accepts both).
func verifyChecksum(b [tarBlock]byte) error {
	var unsigned, signed int64
	for i, c := range b {
		if i >= 148 && i < 156 {
			c = ' '
		}
		unsigned += int64(c)
		signed += int64(int8(c))
	}
	stored, err := parseNumeric(b[148:156])
	if err != nil {
		return fmt.Errorf("校验和字段无法解析: %v", err)
	}
	if stored != unsigned && stored != signed {
		return fmt.Errorf("头校验和不符（存 %d，算 %d/%d）", stored, unsigned, signed)
	}
	return nil
}

// headerChain is the parsed result of one entry's header
// blocks, before path/link/size resolution.
type headerChain struct {
	real     [tarBlock]byte // the real header block
	dataOff  int64          // offset just past the whole chain
	longName string
	longLink string
	pax      map[string]string
}

// parseChainAt parses one entry chain starting at off and
// returns the chain plus the offset where the chain started.
// It consumes pax/global/longname/longlink/sparse-extension
// blocks as part of the chain. A zero block at off is NOT an
// entry: the caller handles end-of-archive before calling.
func (sc *tarScanner) parseChainAt(off int64) (*headerChain, error) {
	ch := &headerChain{pax: map[string]string{}}
	pos := off
	for {
		blk, err := sc.readBlock(pos)
		if err != nil {
			return nil, err
		}
		if isZeroBlock(blk) {
			return nil, fmt.Errorf("偏移 %d 处遇到空块，不是一个条目头", off)
		}
		if err := verifyChecksum(blk); err != nil {
			return nil, fmt.Errorf("偏移 %d 处 %v", pos, err)
		}
		flag := blk[156]
		switch flag {
		case 'L', 'K', 'x', 'g':
			// Data blocks of this pseudo-header.
			size, err := parseNumeric(blk[124:136])
			if err != nil {
				return nil, fmt.Errorf("偏移 %d 处伪头大小无法解析: %v", pos, err)
			}
			if size < 0 || size > 64<<20 {
				return nil, fmt.Errorf("偏移 %d 处伪头大小不合法: %d", pos, size)
			}
			dataBlocks := (size + tarBlock - 1) / tarBlock
			data := make([]byte, 0, dataBlocks*tarBlock)
			for i := int64(0); i < dataBlocks; i++ {
				db, err := sc.readBlock(pos + tarBlock + i*tarBlock)
				if err != nil {
					return nil, err
				}
				data = append(data, db[:]...)
			}
			payload := data[:size]
			switch flag {
			case 'L':
				ch.longName = parseString(payload)
			case 'K':
				ch.longLink = parseString(payload)
			case 'x':
				recs, err := parsePAXRecords(payload)
				if err != nil {
					return nil, fmt.Errorf("偏移 %d 处 pax 记录无法解析: %v", pos, err)
				}
				for k, v := range recs {
					ch.pax[k] = v
				}
			case 'g':
				// Global headers carry no per-file data.
			}
			pos += tarBlock + dataBlocks*tarBlock
		default:
			ch.real = blk
			ch.dataOff = pos + tarBlock
			// Old-GNU sparse extension blocks belong to
			// this entry's chain, not its data.
			if flag == 'S' {
				ext, err := sc.sparseExtBlocks(pos, blk)
				if err != nil {
					return nil, err
				}
				ch.dataOff += int64(ext) * tarBlock
			}
			return ch, nil
		}
	}
}

// sparseExtBlocks counts the extension blocks following an
// old-GNU sparse header: it walks the isExtended chain,
// validating each extension block's shape (checksum is NOT
// required on extension blocks — GNU tar does not checksum
// them — but the map entries must parse).
func (sc *tarScanner) sparseExtBlocks(headerPos int64, first [tarBlock]byte) (int, error) {
	// The main header's map: 4 entries at 386, isExtended at
	// 482. Extension blocks: 21 entries each, isExtended at
	// 504.
	count := 0
	isExt := first[482]
	pos := headerPos
	for isExt != 0 {
		pos += tarBlock
		blk, err := sc.readBlock(pos)
		if err != nil {
			return 0, err
		}
		// Validate the extension block's entries parse.
		for i := 0; i < 21; i++ {
			e := blk[i*24 : i*24+24]
			if e[0] == 0 {
				break
			}
			if _, err := parseNumeric(e[0:12]); err != nil {
				return 0, fmt.Errorf("偏移 %d 处稀疏扩展块条目无法解析: %v", pos, err)
			}
			if _, err := parseNumeric(e[12:24]); err != nil {
				return 0, fmt.Errorf("偏移 %d 处稀疏扩展块条目无法解析: %v", pos, err)
			}
		}
		count++
		isExt = blk[504]
		if count > 1<<20 {
			return 0, fmt.Errorf("稀疏扩展块过多，疑似损坏")
		}
	}
	return count, nil
}

// parsePAXRecords parses "<len> <key>=<value>\n" records.
// Parsing stops at the first byte that cannot start a record
// (NUL padding to the block boundary).
func parsePAXRecords(data []byte) (map[string]string, error) {
	out := map[string]string{}
	pos := 0
	for pos < len(data) {
		if data[pos] == 0 {
			// NUL padding to the block boundary.
			break
		}
		// Length prefix: decimal digits then a space.
		i := pos
		for i < len(data) && data[i] >= '0' && data[i] <= '9' {
			i++
		}
		if i == pos || i >= len(data) || data[i] != ' ' {
			break // not a record: leftover for the caller
		}
		n, err := strconv.Atoi(string(data[pos:i]))
		if err != nil || n <= 0 || pos+n > len(data) {
			return nil, fmt.Errorf("pax 记录长度不合法（偏移 %d）", pos)
		}
		rec := data[i+1 : pos+n]
		if len(rec) == 0 || rec[len(rec)-1] != '\n' {
			return nil, fmt.Errorf("pax 记录缺换行（偏移 %d）", pos)
		}
		kv := rec[:len(rec)-1]
		eq := strings.IndexByte(string(kv), '=')
		if eq < 0 {
			return nil, fmt.Errorf("pax 记录缺 =（偏移 %d）", pos)
		}
		out[string(kv[:eq])] = string(kv[eq+1:])
		pos += n
	}
	return out, nil
}

// resolve turns a header chain into a TarEntry (without
// consuming data blocks). dataOff is the chain's data start.
func (sc *tarScanner) resolve(ch *headerChain, headerOff int64, seq int) (*TarEntry, error) {
	blk := ch.real
	e := &TarEntry{Seq: seq, HeaderOff: headerOff, DataOff: ch.dataOff}
	e.RawType = blk[156]

	// Path: pax path > longname > ustar prefix+name.
	name := parseString(blk[0:100])
	if prefix := parseString(blk[345:500]); prefix != "" {
		name = prefix + "/" + name
	}
	if ch.longName != "" {
		name = ch.longName
	}
	if v, ok := ch.pax["path"]; ok {
		name = v
	}
	if v, ok := ch.pax["GNU.sparse.name"]; ok && v != "" {
		name = v
	}
	e.Path = backup.NormalizeTarPath(name)

	// Link: pax linkpath > longlink > header linkname.
	link := parseString(blk[157:257])
	if ch.longLink != "" {
		link = ch.longLink
	}
	if v, ok := ch.pax["linkpath"]; ok {
		link = v
	}
	e.Link = link

	// Numerics: pax overrides header.
	var err error
	if e.Mode, err = parseMode(blk[100:108]); err != nil {
		return nil, fmt.Errorf("条目 %q mode 无法解析: %v", e.Path, err)
	}
	e.UID, e.GID, e.Mtime = 0, 0, 0
	if v, err := parseNumeric(blk[108:116]); err == nil {
		e.UID = int(v)
	}
	if v, err := parseNumeric(blk[116:124]); err == nil {
		e.GID = int(v)
	}
	if v, err := parseNumeric(blk[136:148]); err == nil {
		e.Mtime = v
	}
	if v, ok := ch.pax["uid"]; ok {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			e.UID = int(n)
		}
	}
	if v, ok := ch.pax["gid"]; ok {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			e.GID = int(n)
		}
	}
	if v, ok := ch.pax["mtime"]; ok {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			e.Mtime = int64(f)
		}
	}
	if v, err := parseNumeric(blk[329:337]); err == nil {
		e.DevMajor = v
	}
	if v, err := parseNumeric(blk[337:345]); err == nil {
		e.DevMinor = v
	}

	// Size: pax size overrides the header field. headerSize
	// keeps the raw header field: for pax sparse 1.0 GNU tar
	// sets it to map block(s) + fragment bytes, which the
	// sparse cross-check below relies on.
	size, err := parseNumeric(blk[124:136])
	if err != nil {
		return nil, fmt.Errorf("条目 %q 大小无法解析: %v", e.Path, err)
	}
	headerSize := size
	if v, ok := ch.pax["size"]; ok {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			size = n
		}
	}
	if size < 0 {
		return nil, fmt.Errorf("条目 %q 大小为负: %d", e.Path, size)
	}

	// Type + sparse.
	switch e.RawType {
	case 0, '0', '7':
		e.Type = "file"
		e.Size = size
		e.StoredSize = size
	case '5':
		e.Type = "dir"
	case '2':
		e.Type = "symlink"
	case '1':
		e.Type = "hardlink"
		e.Link = backup.NormalizeTarPath(e.Link)
	case '3', '4', '6':
		e.Type = "other" // char, block, fifo
	case 'S':
		// Old-GNU sparse: header size = stored bytes,
		// realsize = logical size, map in the header chain.
		frags, err := sc.oldGNUSparseMap(headerOff, blk)
		if err != nil {
			return nil, fmt.Errorf("条目 %q 稀疏映射无法解析: %v", e.Path, err)
		}
		realsize, err := parseNumeric(blk[483:495])
		if err != nil {
			return nil, fmt.Errorf("条目 %q 稀疏实际大小无法解析: %v", e.Path, err)
		}
		if err := validateFragments(frags, realsize, size); err != nil {
			return nil, fmt.Errorf("条目 %q 稀疏映射无效: %v", e.Path, err)
		}
		e.Type = "file"
		e.Size = realsize
		e.StoredSize = size
		e.Fragments = frags
	default:
		// Unknown typeflags (volume headers, dump dirs,
		// vendor extensions): keep the entry visible as
		// "other" and consume its data to stay aligned.
		e.Type = "other"
		e.Size = 0
		e.StoredSize = size
	}

	// Pax sparse overrides the header-derived shape.
	if _, ok := ch.pax["GNU.sparse.major"]; ok || ch.pax["GNU.sparse.map"] != "" {
		if e.Type != "file" && e.Type != "other" {
			return nil, fmt.Errorf("条目 %q 带稀疏映射但不是文件", e.Path)
		}
		major, minor := ch.pax["GNU.sparse.major"], ch.pax["GNU.sparse.minor"]
		switch {
		case major == "1" && minor == "0":
			frags, logical, mapBytes, err := sc.parsePAXSparse10(ch)
			if err != nil {
				return nil, fmt.Errorf("条目 %q pax 稀疏映射无法解析: %v", e.Path, err)
			}
			stored := int64(0)
			for _, f := range frags {
				stored += f.Length
			}
			// Cross-check against the real header's size
			// field: GNU tar sets it to map block(s) +
			// fragment bytes. A mismatch means the map
			// was misread and the entry must not be served.
			if mapBytes+stored != headerSize {
				return nil, fmt.Errorf("条目 %q pax 稀疏映射与头大小不符（映射 %d + 片 %d ≠ 头 %d）", e.Path, mapBytes, stored, headerSize)
			}
			if err := validateFragments(frags, logical, stored); err != nil {
				return nil, fmt.Errorf("条目 %q pax 稀疏映射无效: %v", e.Path, err)
			}
			e.Type = "file"
			e.Size = logical
			// Fragments start past the map block(s): DataOff
			// is the first fragment, not the map.
			e.DataOff = ch.dataOff + mapBytes
			e.StoredSize = stored
			e.Fragments = frags
		case major == "0" && (minor == "0" || minor == "1") || (major == "" && minor == "" && ch.pax["GNU.sparse.map"] != ""):
			frags, logical, err := parsePAXSparse01(ch.pax)
			if err != nil {
				return nil, fmt.Errorf("条目 %q pax 稀疏映射无法解析: %v", e.Path, err)
			}
			stored := int64(0)
			for _, f := range frags {
				stored += f.Length
			}
			if err := validateFragments(frags, logical, stored); err != nil {
				return nil, fmt.Errorf("条目 %q pax 稀疏映射无效: %v", e.Path, err)
			}
			e.Type = "file"
			e.Size = logical
			e.StoredSize = stored
			e.Fragments = frags
		default:
			return nil, fmt.Errorf("条目 %q 未知的 pax 稀疏版本 %q.%q", e.Path, major, minor)
		}
	}
	return e, nil
}

// parseMode parses the mode field (octal ASCII or base-256).
func parseMode(f []byte) (uint32, error) {
	n, err := parseNumeric(f)
	if err != nil {
		return 0, err
	}
	if n < 0 || n > 0o7777 {
		return 0, fmt.Errorf("mode %d 超出范围", n)
	}
	return uint32(n), nil
}

// oldGNUSparseMap reads the sparse map for an old-GNU sparse
// entry: the main header's 4 entries, then extension blocks
// (21 entries each) while isExtended is set. Stored offsets
// are assigned contiguously from 0 in map order.
func (sc *tarScanner) oldGNUSparseMap(headerOff int64, first [tarBlock]byte) ([]Fragment, error) {
	var frags []Fragment
	stored := int64(0)
	add := func(off, length int64) {
		frags = append(frags, Fragment{LogicalOff: off, StoredOff: stored, Length: length})
		stored += length
	}
	// Main header entries at 386.
	for i := 0; i < 4; i++ {
		e := first[386+i*24 : 386+i*24+24]
		if e[0] == 0 {
			break
		}
		off, err1 := parseNumeric(e[0:12])
		length, err2 := parseNumeric(e[12:24])
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("主头稀疏条目 %d 无法解析", i)
		}
		add(off, length)
	}
	isExt := first[482]
	pos := headerOff
	for isExt != 0 {
		pos += tarBlock
		blk, err := sc.readBlock(pos)
		if err != nil {
			return nil, err
		}
		for i := 0; i < 21; i++ {
			e := blk[i*24 : i*24+24]
			if e[0] == 0 {
				break
			}
			off, err1 := parseNumeric(e[0:12])
			length, err2 := parseNumeric(e[12:24])
			if err1 != nil || err2 != nil {
				return nil, fmt.Errorf("扩展头稀疏条目 %d 无法解析", i)
			}
			add(off, length)
		}
		isExt = blk[504]
	}
	return frags, nil
}

// parsePAXSparse01 resolves pax sparse 0.0/0.1 records (the
// map lives in the extended header as GNU.sparse.map +
// GNU.sparse.numblocks) into fragments + the logical size.
func parsePAXSparse01(pax map[string]string) ([]Fragment, int64, error) {
	logicalStr := pax["GNU.sparse.size"]
	if logicalStr == "" {
		logicalStr = pax["GNU.sparse.realsize"]
	}
	if logicalStr == "" {
		return nil, 0, fmt.Errorf("缺 GNU.sparse.size/realsize")
	}
	logical, err := strconv.ParseInt(logicalStr, 10, 64)
	if err != nil {
		return nil, 0, fmt.Errorf("GNU.sparse.size 不是数字: %q", logicalStr)
	}
	numStr := pax["GNU.sparse.numblocks"]
	num, err := strconv.ParseInt(numStr, 10, 64)
	if err != nil {
		return nil, 0, fmt.Errorf("GNU.sparse.numblocks 不是数字: %q", numStr)
	}
	raw := strings.Split(pax["GNU.sparse.map"], ",")
	if len(raw) == 1 && raw[0] == "" {
		raw = raw[:0]
	}
	if int64(len(raw)) != 2*num {
		return nil, 0, fmt.Errorf("稀疏映射条数（%d）与 numblocks（%d）不符", len(raw)/2, num)
	}
	var frags []Fragment
	stored := int64(0)
	for i := int64(0); i < num; i++ {
		off, err1 := strconv.ParseInt(raw[2*i], 10, 64)
		length, err2 := strconv.ParseInt(raw[2*i+1], 10, 64)
		if err1 != nil || err2 != nil {
			return nil, 0, fmt.Errorf("稀疏映射条目不是数字")
		}
		frags = append(frags, Fragment{LogicalOff: off, StoredOff: stored, Length: length})
		stored += length
	}
	return frags, logical, nil
}

// maxSparse10MapBlocks bounds the map a corrupt entry can
// make the scanner read: 32 MiB of map text is orders of
// magnitude beyond any real fragment count.
const maxSparse10MapBlocks = 1 << 16

// parsePAXSparse10 resolves a pax sparse 1.0 entry. Real GNU
// tar stores the 1.0 map NOT in the extended header (the 'x'
// data holds only records: major/minor/name/realsize plus
// timestamps) but as the first block(s) of the file's data
// section: decimal lines (count, then offset/length pairs),
// NUL-padded to a 512-byte boundary, followed by the fragment
// bytes. The real header's name is the GNUSparseFile form;
// the pax GNU.sparse.name record carries the real path (the
// caller resolves that before this runs).
//
// It returns the data fragments (zero-length pairs carry no
// bytes and are skipped: GNU tar emits a final (end, 0) pair,
// and an all-zero file's map is a single (realsize, 0) pair),
// the logical size, and the map's byte span (a whole number
// of 512-byte blocks, so the caller can skip past it to the
// first fragment).
func (sc *tarScanner) parsePAXSparse10(ch *headerChain) ([]Fragment, int64, int64, error) {
	logicalStr := ch.pax["GNU.sparse.size"]
	if logicalStr == "" {
		logicalStr = ch.pax["GNU.sparse.realsize"]
	}
	if logicalStr == "" {
		return nil, 0, 0, fmt.Errorf("缺 GNU.sparse.size/realsize")
	}
	logical, err := strconv.ParseInt(logicalStr, 10, 64)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("GNU.sparse.size 不是数字: %q", logicalStr)
	}
	// Lines accumulate across blocks: a map line may straddle
	// a block boundary, so lines completed in earlier blocks
	// must survive into later iterations (buf keeps only the
	// tail after the last newline seen so far).
	var buf []byte
	var lines []string
	var blocks int64
	var pairs [][2]int64
	for {
		if blocks >= maxSparse10MapBlocks {
			return nil, 0, 0, fmt.Errorf("稀疏 1.0 映射过大")
		}
		blk, err := sc.readBlock(ch.dataOff + blocks*tarBlock)
		if err != nil {
			return nil, 0, 0, err
		}
		buf = append(buf, blk[:]...)
		blocks++
		for {
			i := bytes.IndexByte(buf, '\n')
			if i < 0 {
				break
			}
			lines = append(lines, string(buf[:i]))
			buf = buf[i+1:]
		}
		if len(lines) < 1 {
			continue
		}
		count, err := strconv.ParseInt(lines[0], 10, 64)
		if err != nil || count < 0 || count > 1<<20 {
			return nil, 0, 0, fmt.Errorf("稀疏 1.0 映射条数不合法: %q", lines[0])
		}
		if int64(len(lines)) < 1+2*count {
			continue
		}
		// All pairs present. The map ends at the pair count:
		// any complete line past it, or any non-NUL byte in
		// the tail, means the map was misread (GNU tar pads
		// the map to a block boundary and starts fragment
		// data on a fresh block).
		if int64(len(lines)) != 1+2*count {
			return nil, 0, 0, fmt.Errorf("稀疏 1.0 映射后有多余行")
		}
		for _, c := range buf {
			if c != 0 {
				return nil, 0, 0, fmt.Errorf("稀疏 1.0 映射后有非填充字节")
			}
		}
		for i := int64(0); i < count; i++ {
			off, err1 := strconv.ParseInt(lines[1+2*i], 10, 64)
			length, err2 := strconv.ParseInt(lines[2+2*i], 10, 64)
			if err1 != nil || err2 != nil {
				return nil, 0, 0, fmt.Errorf("稀疏 1.0 映射条目不是数字")
			}
			pairs = append(pairs, [2]int64{off, length})
		}
		break
	}
	var frags []Fragment
	stored := int64(0)
	for _, pr := range pairs {
		if pr[1] <= 0 {
			continue // zero-length pair: terminator, no bytes
		}
		frags = append(frags, Fragment{LogicalOff: pr[0], StoredOff: stored, Length: pr[1]})
		stored += pr[1]
	}
	return frags, logical, blocks * tarBlock, nil
}

// validateFragments checks a sparse map: fragments sorted by
// logical offset, non-overlapping, inside the logical size,
// stored contiguously from 0, and summing to storedSize.
func validateFragments(frags []Fragment, logical, stored int64) error {
	if logical < 0 || stored < 0 {
		return fmt.Errorf("大小为负")
	}
	var prevEnd, wantStored int64
	for i, f := range frags {
		if f.Length <= 0 {
			return fmt.Errorf("第 %d 片长度不合法: %d", i, f.Length)
		}
		if f.LogicalOff < prevEnd {
			return fmt.Errorf("第 %d 片与前片重叠或乱序", i)
		}
		if f.LogicalOff+f.Length > logical {
			return fmt.Errorf("第 %d 片超出文件大小", i)
		}
		if f.StoredOff != wantStored {
			return fmt.Errorf("第 %d 片存储偏移不连续", i)
		}
		prevEnd = f.LogicalOff + f.Length
		wantStored += f.Length
	}
	if wantStored != stored {
		return fmt.Errorf("片大小合计 %d 与存储大小 %d 不符", wantStored, stored)
	}
	return nil
}

// Next parses the next real entry, advancing past its data
// blocks. It returns io.EOF at the archive end (two zero
// blocks, or a clean stream end at an entry boundary).
func (sc *tarScanner) Next() (*TarEntry, error) {
	for {
		// End-of-stream at a boundary is a clean end (tolerates
		// backups cut short inside final padding).
		if sc.pos >= sc.s.Size() {
			return nil, io.EOF
		}
		blk, err := sc.readBlock(sc.pos)
		if err != nil {
			return nil, err
		}
		if isZeroBlock(blk) {
			// Need a second zero block for a proper end.
			next, err := sc.readBlock(sc.pos + tarBlock)
			if err != nil {
				// Stream ends inside the end marker: if the
				// remainder is all zeros, accept it.
				if sc.pos+tarBlock < sc.s.Size() {
					return nil, err
				}
				return nil, io.EOF
			}
			if !isZeroBlock(next) {
				return nil, fmt.Errorf("偏移 %d 处单个空块后不是空块，归档损坏", sc.pos)
			}
			return nil, io.EOF
		}
		headerOff := sc.pos
		ch, err := sc.parseChainAt(sc.pos)
		if err != nil {
			return nil, err
		}
		e, err := sc.resolve(ch, headerOff, sc.seq)
		sc.seq++
		if err != nil {
			return nil, err
		}
		// Advance past data blocks (512-padded stored bytes).
		dataBlocks := (e.StoredSize + tarBlock - 1) / tarBlock
		sc.pos = e.DataOff + dataBlocks*tarBlock
		if sc.pos > sc.s.Size() {
			return nil, fmt.Errorf("条目 %q 的数据超出流末尾", e.Path)
		}
		return e, nil
	}
}

// scanAll parses every entry of the stream.
func scanAll(s readAtStream) ([]*TarEntry, error) {
	sc := newTarScanner(s)
	var out []*TarEntry
	for {
		e, err := sc.Next()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
}

// parseEntryAt parses the single entry chain starting at off
// (the catalog fast path): it resolves DataOff and all
// attributes without scanning the rest of the stream.
func parseEntryAt(s readAtStream, off int64) (*TarEntry, error) {
	sc := newTarScanner(s)
	sc.pos = off
	ch, err := sc.parseChainAt(off)
	if err != nil {
		return nil, err
	}
	return sc.resolve(ch, off, 0)
}
