package main

// netbackup.go: client side of network backup — `altroot backup`,
// `altroot backups`, `altroot rm-backup` against an altserver.
// Payloads are produced as streaming tar.gz (same attribute fidelity
// as the clone's tar path) and uploaded file by file; the manifest is
// uploaded last and the backup only exists once the server commits
// it. Protocol: docs/altserver-design.md.

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/dengweiquan/altroot/internal/backup"
	"github.com/dengweiquan/altroot/internal/diskbackup"
	"github.com/dengweiquan/altroot/internal/filestore"
	"github.com/dengweiquan/altroot/internal/netcli"
	"github.com/dengweiquan/altroot/internal/run"
)

// ---------- server client ----------

type srvClient struct {
	base  string
	token string
	hc    *http.Client
	// snapshot, when non-empty, pins payload downloads to that
	// set snapshot (phase 3 point-in-time restore). cmdRestore
	// sets it once, before any payload moves; manifest fetches
	// name the snapshot explicitly instead.
	snapshot string
	// spoolDir, when non-empty, overrides where chunked payloads
	// spool: chunk stored forms on backup (--spool-dir) and the
	// reassembled stream on restore. cmdBackup and cmdRestore
	// set it from the flags before any payload moves; empty
	// means ALTROOT_SPOOL_DIR or the payload cache dir.
	spoolDir string
}

func (c *srvClient) do(req *http.Request) (*http.Response, error) {
	req.Header.Set("Authorization", "Bearer "+c.token)
	return c.hc.Do(req)
}

// apiError surfaces a non-2xx response, preferring the server's
// {"error": "..."} message.
func apiError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &e) == nil && e.Error != "" {
		return fmt.Errorf("服务器返回 %d: %s", resp.StatusCode, e.Error)
	}
	return fmt.Errorf("服务器返回 %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
}

func (c *srvClient) ping() (string, error) {
	req, err := http.NewRequest("GET", c.base+"/v1/ping", nil)
	if err != nil {
		return "", err
	}
	resp, err := c.do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", apiError(resp)
	}
	var p struct {
		Version string `json:"version"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&p)
	return p.Version, nil
}

// putPayload streams body as one payload file and returns the
// server-computed size and SHA-256.
func (c *srvClient) putPayload(name, file string, body io.Reader) (int64, string, error) {
	req, err := http.NewRequest("PUT", c.base+"/v1/backups/"+name+"/payload/"+file, body)
	if err != nil {
		return 0, "", err
	}
	req.ContentLength = -1 // streamed, chunked
	resp, err := c.do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return 0, "", apiError(resp)
	}
	var r struct {
		Size   int64  `json:"size_bytes"`
		SHA256 string `json:"sha256"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return 0, "", err
	}
	return r.Size, r.SHA256, nil
}

func (c *srvClient) remove(name string) error {
	req, err := http.NewRequest("DELETE", c.base+"/v1/backups/"+name, nil)
	if err != nil {
		return err
	}
	resp, err := c.do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return apiError(resp)
	}
	return nil
}

func (c *srvClient) getManifest(name string) (*backup.Manifest, error) {
	req, err := http.NewRequest("GET", c.base+"/v1/backups/"+name+"/manifest", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, apiError(resp)
	}
	var m backup.Manifest
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		return nil, err
	}
	return &m, nil
}

// snapshotSummary mirrors the server's per-snapshot wire form.
type snapshotSummary struct {
	ID        string `json:"id"`
	CreatedAt string `json:"created_at"`
	Hostname  string `json:"hostname"`
	Files     int    `json:"files"`
	TotalSize int64  `json:"total_size"`
	Latest    bool   `json:"latest,omitempty"`
}

// listSnapshots returns the set's retained snapshots, oldest
// first (phase 3). Pre-snapshot sets report their single legacy
// snapshot.
func (c *srvClient) listSnapshots(name string) ([]snapshotSummary, error) {
	req, err := http.NewRequest("GET", c.base+"/v1/backups/"+name+"/snapshots", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, apiError(resp)
	}
	var out []snapshotSummary
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

// getManifestSnapshot fetches one snapshot's manifest.
func (c *srvClient) getManifestSnapshot(name, snapshot string) (*backup.Manifest, error) {
	req, err := http.NewRequest("GET", c.base+"/v1/backups/"+name+"/snapshots/"+snapshot+"/manifest", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, apiError(resp)
	}
	var m backup.Manifest
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		return nil, err
	}
	return &m, nil
}

