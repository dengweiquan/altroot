package main

// localstore.go: backups in a local directory — `altroot backup
// --to DIR`, `restore --from DIR`, `backups --to DIR` and
// `rm-backup --to DIR`. The directory layout is byte-for-byte the
// altserver data directory layout (.staging/<name>/ while a
// backup is being written, then <name>/{manifest.json,payload/}
// once committed), so a locally written backup set can be copied
// into a server's data directory and served from there, and a
// server data directory copied out can be restored from locally.
// The local commit runs the identical checks as the server's
// (manifest Validate + backup.VerifyPayloads) before the staging
// directory is renamed into place.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/dengweiquan/altroot/internal/backup"
	"github.com/dengweiquan/altroot/internal/diskbackup"
)

type localStore struct {
	dir string // absolute path of the backup directory
}

// openLocalStore resolves dir to an absolute path. It creates
// nothing; ensureDirs does that (backup only — listing, removing
// and restoring must not conjure up directories).
func openLocalStore(dir string) (*localStore, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	return &localStore{dir: abs}, nil
}

// ensureDirs creates the backup directory and its staging area
// (0700: backup sets contain shadow files and host keys).
func (s *localStore) ensureDirs() error {
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return err
	}
	return os.MkdirAll(filepath.Join(s.dir, ".staging"), 0700)
}

func (s *localStore) stagingDir(name string) string {
	return filepath.Join(s.dir, ".staging", name)
}

func (s *localStore) finalDir(name string) string {
	return filepath.Join(s.dir, name)
}

// putPayload streams one payload file into the staging area while
// hashing it, and returns its size and SHA-256 — the local twin of
// the server's PUT payload handler.
func (s *localStore) putPayload(name, file string, body io.Reader) (int64, string, error) {
	if !backup.ValidName(name) || !backup.ValidFileName(file) {
		return 0, "", fmt.Errorf("备份名或文件名不合法")
	}
	dir := filepath.Join(s.stagingDir(name), "payload")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return 0, "", err
	}
	tmp, err := os.CreateTemp(dir, ".part-*")
	if err != nil {
		return 0, "", err
	}
	tmpName := tmp.Name()
	h := sha256.New()
	size, err := io.Copy(io.MultiWriter(tmp, h), body)
	if err == nil {
		err = tmp.Close()
	} else {
		tmp.Close()
	}
	if err != nil {
		os.Remove(tmpName)
		return 0, "", err
	}
	if err := os.Rename(tmpName, filepath.Join(dir, file)); err != nil {
		os.Remove(tmpName)
		return 0, "", err
	}
	return size, hex.EncodeToString(h.Sum(nil)), nil
}

func (s *localStore) putManifest(m *backup.Manifest) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	dir := s.stagingDir(m.Name)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp := filepath.Join(dir, ".manifest.tmp")
	if err := os.WriteFile(tmp, raw, 0644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "manifest.json"))
}

// commit verifies the staged manifest against the staged payloads
// (the same checks the server runs) and atomically promotes the
// staging directory to a committed backup.
func (s *localStore) commit(name string, force bool) error {
	staging := s.stagingDir(name)
	raw, err := os.ReadFile(filepath.Join(staging, "manifest.json"))
	if err != nil {
		return fmt.Errorf("本地暂存区没有备份 %q 的清单（先写文件与清单）", name)
	}
	var m backup.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return fmt.Errorf("清单 JSON 无效: %v", err)
	}
	if m.Name != name {
		return fmt.Errorf("清单内备份名 %q 与目标 %q 不一致", m.Name, name)
	}
	if err := m.Validate(); err != nil {
		return fmt.Errorf("清单校验失败: %v", err)
	}
	if err := backup.VerifyPayloads(filepath.Join(staging, "payload"), &m); err != nil {
		return err
	}
	final := s.finalDir(name)
	if _, err := os.Stat(final); err == nil {
		if !force {
			return fmt.Errorf("备份 %q 已存在（覆盖需 force）", name)
		}
		if err := os.RemoveAll(final); err != nil {
			return fmt.Errorf("删除旧备份失败: %v", err)
		}
	}
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return err
	}
	return os.Rename(staging, final)
}

