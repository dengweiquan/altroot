package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/dengweiquan/altroot/internal/backup"
	"github.com/dengweiquan/altroot/internal/chunk"
	"github.com/dengweiquan/altroot/internal/diskbackup"
	"github.com/dengweiquan/altroot/internal/filestore"
	"github.com/dengweiquan/altroot/internal/license"
	"github.com/dengweiquan/altroot/internal/run"
)

// execResult is one execution's outcome: the status the server
// records, a short reason, and a longer detail line.
type execResult struct {
	Status string // "success" | "failed" | "skipped"
	Reason string
	Detail string
}

// filesetParams is the normalized params shape for file-set
// policies (mirrors the server's validation).
type filesetParams struct {
	Paths    []string `json:"paths"`
	Excludes []string `json:"excludes,omitempty"`
}

// checkLicense applies the two-mode gate to a producing run
// and returns (allowed, blockReason, warning). It never exits:
// the daemon must report a blocked run, not die on it. The
// resolver ensures the stamp, so the first producing run starts
// the evaluation period and is allowed.
func checkLicense() (allowed bool, blockReason, warning string) {
	st := license.Resolve("altclient", license.MajorOf(version))
	switch license.Gate(st, license.OpProducing) {
	case license.DecideBlock:
		switch st.RefusalKind() {
		case "eval-unknown":
			return false, fmt.Sprintf("评估起始时间无法记录（%v），无法确定评估期；请检查 /etc/altroot 或 ~/.config/altroot 的写入权限", st.EvalErr), ""
		case "eval-not-started":
			return false, "评估期尚未开始且无法建立评估戳记；请检查 /etc/altroot 或 ~/.config/altroot 的写入权限", ""
		case "version-mismatch":
			return false, fmt.Sprintf("商业许可证不包含当前大版本（所购大版本 %s，当前大版本 %s），无法继续执行；请购买新大版本授权或联系 sales@xmweixun.com", st.Lic.Versions, license.MajorOf(version)), ""
		case "binding-mismatch":
			return false, "许可证主机绑定不符，无法继续执行；请在销售网站自助解绑后重新签发，或联系 sales@xmweixun.com", ""
		case "licensed-expired":
			return false, fmt.Sprintf("商业许可证已于 %s 到期，无法继续执行；请联系 sales@xmweixun.com 续期", st.Expires), ""
		default: // "eval-expired"
			return false, fmt.Sprintf("评估期已于 %s 到期，无法继续执行；请联系 sales@xmweixun.com 获取授权", st.Expires), ""
		}
	case license.DecideAllowExpiringSoon:
		if st.Mode == license.ModeLicensed {
			warning = fmt.Sprintf("提醒：商业许可证将于 %s 到期（剩余 %d 天），请尽早联系 sales@xmweixun.com 续期", st.Expires, st.DaysLeft)
		} else {
			warning = fmt.Sprintf("提醒：评估期将于 %s 到期（剩余 %d 天），请尽早联系 sales@xmweixun.com 获取授权", st.Expires, st.DaysLeft)
		}
	}
	// A license accepted on the two-anchor rule alone (UUID did
	// not match) still authorizes, but the run reports it: the
	// binding is degraded and should be rebound at renewal.
	if st.Binding.Degraded() {
		warning += "提示：硬件锚点部分变化（UUID 未对上），授权仍有效；建议下次续期时重新绑定"
	}
	return true, "", warning
}

// executePolicy runs one policy to completion. The license gate
// runs first for every producing policy (disk and file-set
// alike); a blocked run reports failed, never a silent no-op.
func executePolicy(cfg *config, p cachedPolicy) execResult {
	if ok, reason, warning := checkLicense(); !ok {
		return execResult{Status: "failed", Reason: "许可证门控: " + reason}
	} else if warning != "" {
		log.Printf("策略 %s/%s: %s", p.ClientID, p.SetName, warning)
	}
	switch p.SetType {
	case "disk":
		return runDisk(cfg, p)
	case "fileset":
		return runFileset(cfg, p)
	default:
		return execResult{Status: "failed", Reason: fmt.Sprintf("未知集类型 %q", p.SetType)}
	}
}

// runDisk runs a whole-disk policy through the extracted engine
// (internal/diskbackup): the same discovery, planning, chunked
// upload, manifest and commit as altroot backup, minus the
// interactive confirm: a daemon cannot ask. Errors return as
// failed results so the daemon reports them instead of dying.
//
// Parameter mapping (the server normalizes disk policy params to
// {}, so there is nothing to map): the set name comes from the
// policy, the server/token/pin from altclient's own config, the
// spool directory from ALTROOT_SPOOL_DIR (or the engine default —
// there is no per-policy spool field), and the commit always uses
// force=true for the same reason as the file-set path: every run
// after the first re-backs-up an existing set name, and the
// server turns that into a new snapshot (old snapshots retained).
// Disk Params are ignored (the server guarantees {}); a future
// server that adds disk params must update this mapping
// deliberately, not by accident.
func runDisk(cfg *config, p cachedPolicy) execResult {
	if !backup.ValidName(p.SetName) {
		return execResult{Status: "failed", Reason: fmt.Sprintf("策略集名不合法: %q", p.SetName)}
	}
	src, err := diskbackup.Discover("auto")
	if err != nil {
		return execResult{Status: "failed", Reason: fmt.Sprintf("发现本机磁盘布局失败: %v", err)}
	}
	return runDiskWithSrc(cfg, p, src)
}

