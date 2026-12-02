// Package filestore is the client-side core of file-level
// backup (altbackup) and restore (altrestore): walking paths
// into a file-set manifest, chunking files for upload, and
// reassembling fetched chunks back into files with placement
// policy (never overwrite unless asked). The network client is
// internal/netcli; the manifest format is internal/backup.
package filestore

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/dengweiquan/altroot/internal/backup"
	"github.com/dengweiquan/altroot/internal/chunk"
)

// MatchExclude reports whether an absolute path is excluded by
// any pattern. Absolute patterns match the path itself or its
// whole subtree ("/var/cache" excludes everything under it).
// Relative patterns match any single path segment ("cache"
// anywhere prunes that directory tree, like gitignore) or any
// trailing portion via glob ("*.tmp", "sub/*.log"). Deliberately
// a small, predictable subset of gitignore.
func MatchExclude(patterns []string, absPath string) bool {
	segs := strings.Split(absPath, "/")
	for _, pat := range patterns {
		pat = strings.TrimSpace(pat)
		if pat == "" {
			continue
		}
		clean := filepath.Clean(strings.TrimSuffix(pat, "/"))
		if filepath.IsAbs(clean) {
			if absPath == clean || strings.HasPrefix(absPath, clean+"/") {
				return true
			}
			if ok, _ := filepath.Match(clean, absPath); ok {
				return true
			}
			continue
		}
		if !strings.ContainsAny(clean, "*?[") && !strings.Contains(clean, "/") {
			for _, s := range segs {
				if s == clean {
					return true
				}
			}
			continue
		}
		for i := 1; i < len(segs); i++ {
			if ok, _ := filepath.Match(clean, strings.Join(segs[i:], "/")); ok {
				return true
			}
		}
	}
	return false
}

// unixMode extracts the Unix mode bits (permissions plus
// setuid/setgid/sticky) from a FileInfo.
func unixMode(fi os.FileInfo) uint32 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint32(st.Mode & 0o7777)
	}
	return uint32(fi.Mode().Perm())
}

func statIDs(fi os.FileInfo) (int, int) {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return int(st.Uid), int(st.Gid)
	}
	return 0, 0
}

// Scan walks the given paths (files, directories, symlinks) and
// builds a file-set manifest, chunking every regular file and
// hashing it whole. Chunk StoredSize/Compressed are NOT final
// here: StoredSize is a placeholder (the raw size) that the
// upload pass and ultimately the server's commit supersede, and
// Compressed is stamped by the upload pass.
//
// The manifest's entries are sorted by path; every walked path
// appears exactly once. Non-regular, non-dir, non-symlink
// entries (devices, fifos, sockets) are skipped with their paths
// returned in skipped.
func Scan(paths, excludes []string, name, hostname, tool, toolVersion string, p chunk.Params) (*backup.FilesetManifest, []string, error) {
	var entries []backup.FileEntry
	var skipped []string
	add := func(path string, fi os.FileInfo) error {
		uid, gid := statIDs(fi)
		switch {
		case fi.IsDir():
			entries = append(entries, backup.FileEntry{
				Path: path, Type: backup.FileKindDir,
				Mode: unixMode(fi), Mtime: fi.ModTime().Unix(), UID: uid, GID: gid,
			})
		case fi.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			entries = append(entries, backup.FileEntry{
				Path: path, Type: backup.FileKindSymlink, Link: target,
				Mode: unixMode(fi), Mtime: fi.ModTime().Unix(), UID: uid, GID: gid,
			})
		case fi.Mode().IsRegular():
			e, err := scanFile(path, fi, uid, gid, p)
			if err != nil {
				return err
			}
			entries = append(entries, e)
		default:
			skipped = append(skipped, path)
		}
		return nil
	}
	for _, root := range paths {
		abs, err := filepath.Abs(root)
		if err != nil {
			return nil, nil, err
		}
		abs = filepath.Clean(abs)
		fi, err := os.Lstat(abs)
		if err != nil {
			return nil, nil, fmt.Errorf("路径 %s: %v", root, err)
		}
		if MatchExclude(excludes, abs) {
			continue
		}
		if !fi.IsDir() {
			if err := add(abs, fi); err != nil {
				return nil, nil, err
			}
			continue
		}
		err = filepath.WalkDir(abs, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if path != abs && MatchExclude(excludes, path) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			// WalkDir does not follow symlinks; Info is Lstat.
			return add(path, info)
		})
		if err != nil {
			return nil, nil, err
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	// Overlapping roots could list a path twice; the manifest
	// must not (Validate would reject it) — keep the first.
	out := entries[:0]
	seen := map[string]bool{}
	for _, e := range entries {
		if !seen[e.Path] {
			seen[e.Path] = true
			out = append(out, e)
		}
	}
	m := &backup.FilesetManifest{
		Format: backup.FilesetFormatVersion, Name: name, Hostname: hostname,
		Tool: tool, ToolVersion: toolVersion, Files: out,
	}
	return m, skipped, nil
}

// scanFile chunks one regular file, producing its manifest entry
// with per-chunk hashes and the whole-file hash.
func scanFile(path string, fi os.FileInfo, uid, gid int, p chunk.Params) (backup.FileEntry, error) {
	f, err := os.Open(path)
	if err != nil {
		return backup.FileEntry{}, err
	}
	defer f.Close()
	e := backup.FileEntry{
		Path: path, Type: backup.FileKindFile, Size: fi.Size(),
		Mode: unixMode(fi), Mtime: fi.ModTime().Unix(), UID: uid, GID: gid,
	}
	whole := sha256.New()
	c := chunk.NewChunker(io.TeeReader(f, whole), p)
	for {
		b, err := c.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return backup.FileEntry{}, fmt.Errorf("读取 %s: %w", path, err)
		}
		sum := sha256.Sum256(b)
		e.Chunks = append(e.Chunks, backup.ChunkRef{
			Hash: hex.EncodeToString(sum[:]), Size: len(b), StoredSize: int64(len(b)),
		})
	}
	e.SHA256 = hex.EncodeToString(whole.Sum(nil))
	return e, nil
}