// removeSnapshot deletes one snapshot of a set.
func (c *srvClient) removeSnapshot(name, snapshot string) error {
	req, err := http.NewRequest("DELETE", c.base+"/v1/backups/"+name+"/snapshots/"+snapshot, nil)
	if err != nil {
		return err
	}
	resp, err := c.do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return apiError(resp)
	}
	return nil
}

// payloadURL builds a payload download URL, pinned to the
// client's snapshot when one is set.
func (c *srvClient) payloadURL(name, file string) string {
	u := c.base + "/v1/backups/" + name + "/payload/" + file
	if c.snapshot != "" {
		u += "?snapshot=" + c.snapshot
	}
	return u
}

// downloadExtract streams one payload file from the server, verifies
// its size and SHA-256 against the manifest entry while streaming,
// gunzips it and extracts the tar into dstDir. plain selects bare tar
// flags (for the FAT ESP, see uploadTarGz). This streaming form is
// the fallback for when the local payload cache has no room for the
// resumable download (see extractPayload).
func (c *srvClient) downloadExtract(name string, fi backup.FileInfo, dstDir string, plain bool) error {
	req, err := http.NewRequest("GET", c.payloadURL(name, fi.Name), nil)
	if err != nil {
		return err
	}
	resp, err := c.do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return apiError(resp)
	}
	var extra []string
	if !plain {
		var err error
		extra, _, err = diskbackup.TarAttrFlags()
		if err != nil {
			return err
		}
	}
	args := append([]string{}, extra...)
	args = append(args, "--numeric-owner", "-xpf", "-", "-C", dstDir)
	h := sha256.New()
	cw := &countingWriter{w: h}
	pr, pw := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		gz, err := gzip.NewReader(io.TeeReader(resp.Body, cw))
		if err != nil {
			errCh <- err
			pw.CloseWithError(err)
			return
		}
		_, err = io.Copy(pw, gz)
		errCh <- err
		pw.CloseWithError(err)
	}()
	cmd := exec.Command("tar", args...)
	cmd.Stdin = pr
	cmd.Stderr = os.Stderr
	runErr := cmd.Run()
	pr.Close() // unblock the producer goroutine if tar exited early
	if err := <-errCh; err != nil && runErr == nil {
		return fmt.Errorf("下载 %s 失败: %w", fi.Name, err)
	}
	if runErr != nil {
		return fmt.Errorf("解包 %s 失败: %w", fi.Name, runErr)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != fi.SHA256 || cw.n != fi.SizeBytes {
		return fmt.Errorf("payload %s 校验不一致（清单 size=%d sha256=%s，实际 size=%d sha256=%s）",
			fi.Name, fi.SizeBytes, fi.SHA256, cw.n, got)
	}
	return nil
}

// errPayloadNoSpace marks the resumable-download cache as too small
// for a payload; extractPayload then falls back to streaming.
var errPayloadNoSpace = errors.New("payload 缓存空间不足")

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

