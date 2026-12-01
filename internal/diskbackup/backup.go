package diskbackup

import (
	"fmt"
	"os"
	"time"

	"github.com/dengweiquan/altroot/internal/backup"
	"github.com/dengweiquan/altroot/internal/distro"
	"github.com/dengweiquan/altroot/internal/run"
)

// Options controls one server-mode whole-disk backup run.
type Options struct {
	// Name is the backup set name (the server's commit key).
	Name string
	// Version is the caller's version constant, recorded in the
	// manifest. The library never reads a version constant itself,
	// so cmd/altroot and cmd/altclient report their own versions.
	Version string
	// Force, for a scheduled re-backup, commits as a new snapshot
	// over an existing set (old snapshots are kept). Manual
	// altroot backup passes false and keeps the duplicate refusal.
	Force bool
	// DestLabel is printed in the plan header (the server URL).
	DestLabel string
	// Yes skips the confirmation (altclient passes true: a daemon
	// never prompts).
	Yes bool
	// Confirm is the interactive confirmation, used only when Yes
	// is false. The caller defines the prompt (cmd/altroot asks
	// "开始备份并上传？" via run.Confirm with ALTROOT_YES). A nil
	// Confirm with Yes=false is a programming error and fails
	// the run instead of hanging on stdin.
	Confirm func() bool
}

// Result summarizes a completed server-mode backup.
type Result struct {
	Name     string
	Logical  int64 // uncompressed tar bytes across all payloads
	Hit      int64 // bytes already in the pool (deduplicated, not uploaded)
	Added    int64 // newly stored bytes (compressed, server-recorded)
	Duration time.Duration
}

// BuildManifest assembles the backup manifest from a discovered
// source and its planned LV infos, without payload files (the run
// appends those as each unit uploads). Shared by the server run
// and by cmd/altroot's local-directory mode, which previously built
// the same manifest inline.
func BuildManifest(src Source, name, version, host string, lvInfos []backup.LVInfo) *backup.Manifest {
	kernel, _ := run.Out("uname", "-r")
	di := distro.Detect()
	layout := backup.LayoutLVM
	if src.Parts {
		layout = backup.LayoutPartitions
	}
	man := &backup.Manifest{
		Format: backup.FormatVersion, Name: name, Hostname: host,
		CreatedAt:      time.Now().UTC().Format(time.RFC3339),
		AltrootVersion: version, DistroID: di.ID, DistroFamily: string(di.Family),
		Kernel: kernel, Layout: layout, SourceVG: src.VG, SourceVGUUID: src.VGUUID, SourceDisk: src.Disk,
		BootMiB: src.BootMiB, EspMiB: src.EspMiB, LVs: lvInfos,
		BootUUID: src.BootUUID, BootFSType: src.BootFSType, EspUUID: src.EspUUID,
		BootInRoot:   src.BootInRoot,
		SwapfilePath: src.SwapfilePath, SwapfileSize: src.SwapfileSize,
	}
	if src.Parts {
		// Restore rebuilds the source /boot and ESP device paths
		// from these numbers (fstab device-path remapping).
		man.BootPart = partNumber(src.Disk, src.BootDev)
		man.EspPart = partNumber(src.Disk, src.EspDev)
	}
	if src.Bios {
		man.BootMode = "bios"
	} else {
		man.BootMode = "uefi"
	}
	return man
}

// AppendESPUnit adds the ESP payload to a planned unit list. The ESP
// mountpoint needs a runtime lookup, so planBackupUnits cannot add
// it. An ESP that exists but is not mounted is a hard error (the
// caller must mount it, usually at /boot/efi, first).
func AppendESPUnit(src Source, items []Unit) ([]Unit, error) {
	if src.EspDev == "" {
		return items, nil
	}
	mnt, err := run.Out("findmnt", "-rno", "TARGET", "-S", src.EspDev)
	if err != nil || mnt == "" {
		return nil, fmt.Errorf(run.Tr("ESP %s 未挂载，无法备份（先 mount 到 /boot/efi）"), src.EspDev)
	}
	return append(items, Unit{Payload: "esp.tar.gz", Dir: mnt, Kind: "esp"}), nil
}

