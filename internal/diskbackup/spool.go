package diskbackup

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// PayloadCacheDir is where resumable downloads keep their partial
// files between attempts and across runs. The payloads are whole
// system archives (shadow files, host keys), so the directory is
// root-only (0700) and stale partials from interrupted runs are
// reaped after 7 days.
func PayloadCacheDir() string {
	dir := "/var/tmp/altroot-restore"
	if err := os.MkdirAll(dir, 0700); err != nil {
		dir = filepath.Join(os.TempDir(), "altroot-restore")
		os.MkdirAll(dir, 0700)
	}
	reapStalePartials(dir)
	return dir
}

func reapStalePartials(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-7 * 24 * time.Hour)
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".part") {
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

func FreeBytesOf(path string) uint64 {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0
	}
	return st.Bavail * uint64(st.Bsize)
}

// spoolDirChoice resolves the chunked-backup spool override:
// the --spool-dir flag beats the ALTROOT_SPOOL_DIR environment
// variable. The second result is false when neither is set; the
// caller then falls back to the payload cache dir, whose
// behavior is unchanged.
func spoolDirChoice(flagVal string) (string, bool) {
	if flagVal != "" {
		return flagVal, true
	}
	if v := os.Getenv("ALTROOT_SPOOL_DIR"); v != "" {
		return v, true
	}
	return "", false
}

// devOf returns the filesystem device of a walked entry, for
// the one-file-system walk below.
func devOf(info os.FileInfo) (uint64, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return uint64(st.Dev), true
}

// estimateSpoolBytes estimates how much spool space one
// chunked payload of srcDir will occupy. The spool holds the
// stored (gzip) form of every unique chunk of the volume's tar
// stream; those forms together never exceed the raw stream —
// gzip only shrinks a chunk, apart from framing well under a
// percent at the 64 KiB minimum chunk size, and within-volume
// duplicate chunks are stored once — so this estimates the raw
// tar stream length instead: a walk over the same single
// filesystem tar --one-file-system archives, charging one
// 512-byte header block per entry plus each regular file's
// size rounded up to a 512-byte block. Sparse files and
// multiply-linked files are charged in full (tar stores a
// sparse file's holes suppressed and a hard link's data once),
// so the estimate deliberately errs high, never low.
func estimateSpoolBytes(srcDir string) (uint64, error) {
	root, err := os.Stat(srcDir)
	if err != nil {
		return 0, err
	}
	rootDev, ok := devOf(root)
	if !ok {
		return 0, fmt.Errorf("%s: 无法确定所在文件系统", srcDir)
	}
	var total uint64
	err = filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			// An entry that vanished or turned unreadable
			// mid-walk on a live system shrinks the archive
			// too; skip it like tar does.
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil // vanished between readdir and stat
		}
		if dev, ok := devOf(info); ok && dev != rootDev {
			// Another filesystem mounted inside the tree:
			// tar --one-file-system records a directory
			// mount point but never descends into it.
			if d.IsDir() {
				total += 512
				return filepath.SkipDir
			}
			return nil
		}
		total += 512 // tar header block
		if info.Mode().IsRegular() {
			total += uint64(info.Size()+511) / 512 * 512
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return total + 1024, nil // tar's two end-of-archive blocks
}

// SpoolRequirement turns a raw stream estimate into the free
// space the spool directory must offer: the estimate plus a
// margin for per-chunk gzip framing and block rounding (the
// walk already errs high on sparse and hard-linked files).
func SpoolRequirement(est uint64) uint64 {
	return est + est/20 + 64<<10
}

// checkSpoolSpace is the pre-spool verdict for one payload:
// nil when the spool filesystem can hold the requirement.
func checkSpoolSpace(payloadFile, dir string, need, avail uint64) error {
	if need <= avail {
		return nil
	}
	return fmt.Errorf("spool 空间不足：备份卷 %s 预计需要约 %s，spool 目录 %s 可用 %s；请用 --spool-dir 或环境变量 ALTROOT_SPOOL_DIR 把 spool 改到空间充足的目录",
		payloadFile, Human(need), dir, Human(avail))
}

// ResolveSpoolDir returns the directory chunked payloads spool into,
// shared by backup uploads and restore reassembly: creating a
// custom directory (0700, like the cache dir) on demand. A custom
// directory that cannot be created is a hard error, never a
// silent fallback: quietly spooling onto a small filesystem is
// exactly the failure the spool space precheck exists to prevent.
//
// The choice is --spool-dir first, then the ALTROOT_SPOOL_DIR
// environment variable, then the payload cache dir
// (/var/tmp/altroot-restore, falling back to the system temp dir).
// This is the 1.7.1/1.8.0 spool contract; do not narrow it.
func ResolveSpoolDir(flagVal string) (string, error) {
	dir, custom := spoolDirChoice(flagVal)
	if !custom {
		return PayloadCacheDir(), nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("创建 spool 目录 %s 失败: %w", dir, err)
	}
	return dir, nil
}