// checkRestoreSpoolSpace is the pre-reassembly verdict for one
// payload: nil when the spool filesystem can hold the
// requirement. It mirrors checkSpoolSpace with restore wording;
// the backup wording stays byte-for-byte untouched.
func checkRestoreSpoolSpace(payloadFile, dir string, need, avail uint64) error {
	if need <= avail {
		return nil
	}
	return fmt.Errorf("spool 空间不足：恢复卷 %s 预计需要约 %s，spool 目录 %s 可用 %s；请用 --spool-dir 或环境变量 ALTROOT_SPOOL_DIR 把 spool 改到空间充足的目录",
		payloadFile, diskbackup.Human(need), dir, diskbackup.Human(avail))
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// downloadFile fetches one payload into dest with HTTP Range resume:
// an existing partial file (from an earlier attempt or an earlier
// run) is continued, a server that ignores Range restarts the file,
// and the completed file is verified against the manifest's size
// and SHA-256. A corrupt completed file is deleted so the next run
// starts clean instead of resuming poison.
func (c *srvClient) downloadFile(name string, fi backup.FileInfo, dest string) error {
	const maxAttempts = 5
	for attempt := 1; ; attempt++ {
		var have int64
		if st, err := os.Stat(dest); err == nil {
			have = st.Size()
		}
		if have > fi.SizeBytes {
			if err := os.Truncate(dest, 0); err != nil {
				return err
			}
			have = 0
		}
		if have == fi.SizeBytes {
			break
		}
		req, err := http.NewRequest("GET", c.payloadURL(name, fi.Name), nil)
		if err != nil {
			return err
		}
		if have > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
		}
		resp, err := c.do(req)
		if err != nil {
			if attempt >= maxAttempts {
				return fmt.Errorf("下载 %s 多次失败: %w", fi.Name, err)
			}
			time.Sleep(time.Second)
			continue
		}
		var w *os.File
		switch resp.StatusCode {
		case 200: // server ignored the Range request: start over
			w, err = os.Create(dest)
		case 206:
			w, err = os.OpenFile(dest, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0600)
		default:
			resp.Body.Close()
			return apiError(resp)
		}
		if err != nil {
			resp.Body.Close()
			return err
		}
		_, copyErr := io.Copy(w, resp.Body)
		resp.Body.Close()
		w.Close()
		if copyErr != nil {
			if attempt >= maxAttempts {
				return fmt.Errorf("下载 %s 多次中断: %w", fi.Name, copyErr)
			}
			var now int64
			if st, err := os.Stat(dest); err == nil {
				now = st.Size()
			}
			run.Info("下载 %s 中断（已保存 %d/%d 字节），续传中...", fi.Name, now, fi.SizeBytes)
			time.Sleep(time.Second)
			continue
		}
	}
	st, err := os.Stat(dest)
	if err != nil {
		return err
	}
	if st.Size() != fi.SizeBytes {
		return fmt.Errorf("payload %s 大小不一致（清单 %d，实际 %d）", fi.Name, fi.SizeBytes, st.Size())
	}
	sum, err := sha256File(dest)
	if err != nil {
		return err
	}
	if sum != fi.SHA256 {
		os.Remove(dest)
		return fmt.Errorf("payload %s 校验不一致，已删除损坏的分片，下次将重新下载", fi.Name)
	}
	return nil
}

// downloadPayload fetches a payload into the local cache with resume
// support and returns the local path. errPayloadNoSpace means the
// cache filesystem cannot hold the payload at all.
func (c *srvClient) downloadPayload(name string, fi backup.FileInfo) (string, error) {
	dir := diskbackup.PayloadCacheDir()
	if diskbackup.FreeBytesOf(dir) < uint64(fi.SizeBytes) {
		return "", errPayloadNoSpace
	}
	short := fi.SHA256
	if len(short) > 12 {
		short = short[:12]
	}
	dest := filepath.Join(dir, fmt.Sprintf("%s--%s--%s.part", name, fi.Name, short))
	if err := c.downloadFile(name, fi, dest); err != nil {
		return "", err
	}
	return dest, nil
}

// extractPayloadFile extracts a fully downloaded (and verified)
// payload file into dstDir.
func extractPayloadFile(localPath string, fi backup.FileInfo, dstDir string, plain bool) error {
	f, err := os.Open(localPath)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	return extractTarStream(gz, fi, dstDir, plain)
}

// extractTarStream extracts a tar stream (already decompressed,
// if it ever was) into dstDir with the family's attribute flags.
func extractTarStream(r io.Reader, fi backup.FileInfo, dstDir string, plain bool) error {
	var extra []string
	if !plain {
		var err error
		extra, _, err = diskbackup.TarAttrFlags()
		if err != nil {
			return err
		}
	}
	args := append([]string{}, extra...)
	args = append(args, "--numeric-owner", "-xpf", "-", "-C", dstDir)
	cmd := exec.Command("tar", args...)
	cmd.Stdin = r
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("解包 %s 失败: %w", fi.Name, err)
	}
	return nil
}

