package main

// altclient is the altserver policy execution agent: it runs
// as a systemd service, syncs backup policies from the server
// (the server never connects to clients), schedules them in
// their own timezones, runs file-set and whole-disk backups with
// the in-repo engines, and reports every execution back.

import (
	"fmt"
	"os"

	"github.com/dengweiquan/altroot/internal/cliopt"
	"github.com/dengweiquan/altroot/internal/run"
)

// version tracks the altroot release line; it is NOT bumped by
// v1.9.0 work (the task forbids touching version constants).
const version = "1.12.1"

func usage() {
	fmt.Print(`Usage: altclient {-D|-u|-l|-j} | -e PLAN
  -D runs the scheduler; -u syncs policies; -l lists backups; -j lists jobs; -e runs a plan.
  Configuration: /etc/altroot/altclient.conf (override: ALTCLIENT_CONFIG).
  -h, --help   Show help.  -V   Show version.
`)
}

var cliSpec = cliopt.Spec{Command: "altclient", ShortHelp: true, Arity: map[rune]int{'h': 0, 'V': 0, 'D': 0, 'u': 0, 'l': 0, 'j': 0, 'e': 0}}

func main() {
	if len(os.Args) > 1 {
		if hint := map[string]string{"daemon": "-D", "sync": "-u", "backups": "-l", "jobs": "-j", "run": "-e PLAN", "--version": "-V"}[os.Args[1]]; hint != "" {
			run.Die("use altclient %s", hint)
		}
	}
	args, err := cliSpec.Scan(os.Args[1:])
	if err != nil {
		run.Die("%v; use altclient -h for the new syntax", err)
	}
	if args.Has('h') || args.Has('V') {
		if len(args.Options) != 1 || len(args.Operands) != 0 {
			run.Die("Use -h or -V on its own")
		}
		if args.Has('h') {
			usage()
		} else {
			run.PrintVersion("altclient", version)
		}
		return
	}
	if len(args.Options) != 1 {
		run.Die("用法: altclient {-D|-u|-l|-j} 或 altclient -e PLAN")
	}
	action := args.Options[0].Rune
	if (action == 'e' && (len(args.Operands) != 1 || args.Operands[0] == "")) || (action != 'e' && len(args.Operands) != 0) {
		run.Die("用法: altclient {-D|-u|-l|-j} 或 altclient -e PLAN")
	}
	run.InitLog("/var/log/altclient.log")
	cfg, err := loadConfig("")
	if err != nil {
		run.Die("%v", err)
	}
	switch action {
	case 'D':
		cmdDaemon(cfg)
	case 'u':
		cmdSync(cfg)
	case 'l':
		cmdBackups(cfg)
	case 'j':
		cmdJobs(cfg)
	case 'e':
		cmdRun(cfg, args.Operands[0])
	}
}
