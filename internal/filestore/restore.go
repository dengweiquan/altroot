package filestore

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/dengweiquan/altroot/internal/backup"
	"github.com/dengweiquan/altroot/internal/chunk"
)

func unixToTime(sec int64) time.Time { return time.Unix(sec, 0) }

// StoreChunk returns a chunk's stored form: gzip-compressed
// unless compress is false (then the raw bytes).
func StoreChunk(raw []byte, compress bool) []byte {
	if !compress {
		return raw
	}
	var buf bytes.Buffer
	gw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	_, _ = gw.Write(raw)
	_ = gw.Close()
	return buf.Bytes()
}

// UploadChunks re-reads and re-chunks one file, producing the
// stored form of every chunk still in missing and handing it to
// put (which uploads it and returns the server-recorded stored
// size). Successfully uploaded hashes are removed from missing,
// so a chunk shared by several files uploads once. Each chunk
// reference in e is stamped with its final Compressed flag and
// stored size (put's answer for uploaded chunks; the raw-size
// placeholder for chunks the server already had — the server's
// commit re-stamps those from the pool itself).
func UploadChunks(e *backup.FileEntry, missing map[string]bool, compress bool,
	p chunk.Params, put func(hash string, stored []byte, compressed bool) (int64, error)) error {
	f, err := os.Open(e.Path)
	if err != nil {
		return err
	}
	defer f.Close()
	c := chunk.NewChunker(f, p)
	idx := 0
	for {
		b, err := c.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("读取 %s: %w", e.Path, err)
		}
		sum := sha256.Sum256(b)
		hash := hex.EncodeToString(sum[:])
		if idx >= len(e.Chunks) || e.Chunks[idx].Hash != hash {
			return fmt.Errorf("文件 %s 在扫描后发生变化，请重新备份", e.Path)
		}
		ref := &e.Chunks[idx]
		idx++
		ref.Compressed = compress
		if missing[hash] {
			storedSize, err := put(hash, StoreChunk(b, compress), compress)
			if err != nil {
				return fmt.Errorf("上传块 %s（文件 %s）失败: %w", hash[:12], e.Path, err)
			}
			ref.StoredSize = storedSize
			delete(missing, hash)
		}
	}
	if idx != len(e.Chunks) {
		return fmt.Errorf("文件 %s 在扫描后发生变化，请重新备份", e.Path)
	}
	return nil
}

// Rebase maps an entry's original absolute path to its restore
// destination: the path itself, or re-rooted under to.
func Rebase(to, abs string) string {
	if to == "" {
		return abs
	}
	return filepath.Join(to, abs)
}

// Outcome is what happened to one entry during restore.
type Outcome int

const (
	Restored Outcome = iota
	Skipped          // target existed and overwrite was off
	Failed
)

// FetchChunk downloads one chunk's stored bytes (the network
// client's GetChunk).
type FetchChunk func(hash string) ([]byte, error)