// list mirrors the server's list: every non-hidden directory with a
// readable manifest.json is a committed backup. A missing directory
// simply holds no backups yet.
func (s *localStore) list() ([]diskbackup.BackupSummary, error) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []diskbackup.BackupSummary
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(s.dir, e.Name(), "manifest.json"))
		if err != nil {
			continue
		}
		var m backup.Manifest
		if err := json.Unmarshal(raw, &m); err != nil {
			continue
		}
		out = append(out, diskbackup.BackupSummary{
			Name: m.Name, Hostname: m.Hostname, CreatedAt: m.CreatedAt,
			AltrootVersion: m.AltrootVersion, Files: len(m.Files), TotalSize: m.TotalSize(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (s *localStore) getManifest(name string) (*backup.Manifest, error) {
	if !backup.ValidName(name) {
		return nil, fmt.Errorf("备份名不合法: %q", name)
	}
	raw, err := os.ReadFile(filepath.Join(s.finalDir(name), "manifest.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("本地目录中不存在备份 %q", name)
		}
		return nil, err
	}
	var m backup.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("清单 JSON 无效: %v", err)
	}
	return &m, nil
}

func (s *localStore) remove(name string) error {
	if !backup.ValidName(name) {
		return fmt.Errorf("备份名不合法: %q", name)
	}
	existed := false
	for _, dir := range []string{s.finalDir(name), s.stagingDir(name)} {
		if _, err := os.Stat(dir); err == nil {
			existed = true
			if err := os.RemoveAll(dir); err != nil {
				return err
			}
		}
	}
	if !existed {
		return fmt.Errorf("本地目录中不存在备份 %q", name)
	}
	return nil
}

func (s *localStore) isLocal() bool { return true }

// extract implements payloadSource for the local directory: the
// payload file is verified against the manifest (size + SHA-256)
// in place, then extracted.
func (s *localStore) extract(name string, fi backup.FileInfo, dstDir string, plain bool) error {
	if fi.Chunked() {
		// Local-directory sets are always blob form (the mode
		// predates and deliberately excludes the chunk store);
		// a chunked entry here means a hand-crafted manifest.
		return fmt.Errorf("payload %s 是块存储形式，本地目录模式不支持（请从 altserver 恢复）", fi.Name)
	}
	p := filepath.Join(s.finalDir(name), "payload", fi.Name)
	st, err := os.Stat(p)
	if err != nil {
		return fmt.Errorf("payload %s 缺失: %w", fi.Name, err)
	}
	if st.Size() != fi.SizeBytes {
		return fmt.Errorf("payload %s 大小不一致（清单 %d，实际 %d）", fi.Name, fi.SizeBytes, st.Size())
	}
	sum, err := sha256File(p)
	if err != nil {
		return err
	}
	if sum != fi.SHA256 {
		return fmt.Errorf("payload %s 校验不一致（清单 sha256=%s，实际 sha256=%s）", fi.Name, fi.SHA256, sum)
	}
	return extractPayloadFile(p, fi, dstDir, plain)
}

// ---------- local-mode guards ----------

// canonicalPath makes path absolute and resolves symlinks when the
// path exists (the backup directory may be reached through one).
func canonicalPath(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return abs
}

// localDirExclude decides how a local backup destination directory
// interacts with one payload's source directory (the mounted
// filesystem tar archives with -C srcDir .):
//
//   - pattern != "": the destination lies strictly inside srcDir;
//     pattern is the tar --exclude pattern ("./sub/path" form, as
//     produced for the swapfile) that keeps the whole destination
//     — including any backups already committed there — out of the
//     archive.
//   - isRoot: the destination IS srcDir; it cannot be excluded
//     from its own filesystem's archive, and the caller must
//     refuse rather than pack a backup into itself.
//   - otherwise the destination is outside srcDir (on a filesystem
//     that is not being archived, or beyond a --one-file-system
//     boundary) and needs no exclusion.
func localDirExclude(srcDir, dir string) (pattern string, isRoot bool) {
	src := canonicalPath(srcDir)
	dst := canonicalPath(dir)
	rel, err := filepath.Rel(src, dst)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	if rel == "." {
		return "", true
	}
	return "./" + filepath.ToSlash(rel), false
}

// usedBytesOf estimates the used bytes of the filesystem mounted at
// path (total minus free blocks, as df reports).
func usedBytesOf(path string) uint64 {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0
	}
	if st.Blocks < st.Bfree {
		return 0
	}
	return (st.Blocks - st.Bfree) * uint64(st.Bsize)
}

// estimateBackupBytes sums the payloads' expected uncompressed
// sizes for the local space precheck: LV/partition units carry
// their used bytes in the plan (item.approx); /boot and the ESP
// carry none, so fall back to their filesystems' used bytes.
func estimateBackupBytes(items []diskbackup.Unit) uint64 {
	var total uint64
	for _, it := range items {
		if it.Approx > 0 {
			total += it.Approx
		} else {
			total += usedBytesOf(it.Dir)
		}
	}
	return total
}
