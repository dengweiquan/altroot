package main

// altclient is the altserver policy execution agent: it runs
// as a systemd service, syncs backup policies from the server
// (the server never connects to clients), schedules them in
// their own timezones, runs file-set and whole-disk backups with
// the in-repo engines, and reports every execution back.

import (
	"fmt"
	"os"

	"github.com/dengweiquan/altroot/internal/run"
)

// version tracks the altroot release line; it is NOT bumped by
// v1.9.0 work (the task forbids touching version constants).
const version = "1.11.0"

func usage() {
	if run.English {
		fmt.Printf(`Usage: altclient <command>

  daemon     Run the policy scheduler in the foreground (systemd Type=simple runs this)
  sync       Sync policies from the server once (and flush queued execution reports)
  backups    List disk sets and file sets on the server in one view (cached listing when unreachable)
  jobs       Show local policies and execution history
  run <plan> Execute one policy now, by policy ID or set name (exit 0 only on success)

Config: %s (SERVER_URL, TOKEN, PIN, SYNC_INTERVAL seconds, STATE_DIR)
  ALTCLIENT_CONFIG overrides the config path; ALTCLIENT_STATE_DIR overrides STATE_DIR.
  A manual run of a run-now policy satisfies that one-shot (the daemon will not fire it again).
  Disk and file-set policies both run fully (disk policies use the extracted whole-disk engine).
See man altclient for details
`, defaultConfPath)
		return
	}
	fmt.Printf(`用法: altclient <命令>

  daemon     前台运行策略调度器（systemd Type=simple 跑此命令）
  sync       从服务器同步一次策略（并补报排队的执行回报）
  backups    一处看全服务器上的整盘集与文件集（不可达时显示缓存列表）
  jobs       显示本机策略与执行史
  run <计划> 立即执行一个策略，按策略 ID 或集名（仅成功时退出 0）

配置: %s（SERVER_URL、TOKEN、PIN、SYNC_INTERVAL 秒、STATE_DIR）
  ALTCLIENT_CONFIG 覆盖配置路径；ALTCLIENT_STATE_DIR 覆盖 STATE_DIR。
  手动执行一个带立即跑一次标记的策略即消耗该标记（daemon 不会再跑一次）。
  整盘与文件集策略均完整执行（整盘策略走抽取后的整盘备份引擎）。
详细说明见 man altclient
`, defaultConfPath)
}

func main() {
	run.InitLog("/var/log/altclient.log")
	args := os.Args[1:]
	if len(args) == 0 {
		usage()
		os.Exit(1)
	}
	switch args[0] {
	case "-h", "--help":
		usage()
	case "-V", "--version":
		run.PrintVersion("altclient", version)
	case "daemon", "sync", "backups", "jobs":
		cfg, err := loadConfig("")
		if err != nil {
			run.Die("%v", err)
		}
		switch args[0] {
		case "daemon":
			cmdDaemon(cfg)
		case "sync":
			cmdSync(cfg)
		case "backups":
			cmdBackups(cfg)
		case "jobs":
			cmdJobs(cfg)
		}
	case "run":
		if len(args) < 2 {
			run.Die("用法：altclient run <策略 ID 或集名>")
		}
		cfg, err := loadConfig("")
		if err != nil {
			run.Die("%v", err)
		}
		cmdRun(cfg, args[1])
	default:
		fmt.Fprintf(os.Stderr, "未知命令 %s\n", args[0])
		usage()
		os.Exit(1)
	}
}