// decodeRefChunk fetches one chunk's stored bytes and returns
// its verified raw content (hash and size checked against ref).
func decodeRefChunk(ref backup.ChunkRef, fetch FetchChunk) ([]byte, error) {
	stored, err := fetch(ref.Hash)
	if err != nil {
		return nil, fmt.Errorf("取块 %s 失败: %w", ref.Hash[:12], err)
	}
	raw := stored
	if ref.Compressed {
		gz, err := gzip.NewReader(bytes.NewReader(stored))
		if err != nil {
			return nil, fmt.Errorf("块 %s 解压失败: %w", ref.Hash[:12], err)
		}
		raw, err = io.ReadAll(gz)
		_ = gz.Close()
		if err != nil {
			return nil, fmt.Errorf("块 %s 解压失败: %w", ref.Hash[:12], err)
		}
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != ref.Hash || len(raw) != ref.Size {
		return nil, fmt.Errorf("块 %s 校验不符（服务器数据可能损坏）", ref.Hash[:12])
	}
	return raw, nil
}

// AssembleStream writes a chunk sequence's raw content to w,
// verifying every chunk as it goes, and returns the whole
// stream's SHA-256 (hex) and byte count so the caller can check
// them against the manifest before using the stream. It backs
// the whole-disk restore path, whose payloads are tar streams
// held as chunks rather than single blobs.
func AssembleStream(w io.Writer, refs []backup.ChunkRef, fetch FetchChunk) (string, int64, error) {
	whole := sha256.New()
	mw := io.MultiWriter(w, whole)
	var n int64
	for _, ref := range refs {
		raw, err := decodeRefChunk(ref, fetch)
		if err != nil {
			return "", n, err
		}
		m, err := mw.Write(raw)
		n += int64(m)
		if err != nil {
			return "", n, err
		}
	}
	return hex.EncodeToString(whole.Sum(nil)), n, nil
}

// Assemble writes a file entry's content to a temp file in dir,
// verifying the reassembled whole-file SHA-256 before returning
// its path. A failed assembly leaves no file behind.
func Assemble(dir string, e backup.FileEntry, fetch FetchChunk) (string, error) {
	tmp, err := os.CreateTemp(dir, ".altrestore-*")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		tmp.Close()
		if !ok {
			os.Remove(tmpName)
		}
	}()
	whole := sha256.New()
	w := io.MultiWriter(tmp, whole)
	for _, ref := range e.Chunks {
		raw, err := decodeRefChunk(ref, fetch)
		if err != nil {
			return "", err
		}
		if _, err := w.Write(raw); err != nil {
			return "", err
		}
	}
	if got := hex.EncodeToString(whole.Sum(nil)); got != e.SHA256 {
		return "", fmt.Errorf("文件 %s 重组后哈希不符（清单 %s，重组 %s）", e.Path, e.SHA256, got)
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	ok = true
	return tmpName, nil
}

// ApplyAttrs restores mode and mtime (and ownership when running
// as root — best effort; a non-root restore keeps the caller's
// ownership). Symlinks get ownership only: chmod would follow
// the link and lutimes is not in the standard library.
func ApplyAttrs(path string, e backup.FileEntry) {
	if e.Type == backup.FileKindSymlink {
		if os.Geteuid() == 0 {
			_ = os.Lchown(path, e.UID, e.GID)
		}
		return
	}
	_ = os.Chmod(path, os.FileMode(e.Mode).Perm()|extraModeBits(e.Mode))
	if os.Geteuid() == 0 {
		_ = os.Chown(path, e.UID, e.GID)
	}
	_ = os.Chtimes(path, unixToTime(e.Mtime), unixToTime(e.Mtime))
}

// extraModeBits recovers setuid/setgid/sticky bits from a stored
// Unix mode into Go's FileMode representation.
func extraModeBits(m uint32) os.FileMode {
	var out os.FileMode
	if m&0o4000 != 0 {
		out |= os.ModeSetuid
	}
	if m&0o2000 != 0 {
		out |= os.ModeSetgid
	}
	if m&0o1000 != 0 {
		out |= os.ModeSticky
	}
	return out
}

// RestoreFile restores one regular-file entry to dst under the
// placement policy: an existing dst is skipped unless overwrite.
// The content is assembled and verified in a temp file first,
// so a failed restore never leaves a partial file at dst.
func RestoreFile(dst string, e backup.FileEntry, overwrite bool, fetch FetchChunk) (Outcome, error) {
	if _, err := os.Lstat(dst); err == nil && !overwrite {
		return Skipped, nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return Failed, err
	}
	tmp, err := Assemble(filepath.Dir(dst), e, fetch)
	if err != nil {
		return Failed, err
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return Failed, err
	}
	ApplyAttrs(dst, e)
	return Restored, nil
}

// RestoreSymlink restores one symlink entry under the same
// placement policy (links are recreated, never followed).
func RestoreSymlink(dst string, e backup.FileEntry, overwrite bool) (Outcome, error) {
	if _, err := os.Lstat(dst); err == nil {
		if !overwrite {
			return Skipped, nil
		}
		if err := os.Remove(dst); err != nil {
			return Failed, err
		}
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return Failed, err
	}
	if err := os.Symlink(e.Link, dst); err != nil {
		return Failed, err
	}
	ApplyAttrs(dst, e)
	return Restored, nil
}

// RestoreDir makes sure a directory entry exists (merging into
// an existing one is normal and not a skip) and applies attrs.
func RestoreDir(dst string, e backup.FileEntry) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	ApplyAttrs(dst, e)
	return nil
}