// payloadSource supplies backup payloads to restore: an
// altserver over HTTP (*srvClient) or a local backup directory
// (*localStore) whose payload files are verified against the
// manifest and extracted in place.
type payloadSource interface {
	extract(name string, fi backup.FileInfo, dstDir string, plain bool) error
	// isLocal reports whether the source is a local backup
	// directory; restore picks its progress wording from it.
	isLocal() bool
}

// payloadSink receives one backup's payloads as streams: an
// altserver upload (*srvClient) or staging files in a local
// directory (*localStore).
type payloadSink interface {
	putPayload(name, file string, body io.Reader) (int64, string, error)
	// isLocal reports whether the sink is a local backup
	// directory; the shared backup path picks its progress and
	// error wording from it.
	isLocal() bool
}

// reassemblySpool resolves the directory one chunked payload
// reassembles into and refuses up front when it cannot hold
// the reassembled stream — the restore-side twin of the backup
// spool precheck (same directory resolution, same margin).
// The reassembled stream is exactly fi.SizeBytes (the manifest
// guarantees it positive), so unlike backup no estimate walk
// is needed. This runs before any chunk is fetched, so a small
// spool filesystem fails in seconds instead of surfacing as
// an ENOSPC mid-reassembly (the vm-ubuntu2204-bios D-2 retest
// hit exactly that: a 928 MiB /var under the default dir).
func (c *srvClient) reassemblySpool(fi backup.FileInfo) (string, error) {
	dir, err := diskbackup.ResolveSpoolDir(c.spoolDir)
	if err != nil {
		return "", err
	}
	if err := checkRestoreSpoolSpace(fi.Name, dir, diskbackup.SpoolRequirement(uint64(fi.SizeBytes)), diskbackup.FreeBytesOf(dir)); err != nil {
		return "", err
	}
	return dir, nil
}

// extract implements payloadSource for the server: chunked
// payloads reassemble from the chunk store; blob payloads take
// the resumable download path below.
func (c *srvClient) extract(name string, fi backup.FileInfo, dstDir string, plain bool) error {
	if fi.Chunked() {
		return c.extractChunked(name, fi, dstDir, plain)
	}
	return extractPayload(c, name, fi, dstDir, plain)
}

// extractChunked reassembles a chunked payload's tar stream from
// the chunk store into a local temp file in the spool directory
// (--spool-dir, ALTROOT_SPOOL_DIR, or the payload cache dir;
// refused up front when the spool cannot hold the stream),
// verifies the whole stream against the manifest (size +
// SHA-256), and only then extracts it — a missing or corrupt
// chunk fails the restore before anything is written to the
// target.
func (c *srvClient) extractChunked(name string, fi backup.FileInfo, dstDir string, plain bool) error {
	dir, err := c.reassemblySpool(fi)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "stream-*.tar")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	fsc := c.fs()
	fetch := func(hash string) ([]byte, error) { return fsc.GetChunk(hash) }
	gotSHA, n, aerr := filestore.AssembleStream(tmp, fi.Chunks, fetch)
	if cerr := tmp.Close(); aerr == nil {
		aerr = cerr
	}
	if aerr != nil {
		return fmt.Errorf("重组 %s 失败: %w", fi.Name, aerr)
	}
	if gotSHA != fi.SHA256 || n != fi.SizeBytes {
		return fmt.Errorf("payload %s 整流校验不一致（清单 size=%d sha256=%s，重组 size=%d sha256=%s）",
			fi.Name, fi.SizeBytes, fi.SHA256, n, gotSHA)
	}
	f, err := os.Open(tmpName)
	if err != nil {
		return err
	}
	defer f.Close()
	return extractTarStream(f, fi, dstDir, plain)
}

func (c *srvClient) isLocal() bool { return false }

// extractPayload is restore's payload entry point: resumable
// download to the local cache, verify, extract, then drop the cached
// file. When the cache cannot hold the payload it falls back to the
// streaming form (no resume, but no space requirement either).
func extractPayload(c *srvClient, backupName string, fi backup.FileInfo, dstDir string, plain bool) error {
	lp, err := c.downloadPayload(backupName, fi)
	if err == errPayloadNoSpace {
		run.Info("%s 较大且缓存空间不足，改用流式下载（不可断点续传）", fi.Name)
		return c.downloadExtract(backupName, fi, dstDir, plain)
	}
	if err != nil {
		return err
	}
	defer os.Remove(lp)
	return extractPayloadFile(lp, fi, dstDir, plain)
}

