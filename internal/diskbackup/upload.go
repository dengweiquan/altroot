package diskbackup

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/dengweiquan/altroot/internal/backup"
	"github.com/dengweiquan/altroot/internal/chunk"
	"github.com/dengweiquan/altroot/internal/filestore"
	"github.com/dengweiquan/altroot/internal/run"
)

// chunkedStats is one chunked payload's three-way accounting:
// the tar stream's logical bytes, the raw bytes the pool already
// had (dedup hits, not uploaded), and the stored bytes this run
// actually uploaded.
type chunkedStats struct {
	logical int64
	hit     int64
	added   int64
}

// UploadChunked archives srcDir as a streaming tar — NOT
// gzip-wrapped: the stream itself is the payload — split into
// content-defined chunks, and uploads only the chunks the
// caller's pool lacks into altserver's chunk store. Chunk stored
// forms are spooled to disk first (one pass over the source; the
// probe needs the full hash list before anything is sent), then
// the missing ones upload from the spool. The returned FileInfo
// is the manifest's chunked form: SHA256/SizeBytes describe the
// tar stream, Chunks its sequence. plain/excludes mean the same
// as in uploadTarGz.
//
// The returned catalog is the pack-time directory index of the
// tar stream actually written (recorded by a tee on the chunker
// input, never a re-scan of the source). It is nil when the tap
// failed; a missing catalog never fails the backup — browsing
// then falls back to a scan as before.
func (c *Client) UploadChunked(backupName, payloadFile, srcDir string, plain bool, excludes []string) (backup.FileInfo, chunkedStats, []byte, error) {
	var stats chunkedStats
	var extra []string
	if !plain {
		var err error
		extra, _, err = TarAttrFlags()
		if err != nil {
			return backup.FileInfo{}, stats, nil, err
		}
	}
	spoolBase, err := c.ResolveSpoolDir()
	if err != nil {
		return backup.FileInfo{}, stats, nil, err
	}
	// Refuse up front when the spool filesystem cannot hold
	// this volume's spooled chunks: the spool fills completely
	// before the probe can offload anything, so a small spool
	// filesystem (classically a separate small /var) otherwise
	// surfaces as an ENOSPC failure minutes into the packing
	// (vm-ubuntu2204 in the 2026-10-24 matrix campaign: 722 s
	// wasted on a 2 GiB /var with 830 MiB free).
	est, err := estimateSpoolBytes(srcDir)
	if err != nil {
		return backup.FileInfo{}, stats, nil, fmt.Errorf("估算备份卷 %s 的 spool 需求失败: %w", payloadFile, err)
	}
	if err := checkSpoolSpace(payloadFile, spoolBase, SpoolRequirement(est), FreeBytesOf(spoolBase)); err != nil {
		return backup.FileInfo{}, stats, nil, err
	}
	spool, err := os.MkdirTemp(spoolBase, "spool-*")
	if err != nil {
		return backup.FileInfo{}, stats, nil, err
	}
	defer os.RemoveAll(spool)
	args := append([]string{}, extra...)
	for _, ex := range excludes {
		if ex != "" {
			args = append(args, "--exclude="+ex)
		}
	}
	// The spool lives in the spool base dir, which for the
	// root payload sits INSIDE the archived tree: without this
	// exclusion tar archives the spool itself — the backup's own
	// output, changing as it is written — wasting pool space
	// and making identical systems chunk differently per run.
	if pat := cacheExclude(srcDir, spoolBase); pat != "" {
		args = append(args, "--exclude="+pat)
	}
	args = append(args, "--numeric-owner", "--sparse", "--one-file-system", "-cf", "-", "-C", srcDir, ".")
	cmd := exec.Command("tar", args...)
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return backup.FileInfo{}, stats, nil, err
	}
	if err := cmd.Start(); err != nil {
		return backup.FileInfo{}, stats, nil, err
	}
	whole := sha256.New()
	// The catalog tap records the tar headers of the stream
	// actually written, as the bytes flow into the chunker.
	// It never fails the pack: Finish is deferred so an early
	// return still closes the pipe and reaps the parser.
	tap := startTarTap()
	defer tap.Finish()
	ck := chunk.NewChunker(io.TeeReader(io.TeeReader(stdout, whole), tap), chunk.DefaultParams())
	var refs []backup.ChunkRef
	spooled := map[string]bool{}
	for {
		b, err := ck.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			stdout.Close()
			cmd.Wait()
			return backup.FileInfo{}, stats, nil, fmt.Errorf("打包 %s 失败: %w", srcDir, err)
		}
		sum := sha256.Sum256(b)
		hash := hex.EncodeToString(sum[:])
		refs = append(refs, backup.ChunkRef{
			Hash: hash, Size: len(b), StoredSize: int64(len(b)), Compressed: true,
		})
		stats.logical += int64(len(b))
		if !spooled[hash] {
			spooled[hash] = true
			if err := os.WriteFile(filepath.Join(spool, hash), filestore.StoreChunk(b, true), 0o600); err != nil {
				stdout.Close()
				cmd.Wait()
				return backup.FileInfo{}, stats, nil, fmt.Errorf("暂存块失败: %w", err)
			}
		}
	}
	if err := cmd.Wait(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 1 {
			// Same tolerance as uploadTarGz: files changed while
			// being read on a hot backup; the archive is complete.
			run.Info("tar: 打包 %s 时有文件发生变化（热备份可接受）", srcDir)
		} else {
			return backup.FileInfo{}, stats, nil, fmt.Errorf("打包 %s 失败: %w", srcDir, err)
		}
	}
	// Probe the pool for the unique hashes, then upload only the
	// missing chunks from the spool.
	uniq := map[string]int{} // hash -> raw size
	var hashes []string
	for _, r := range refs {
		if _, ok := uniq[r.Hash]; !ok {
			uniq[r.Hash] = r.Size
			hashes = append(hashes, r.Hash)
		}
	}
	fsc := c.NC
	missingList, err := fsc.ProbeMissing(hashes)
	if err != nil {
		return backup.FileInfo{}, stats, nil, fmt.Errorf("向服务器查询缺失块失败: %w", err)
	}
	missing := map[string]bool{}
	for _, h := range missingList {
		missing[h] = true
	}
	stamped := map[string]int64{}
	for _, h := range hashes {
		if !missing[h] {
			stats.hit += int64(uniq[h])
			continue
		}
		stored, err := os.ReadFile(filepath.Join(spool, h))
		if err != nil {
			return backup.FileInfo{}, stats, nil, err
		}
		sz, err := fsc.PutChunk(h, stored, true)
		if err != nil {
			return backup.FileInfo{}, stats, nil, fmt.Errorf("上传块 %s 失败: %w", h[:12], err)
		}
		stamped[h] = sz
		stats.added += sz
	}
	for i := range refs {
		if sz, ok := stamped[refs[i].Hash]; ok {
			refs[i].StoredSize = sz
		}
	}
	fi := backup.FileInfo{
		Name: payloadFile, SHA256: hex.EncodeToString(whole.Sum(nil)),
		SizeBytes: stats.logical, Chunks: refs,
	}
	// Assemble the pack-time catalog from the tap. Any tap
	// failure only costs the catalog: browsing then falls back
	// to a scan, exactly as for catalog-less backups.
	var catalog []byte
	if entries, tapErr := tap.Finish(); tapErr == nil {
		cat := &backup.Catalog{
			Version: backup.CatalogVersion, Payload: payloadFile,
			PayloadFP: "cas:" + fi.SHA256, PayloadSize: stats.logical,
			Entries: entries,
		}
		if err := cat.Validate(); err == nil {
			if raw, err := json.Marshal(cat); err == nil {
				catalog = raw
			}
		}
	} else {
		run.Warn("生成目录索引失败（备份继续，浏览将走扫描）: %v", tapErr)
	}
	return fi, stats, catalog, nil
}

// cacheExclude returns the tar member pattern for cacheDir as
// seen from srcDir ("./var/tmp/altroot-restore" style), or ""
// when the cache dir is not inside the archived tree.
func cacheExclude(srcDir, cacheDir string) string {
	rel, err := filepath.Rel(srcDir, cacheDir)
	if err != nil || rel == "." || rel == ".." ||
		strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	return "./" + filepath.ToSlash(rel)
}