// runDiskWithSrc is runDisk after discovery, split out so tests
// can drive the engine with a synthetic Source instead of a real
// system disk (the daemon path always passes discovered state).
func runDiskWithSrc(cfg *config, p cachedPolicy, src diskbackup.Source) execResult {
	items, lvInfos := diskbackup.PlanUnits(src)
	var err error
	if items, err = diskbackup.AppendESPUnit(src, items); err != nil {
		return execResult{Status: "failed", Reason: fmt.Sprintf("%v", err)}
	}
	for _, skipped := range src.SkippedParts {
		log.Printf("策略 %s: 未挂载分区 %s 未纳入备份，已跳过", p.SetName, skipped)
	}
	if src.SwapfilePath != "" {
		log.Printf("策略 %s: 检测到在用 swapfile %s，备份不保存其内容，恢复时重建为空 swapfile", p.SetName, src.SwapfilePath)
	}
	cli, err := dial(cfg)
	if err != nil {
		return execResult{Status: "failed", Reason: fmt.Sprintf("连接服务器失败: %v", err)}
	}
	res, err := diskbackup.Run(&diskbackup.Client{NC: cli}, src, items, lvInfos, diskbackup.Options{
		Name: p.SetName, Version: version, Force: true, DestLabel: cfg.ServerURL, Yes: true,
	})
	if err != nil {
		return execResult{Status: "failed", Reason: fmt.Sprintf("执行失败: %v", err)}
	}
	return execResult{Status: "success",
		Reason: "ok",
		Detail: fmt.Sprintf("整盘集 %q 备份完成：用时 %s；逻辑大小 %s，命中已有块 %s，新增存储 %s",
			p.SetName, res.Duration.Round(time.Second),
			run.HumanBytes(res.Logical), run.HumanBytes(res.Hit), run.HumanBytes(res.Added))}
}

// runFileset mirrors altbackup's backup flow exactly (same
// engine, same chunking, same commit protocol), minus the
// interactive confirm: a daemon cannot ask. Errors return as
// failed results so the daemon reports them instead of dying.
func runFileset(cfg *config, p cachedPolicy) execResult {
	var fp filesetParams
	if err := json.Unmarshal(p.Params, &fp); err != nil {
		return execResult{Status: "failed", Reason: fmt.Sprintf("策略参数无效: %v", err)}
	}
	if len(fp.Paths) == 0 {
		return execResult{Status: "failed", Reason: "策略参数无 paths 路径"}
	}
	cli, err := dial(cfg)
	if err != nil {
		return execResult{Status: "failed", Reason: fmt.Sprintf("连接服务器失败: %v", err)}
	}
	host, _ := os.Hostname()
	params := chunk.DefaultParams()
	m, skipped, err := filestore.Scan(fp.Paths, fp.Excludes, p.SetName, host, "altclient", version, params)
	if err != nil {
		return execResult{Status: "failed", Reason: fmt.Sprintf("扫描路径失败: %v", err)}
	}
	m.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	for _, sk := range skipped {
		log.Printf("策略 %s: 跳过非常规文件（设备/管道/套接字）: %s", p.SetName, sk)
	}
	unique := m.UniqueChunks()
	hashes := make([]string, len(unique))
	rawByHash := map[string]int64{}
	for i, c := range unique {
		hashes[i] = c.Hash
		rawByHash[c.Hash] = int64(c.Size)
	}
	missingList, err := cli.ProbeMissing(hashes)
	if err != nil {
		return execResult{Status: "failed", Reason: fmt.Sprintf("向服务器查询缺失块失败: %v", err)}
	}
	missing := map[string]bool{}
	var hitBytes int64
	for _, c := range unique {
		hitBytes += int64(c.Size)
	}
	for _, h := range missingList {
		missing[h] = true
		hitBytes -= rawByHash[h]
	}
	start := time.Now()
	var uploadedStored int64
	put := func(hash string, stored []byte, compressed bool) (int64, error) {
		sz, err := cli.PutChunk(hash, stored, compressed)
		if err == nil {
			uploadedStored += sz
		}
		return sz, err
	}
	for i := range m.Files {
		e := &m.Files[i]
		if e.Type != backup.FileKindFile || len(e.Chunks) == 0 {
			continue
		}
		if err := filestore.UploadChunks(e, missing, true, params, put); err != nil {
			return execResult{Status: "failed", Reason: fmt.Sprintf("%v（文件集未提交，可重跑）", err)}
		}
	}
	if len(missing) > 0 {
		return execResult{Status: "failed", Reason: fmt.Sprintf("仍有 %d 个块未上传，文件集未提交", len(missing))}
	}
	if err := m.Validate(); err != nil {
		return execResult{Status: "failed", Reason: fmt.Sprintf("清单自检失败: %v", err)}
	}
	// Scheduled runs commit with force=true: every run after
	// the first re-backs-up an existing set name, and the
	// server's snapshot semantics turn that into a new
	// snapshot (old snapshots retained) — exactly what a
	// schedule means. With force=false the second run of any
	// policy would 409 forever ("集已存在"). Manual altbackup
	// keeps its explicit --force flag; the unattended scheduler
	// cannot ask, so it always intends a new snapshot.
	if err := cli.CommitFileset(m, true); err != nil {
		return execResult{Status: "failed", Reason: fmt.Sprintf("服务器提交文件集失败: %v", err)}
	}
	return execResult{Status: "success",
		Reason: "ok",
		Detail: fmt.Sprintf("文件集 %q 备份完成：%d 个条目，用时 %s；逻辑大小 %s，命中已有块 %s，新增存储 %s",
			p.SetName, len(m.Files), time.Since(start).Round(time.Second),
			run.HumanBytes(m.LogicalSize()), run.HumanBytes(hitBytes), run.HumanBytes(uploadedStored))}
}