// ---------- connection setup: token + TLS fingerprint pinning ----------

// The connection plumbing (TLS fingerprint pinning dialer) lives
// in internal/netcli, shared with altbackup/altrestore; this
// wrapper keeps altroot's own client type and call sites.

func dialServer(serverURL, token, pin string, insecure, assumeYes bool) (*srvClient, error) {
	nc, err := netcli.Dial(serverURL, token, pin, insecure, assumeYes)
	if err != nil {
		return nil, err
	}
	return &srvClient{base: nc.Base, token: nc.Token, hc: nc.HC}, nil
}

// ---------- commands ----------

type netFlags struct {
	server, token, name, pin string
	to, from                 string // local backup directory (--to writes, --from reads)
	force, yes, insecure     bool
	snapshotsOf              string // backups --snapshots NAME: list a set's snapshots
	snapshot                 string // restore/rm-backup --snapshot ID (phase 3)
	spoolDir                 string // backup/restore --spool-dir DIR: chunked-payload spool override
}

func parseNetFlags(args []string, withName bool) netFlags {
	var f netFlags
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--server":
			if i+1 < len(args) {
				i++
				f.server = args[i]
			}
		case "--name":
			if i+1 < len(args) {
				i++
				f.name = args[i]
			}
		case "--token":
			if i+1 < len(args) {
				i++
				f.token = args[i]
			}
		case "--pin":
			if i+1 < len(args) {
				i++
				f.pin = args[i]
			}
		case "--to":
			if i+1 < len(args) {
				i++
				f.to = args[i]
			}
		case "--snapshots":
			if i+1 < len(args) {
				i++
				f.snapshotsOf = args[i]
			}
		case "--snapshot":
			if i+1 < len(args) {
				i++
				f.snapshot = args[i]
			}
		case "--spool-dir":
			if i+1 < len(args) {
				i++
				f.spoolDir = args[i]
			}
		case "--force":
			f.force = true
		case "--insecure":
			f.insecure = true
		case "-y":
			f.yes = true
		default:
			run.Die("未知参数: %s", args[i])
		}
	}
	if f.yes || os.Getenv("ALTROOT_YES") == "1" {
		f.yes = true
	}
	// Destination: exactly one of --server (network) and --to
	// (local directory). The token rules apply to the server only.
	if f.to != "" && f.server != "" {
		run.Die("--server 与 --to 不能同时指定")
	}
	if f.to == "" {
		if f.server == "" {
			run.Die("必须指定备份目标：--server URL 或 --to 本地目录")
		}
		if f.token == "" {
			f.token = os.Getenv("ALTROOT_TOKEN")
		}
		if f.token == "" {
			run.Die("需要访问令牌：--token 或环境变量 ALTROOT_TOKEN")
		}
	}
	if withName && f.name == "" {
		run.Die("必须指定 --name")
	}
	return f
}

func (f netFlags) dial() *srvClient {
	cli, err := dialServer(f.server, f.token, f.pin, f.insecure, f.yes)
	if err != nil {
		run.Die("%v", err)
	}
	return cli
}