// PrintPlan prints the backup plan header exactly as cmd/altroot's
// backup command always did, for both the server run and the local
// mode (which calls it directly).
func PrintPlan(src Source, name, destLabel string, man *backup.Manifest, items []Unit) {
	host, _ := os.Hostname()
	fmt.Printf(run.Tr("备份计划：%s -> %s\n"), host, destLabel)
	if src.Parts {
		fmt.Printf(run.Tr("  备份名: %s（源盘 %s，分区布局，%s 模式）\n"), name, src.Disk, man.BootMode)
	} else {
		fmt.Printf(run.Tr("  备份名: %s（源 VG %s，%s 模式）\n"), name, src.VG, man.BootMode)
	}
	for _, it := range items {
		fmt.Printf("  %-24s %s\n", it.Payload, it.Dir)
	}
}

// Run performs one server-mode whole-disk backup: duplicate check,
// manifest, plan, confirmation, per-unit chunked upload with
// catalog, manifest upload, and the commit that installs a new
// snapshot. Errors are wrapped with the same stage wording
// cmd/altroot's server flow used (upload errors note the backup is
// uncommitted and rerunnable); the caller prints or reports them.
//
// The caller must already have passed the license gate (see the
// package doc): Run itself does not gate, and it never prompts
// unless the caller supplies Confirm.
func Run(c *Client, src Source, items []Unit, lvInfos []backup.LVInfo, opts Options) (Result, error) {
	// Duplicate check: an existing set without --force refuses.
	// A list failure does not block the backup (the server's
	// commit refuses duplicates with 409 if one exists).
	if existing, err := c.List(); err == nil {
		for _, b := range existing {
			if b.Name == opts.Name && !opts.Force {
				return Result{}, fmt.Errorf(run.Tr("服务器上已存在同名备份 %q（再次备份将生成新快照、旧快照保留，请加 --force）"), opts.Name)
			}
		}
	}
	host, _ := os.Hostname()
	man := BuildManifest(src, opts.Name, opts.Version, host, lvInfos)
	PrintPlan(src, opts.Name, opts.DestLabel, man, items)
	if !opts.Yes {
		if opts.Confirm == nil {
			return Result{}, fmt.Errorf(run.Tr("内部错误：未设置备份确认回调"))
		}
		if !opts.Confirm() {
			return Result{}, fmt.Errorf(run.Tr("已取消"))
		}
	}

	start := time.Now()
	var totLogical, totHit, totAdded int64
	for _, it := range items {
		excl := []string{it.Exclude}
		run.Info("打包上传 %s（源 %s，块存储）...", it.Payload, it.Dir)
		fi, st, cat, err := c.UploadChunked(opts.Name, it.Payload, it.Dir, it.Kind == "esp", excl)
		if err != nil {
			return Result{}, fmt.Errorf(run.Tr("%v（备份未提交，服务器上只有暂存残片，可重跑）"), err)
		}
		if err := c.PutCatalog(opts.Name, it.Payload, cat); err != nil {
			run.Warn("上传目录索引 %s 失败（备份继续，浏览将走扫描）: %v", it.Payload, err)
		}
		totLogical += st.logical
		totHit += st.hit
		totAdded += st.added
		run.Info("  完成：逻辑 %s，新增存储 %s（其余为去重命中）",
			Human(uint64(st.logical)), Human(uint64(st.added)))
		fi.Kind, fi.LV = it.Kind, it.LV
		man.Files = append(man.Files, fi)
	}
	if err := man.Validate(); err != nil {
		return Result{}, fmt.Errorf(run.Tr("清单自检失败: %v"), err)
	}
	if err := c.PutManifest(man); err != nil {
		return Result{}, fmt.Errorf(run.Tr("上传清单失败: %v"), err)
	}
	if err := c.Commit(opts.Name, opts.Force); err != nil {
		return Result{}, fmt.Errorf(run.Tr("服务器提交备份失败: %v"), err)
	}
	dur := time.Since(start)
	fmt.Printf(run.Tr("备份完成：%s，用时 %s")+"\n", opts.Name, dur.Round(time.Second))
	fmt.Printf(run.Tr("  逻辑大小：%s")+"\n", Human(uint64(totLogical)))
	fmt.Printf(run.Tr("  命中已有块：%s（去重，未上传）")+"\n", Human(uint64(totHit)))
	fmt.Printf(run.Tr("  新增存储：%s（本次上传的块，压缩后）")+"\n", Human(uint64(totAdded)))
	return Result{Name: opts.Name, Logical: totLogical, Hit: totHit, Added: totAdded, Duration: dur}, nil
}
