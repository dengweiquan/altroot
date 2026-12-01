package main

import (
	"fmt"
	"os"
	"time"

	"github.com/dengweiquan/altroot/internal/backup"
	"github.com/dengweiquan/altroot/internal/run"
)

func cmdSync(cfg *config) {
	added, updated, deleted, flushed, remaining, err := syncCycle(cfg)
	if err != nil {
		run.Die("同步失败: %v", err)
	}
	fmt.Printf("同步完成：新增 %d，更新 %d，删除 %d，补报 %d，待补报 %d\n",
		added, updated, deleted, flushed, remaining)
}

func printBackups(disk []diskSummary, fss []backup.FilesetSummary) {
	if len(disk) == 0 && len(fss) == 0 {
		fmt.Println("服务器上暂无备份")
		return
	}
	fmt.Printf("整盘备份（%d 个）:\n", len(disk))
	fmt.Printf("%-28s %-16s %-22s %10s  %s\n", "名称", "主机", "创建时间", "大小", "版本")
	for _, b := range disk {
		fmt.Printf("%-28s %-16s %-22s %10s  %s\n",
			b.Name, b.Hostname, b.CreatedAt, run.HumanBytes(b.TotalSize), b.AltrootVersion)
	}
	fmt.Printf("文件集（%d 个）:\n", len(fss))
	fmt.Printf("%-28s %-16s %-22s %6s %10s %10s  %s\n", "名称", "主机", "创建时间", "文件数", "逻辑大小", "存储大小", "版本")
	for _, f := range fss {
		fmt.Printf("%-28s %-16s %-22s %6d %10s %10s  %s\n",
			f.Name, f.Hostname, f.CreatedAt, f.Files,
			run.HumanBytes(f.TotalSize), run.HumanBytes(f.StoredSize), f.ToolVersion)
	}
}

// cmdBackups lists disk sets and file sets in one view. When
// the server is unreachable it falls back to the last cached
// listing (with a note) instead of failing outright.
func cmdBackups(cfg *config) {
	cli, err := dial(cfg)
	if err != nil {
		if st, serr := loadState(cfg); serr == nil && st.LastBackups != nil {
			fmt.Printf("服务器不可达（%v），显示缓存列表（%s）：\n", err, st.LastBackups.At)
			printBackups(st.LastBackups.Disk, st.LastBackups.Filesets)
			return
		}
		run.Die("连接服务器失败: %v（无缓存列表）", err)
	}
	var disk []diskSummary
	if err := cli.DoJSON("GET", "/v1/backups", nil, &disk); err != nil {
		run.Die("获取整盘备份列表失败: %v", err)
	}
	fss, err := cli.ListFilesets()
	if err != nil {
		run.Die("获取文件集列表失败: %v", err)
	}
	printBackups(disk, fss)
	_ = mutateState(cfg, func(st *state) error {
		st.LastBackups = &cachedBackups{At: nowRFC3339(), Disk: disk, Filesets: fss}
		return nil
	})
}

func cmdJobs(cfg *config) {
	st, err := loadState(cfg)
	if err != nil {
		run.Die("读取本地状态失败: %v", err)
	}
	if len(st.Policies) == 0 && len(st.History) == 0 {
		fmt.Println("本机暂无策略与执行史（先启动 daemon 或执行 altclient sync 同步策略）")
		return
	}
	fmt.Printf("本机策略（%d 个）:\n", len(st.Policies))
	fmt.Printf("%-24s %-16s %-8s %-16s %-16s %4s  %s\n", "策略 ID", "集名", "类型", "周期", "时区", "版本", "立即跑一次")
	for _, p := range st.Policies {
		runNow := "否"
		if p.RunNow {
			runNow = "是"
		}
		fmt.Printf("%-24s %-16s %-8s %-16s %-16s %4d  %s\n",
			p.ID, p.SetName, p.SetType, p.Cron, p.Timezone, p.Version, runNow)
	}
	if len(st.Pending) > 0 {
		fmt.Printf("待补报 %d 条（服务器恢复后下次同步补报）\n", len(st.Pending))
	}
	fmt.Println("执行史（最近 20 条，新的在前）:")
	n := 0
	for i := len(st.History) - 1; i >= 0 && n < 20; i, n = i-1, n+1 {
		h := st.History[i]
		reported := "已回报"
		if !h.Reported {
			reported = "未回报"
		}
		fmt.Printf("%s %-16s %-8s %-8s %s\n", h.StartedAt, h.SetName, h.Status, reported, h.Reason)
	}
}

// cmdRun executes one policy immediately by id or set name. A
// manual run of a run-now policy satisfies that one-shot: the
// report carries run_now=true (consuming the server flag) and
// the local flag is cleared, so the daemon does not fire it
// again on the next tick. A manual run never consumes another
// policy's one-shot. Exit 0 only on success.
func cmdRun(cfg *config, arg string) {
	st, err := loadState(cfg)
	if err != nil {
		run.Die("读取本地状态失败: %v", err)
	}
	var p *cachedPolicy
	for i := range st.Policies {
		if st.Policies[i].ID == arg {
			p = &st.Policies[i]
			break
		}
	}
	if p == nil {
		var matches []*cachedPolicy
		for i := range st.Policies {
			if st.Policies[i].SetName == arg {
				matches = append(matches, &st.Policies[i])
			}
		}
		switch len(matches) {
		case 1:
			p = matches[0]
		case 0:
			// Fall through to the not-found error below.
		default:
			fmt.Fprintf(os.Stderr, "集名 %q 对应多个策略，请用策略 ID：\n", arg)
			for _, m := range matches {
				fmt.Fprintf(os.Stderr, "  %s %s %s\n", m.ID, m.SetName, m.SetType)
			}
			os.Exit(1)
		}
	}
	if p == nil {
		run.Die("找不到策略 %q（用 altclient jobs 看本机策略）", arg)
	}
	runNow := p.RunNow
	started := time.Now()
	res := executePolicy(cfg, *p)
	finished := time.Now()
	s, f := started.UTC().Format(time.RFC3339), finished.UTC().Format(time.RFC3339)
	if runNow {
		_ = mutateState(cfg, func(st *state) error {
			for i := range st.Policies {
				if st.Policies[i].ID == p.ID {
					st.Policies[i].RunNow = false
				}
			}
			return nil
		})
	}
	finishExecution(cfg,
		executionRecord{PolicyID: p.ID, SetName: p.SetName,
			StartedAt: s, FinishedAt: f, Status: res.Status,
			Reason: res.Reason, Detail: res.Detail, RunNow: runNow},
		executionReport{PolicyID: p.ID, SetName: p.SetName,
			StartedAt: s, FinishedAt: f, Status: res.Status,
			Reason: res.Reason, Detail: res.Detail, RunNow: runNow})
	fmt.Printf("执行结束：%s（%s）\n", res.Status, res.Reason)
	if res.Detail != "" {
		fmt.Println(res.Detail)
	}
	if res.Status != "success" {
		os.Exit(1)
	}
}