// countingWriter counts bytes flowing through it.
type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// uploadTarGz archives srcDir as a streaming tar.gz payload and
// hands it to the destination sink, verifying the destination's
// size/SHA-256 against the locally computed ones. plain selects
// bare tar flags without ACL/xattr/ SELinux handling — required
// for the ESP, whose FAT filesystem cannot carry those attributes
// in either direction. excludes are tar --exclude patterns (the
// live swapfile: its content is not backed up, restore recreates
// it empty; and a local destination directory inside the archived
// filesystem, which must not pack itself).
func uploadTarGz(sink payloadSink, backupName, payloadFile, srcDir string, plain bool, excludes []string) (backup.FileInfo, error) {
	var extra []string
	if !plain {
		var err error
		extra, _, err = diskbackup.TarAttrFlags()
		if err != nil {
			return backup.FileInfo{}, err
		}
	}
	args := append([]string{}, extra...)
	for _, ex := range excludes {
		if ex != "" {
			args = append(args, "--exclude="+ex)
		}
	}
	args = append(args, "--numeric-owner", "--sparse", "--one-file-system", "-cf", "-", "-C", srcDir, ".")
	pr, pw := io.Pipe()
	h := sha256.New()
	cw := &countingWriter{w: io.MultiWriter(pw, h)}
	errCh := make(chan error, 1)
	go func() {
		gw, err := gzip.NewWriterLevel(cw, gzip.DefaultCompression)
		if err != nil {
			errCh <- err
			pw.CloseWithError(err)
			return
		}
		cmd := exec.Command("tar", args...)
		cmd.Stdout = gw
		cmd.Stderr = os.Stderr
		err = cmd.Run()
		if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 1 {
			// GNU tar exit 1 = "some files differ": files changed
			// while being read (e.g. /sys on a live root). The
			// archive itself is complete; inherent to hot backup.
			run.Info("tar: 打包 %s 时有文件发生变化（热备份可接受）", srcDir)
			err = nil
		}
		if cerr := gw.Close(); err == nil {
			err = cerr
		}
		errCh <- err
		pw.CloseWithError(err)
	}()
	size, sha, err := sink.putPayload(backupName, payloadFile, pr)
	if err != nil {
		return backup.FileInfo{}, fmt.Errorf("%s %s 失败: %w",
			pickText(sink.isLocal(), "上传", "写入"), payloadFile, err)
	}
	if terr := <-errCh; terr != nil {
		return backup.FileInfo{}, fmt.Errorf("打包 %s 失败: %w", srcDir, terr)
	}
	local := hex.EncodeToString(h.Sum(nil))
	if sha != local || size != cw.n {
		return backup.FileInfo{}, fmt.Errorf("payload %s 校验不一致（本地 size=%d sha256=%s，%s size=%d sha256=%s）",
			payloadFile, cw.n, local, pickText(sink.isLocal(), "服务器", "目标"), size, sha)
	}
	return backup.FileInfo{Name: payloadFile, SHA256: local, SizeBytes: size}, nil
}

// fs returns a netcli view of this connection for the filestore
// (chunk store) endpoints — the same connection, token and
// pinned transport, shared with altbackup/altrestore.
// diskClient builds the diskbackup engine client from this
// connection. The engine client carries no machine code, exactly
// like the old srvClient path: old tools do not report one.
func (c *srvClient) diskClient() *diskbackup.Client {
	return &diskbackup.Client{NC: c.fs(), SpoolDir: c.spoolDir}
}

func (c *srvClient) fs() *netcli.Client {
	return &netcli.Client{Base: c.base, Token: c.token, HC: c.hc}
}

// pickText selects the wording for the two backup modes. The
// server form is the historical upload/download vocabulary and
// must stay byte-for-byte identical; the local form talks about
// writing and unpacking files in a directory instead.
func pickText(local bool, server, localForm string) string {
	if local {
		return localForm
	}
	return server
}

func cmdBackup(args []string) {
	run.NeedRoot()
	f := parseNetFlags(args, false)
	src, err := diskbackup.Discover("auto")
	if err != nil {
		run.Die("%v", err)
	}
	for _, skipped := range src.SkippedParts {
		run.Info("未挂载分区 %s 未纳入备份，已跳过", skipped)
	}
	if src.SwapfilePath != "" {
		run.Info("检测到在用 swapfile %s（%s），备份不保存其内容，恢复时重建为空 swapfile", src.SwapfilePath, diskbackup.Human(src.SwapfileSize))
	}
	host, _ := os.Hostname()
	name := f.name
	if name == "" {
		name = fmt.Sprintf("%s-%s", host, time.Now().Format("20060102-150405"))
	}
	if !backup.ValidName(name) {
		run.Die("备份名不合法: %q（只允许字母数字与 . _ -，且不含 ..）", name)
	}

	items, lvInfos := diskbackup.PlanUnits(src)
	if items, err = diskbackup.AppendESPUnit(src, items); err != nil {
		run.Die("%v", err)
	}

	// Destination: the server, or a local directory with the same
	// on-disk layout. Server-mode payloads are stored chunked in
	// the server's chunk store (phase 2); local mode keeps the
	// blob form. The server flow runs in the diskbackup engine;
	// the local flow below reuses its planning and manifest.
	if f.to != "" {
		cmdBackupLocal(f, src, name, host, items, lvInfos)
		return
	}
	cli := f.dial()
	cli.spoolDir = f.spoolDir
	if _, err := diskbackup.Run(cli.diskClient(), src, items, lvInfos, diskbackup.Options{
		Name: name, Version: version, Force: f.force, DestLabel: f.server,
		Yes:     f.yes,
		Confirm: func() bool { return run.Confirm("ALTROOT_YES", "开始备份并上传？") },
	}); err != nil {
		run.Die("%v", err)
	}
}

// cmdBackupLocal is the local-directory half of cmdBackup: same
// manifest and plan as the server flow, blob payloads instead of
// chunked upload, and the local store's own commit.
func cmdBackupLocal(f netFlags, src diskbackup.Source, name, host string, items []diskbackup.Unit, lvInfos []backup.LVInfo) {
	store, err := openLocalStore(f.to)
	if err != nil {
		run.Die("本地备份目录不合法: %v", err)
	}
	if err := store.ensureDirs(); err != nil {
		run.Die("创建本地备份目录失败: %v", err)
	}
	if existing, err := store.list(); err == nil {
		for _, b := range existing {
			if b.Name == name && !f.force {
				run.Die("本地目录中已存在同名备份 %q（覆盖请加 --force）", name)
			}
		}
	}
	// Local mode only: keep the destination out of its own backup
	// and refuse up front when the directory cannot hold the set.
	dirExcludes := map[string]string{}
	for _, it := range items {
		pat, isRoot := localDirExclude(it.Dir, store.dir)
		if isRoot {
			run.Die("本地备份目录 %s 就是文件系统 %s 的挂载根，无法把它从自己的备份中排除，请换一个目录", store.dir, it.Dir)
		}
		if pat != "" {
			dirExcludes[it.Payload] = pat
		}
	}
	est := estimateBackupBytes(items)
	if avail := diskbackup.FreeBytesOf(store.dir); est+est/10 > avail {
		run.Die("本地备份目录空间不足：预计 payload 约 %s，目录 %s 可用 %s", diskbackup.Human(est), store.dir, diskbackup.Human(avail))
	}

	man := diskbackup.BuildManifest(src, name, version, host, lvInfos)
	diskbackup.PrintPlan(src, name, store.dir, man, items)
	if !f.yes && !run.Confirm("ALTROOT_YES", "开始备份并写入？") {
		run.Die("已取消")
	}

	start := time.Now()
	for _, it := range items {
		excl := []string{it.Exclude}
		if p := dirExcludes[it.Payload]; p != "" {
			excl = append(excl, p)
		}
		run.Info("打包 %s（源 %s）...", it.Payload, it.Dir)
		fi, err := uploadTarGz(store, name, it.Payload, it.Dir, it.Kind == "esp", excl)
		if err != nil {
			run.Die("%v（备份未提交，本地目录中只有暂存残片，可重跑）", err)
		}
		run.Info("  完成：%s（压缩后）", diskbackup.Human(uint64(fi.SizeBytes)))
		fi.Kind, fi.LV = it.Kind, it.LV
		man.Files = append(man.Files, fi)
	}
	if err := man.Validate(); err != nil {
		run.Die("清单自检失败: %v", err)
	}
	if err := store.putManifest(man); err != nil {
		run.Die("写入清单失败: %v", err)
	}
	if err := store.commit(name, f.force); err != nil {
		run.Die("本地提交备份失败: %v", err)
	}
	fmt.Printf("备份完成：%s，共 %s（压缩后），用时 %s\n",
		name, diskbackup.Human(uint64(man.TotalSize())), time.Since(start).Round(time.Second))
}

func cmdBackups(args []string) {
	f := parseNetFlags(args, false)
	if f.snapshotsOf != "" {
		// Set snapshots (phase 3) are a server-side concept;
		// local-directory sets hold a single state.
		if f.to != "" {
			run.Die("集快照是 altserver 的功能，本地目录模式的备份集没有快照")
		}
		if !backup.ValidName(f.snapshotsOf) {
			run.Die("备份名不合法: %q", f.snapshotsOf)
		}
		cli := f.dial()
		snaps, err := cli.listSnapshots(f.snapshotsOf)
		if err != nil {
			run.Die("获取备份 %q 的快照列表失败: %v", f.snapshotsOf, err)
		}
		fmt.Printf(run.Tr("备份 %q 的快照（共 %d 个；* 为最新）:")+"\n", f.snapshotsOf, len(snaps))
		fmt.Printf("%-18s %-22s %-16s %8s %12s\n", "快照 ID", "创建时间", "主机", "文件数", "大小")
		for _, sn := range snaps {
			mark := ""
			if sn.Latest {
				mark = " *"
			}
			fmt.Printf("%-18s %-22s %-16s %8d %12s%s\n",
				sn.ID, sn.CreatedAt, sn.Hostname, sn.Files, diskbackup.Human(uint64(sn.TotalSize)), mark)
		}
		return
	}
	var list []diskbackup.BackupSummary
	if f.to != "" {
		store, err := openLocalStore(f.to)
		if err != nil {
			run.Die("本地备份目录不合法: %v", err)
		}
		list, err = store.list()
		if err != nil {
			run.Die("读取本地备份目录失败: %v", err)
		}
		if len(list) == 0 {
			fmt.Println(run.Tr("本地目录中暂无备份"))
			return
		}
	} else {
		cli := f.dial()
		var err error
		list, err = cli.diskClient().List()
		if err != nil {
			run.Die("获取备份列表失败: %v", err)
		}
		if len(list) == 0 {
			fmt.Println("服务器上暂无备份")
			return
		}
	}
	fmt.Printf("%-28s %-16s %-22s %10s  %s\n", "名称", "主机", "创建时间", "大小", "版本")
	for _, b := range list {
		fmt.Printf("%-28s %-16s %-22s %10s  %s\n",
			b.Name, b.Hostname, b.CreatedAt, diskbackup.Human(uint64(b.TotalSize)), b.AltrootVersion)
	}
}

func cmdRmBackup(args []string) {
	f := parseNetFlags(args, true)
	if f.snapshot != "" && !backup.ValidSnapshotID(f.snapshot) {
		run.Die("快照 ID 不合法: %q", f.snapshot)
	}
	if f.to != "" {
		if f.snapshot != "" {
			run.Die("本地目录模式的备份集没有快照，无法按快照删除")
		}
		store, err := openLocalStore(f.to)
		if err != nil {
			run.Die("本地备份目录不合法: %v", err)
		}
		if !f.yes && !run.Confirm("ALTROOT_YES", fmt.Sprintf(run.Tr("删除本地目录中的备份 %q？"), f.name)) {
			run.Die("已取消")
		}
		if err := store.remove(f.name); err != nil {
			run.Die("删除失败: %v", err)
		}
		fmt.Printf("已删除备份 %q\n", f.name)
		return
	}
	cli := f.dial()
	if f.snapshot != "" {
		if !f.yes && !run.Confirm("ALTROOT_YES", fmt.Sprintf(run.Tr("删除服务器上备份 %q 的快照 %q？（其余快照保留）"), f.name, f.snapshot)) {
			run.Die("已取消")
		}
		if err := cli.removeSnapshot(f.name, f.snapshot); err != nil {
			run.Die("删除快照失败: %v", err)
		}
		fmt.Printf(run.Tr("已删除备份 %q 的快照 %q")+"\n", f.name, f.snapshot)
		return
	}
	if !f.yes && !run.Confirm("ALTROOT_YES", fmt.Sprintf(run.Tr("删除服务器上的备份 %q？"), f.name)) {
		run.Die("已取消")
	}
	if err := cli.remove(f.name); err != nil {
		run.Die("删除失败: %v", err)
	}
	fmt.Printf("已删除备份 %q\n", f.name)
}
