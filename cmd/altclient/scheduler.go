package main

import (
	"log"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/dengweiquan/altroot/internal/cron"
)

// The daemon scheduler: a 30-second tick loop. Each tick fires
// at most one run per policy — the run whose scheduled minute
// is the current minute in the policy's timezone — and dedupes
// by (policy, scheduled minute), so two ticks inside one minute
// never double-fire, and the repeated hour on a fall-back day
// fires once (same wall-clock minute key).
//
// Missed minutes stay missed (plain cron semantics): a daemon
// stopped at 02:00 does not run the 02:00 job at 02:30 when it
// restarts. The operator catches up with a console run-now or
// `altclient run`. The sync loop runs on its own goroutine so
// a hung server never stalls the tick loop.

// runner tracks in-flight executions for single-flight.
type runner struct {
	cfg     *config
	mu      sync.Mutex
	running map[string]bool
	wg      sync.WaitGroup
}

func (r *runner) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.running)
}

// fire starts one execution, unless the policy already has one
// in flight — in which case the new trigger reports a skip
// ("already running") asynchronously, so the tick loop never
// blocks on the network.
func (r *runner) fire(p cachedPolicy, runNow bool) {
	r.mu.Lock()
	if r.running[p.ID] {
		r.mu.Unlock()
		now := nowRFC3339()
		rec := executionRecord{PolicyID: p.ID, SetName: p.SetName,
			StartedAt: now, FinishedAt: now, Status: "skipped",
			Reason: "already running", RunNow: runNow}
		go finishExecution(r.cfg, rec, executionReport{
			PolicyID: p.ID, SetName: p.SetName, StartedAt: now,
			FinishedAt: now, Status: "skipped", Reason: "already running", RunNow: runNow})
		return
	}
	r.running[p.ID] = true
	r.mu.Unlock()
	r.wg.Add(1)
	go func() {
		defer func() {
			r.mu.Lock()
			delete(r.running, p.ID)
			r.mu.Unlock()
			r.wg.Done()
		}()
		started := time.Now()
		res := executePolicy(r.cfg, p)
		finished := time.Now()
		s, f := started.UTC().Format(time.RFC3339), finished.UTC().Format(time.RFC3339)
		finishExecution(r.cfg,
			executionRecord{PolicyID: p.ID, SetName: p.SetName,
				StartedAt: s, FinishedAt: f, Status: res.Status,
				Reason: res.Reason, Detail: res.Detail, RunNow: runNow},
			executionReport{PolicyID: p.ID, SetName: p.SetName,
				StartedAt: s, FinishedAt: f, Status: res.Status,
				Reason: res.Reason, Detail: res.Detail, RunNow: runNow})
		log.Printf("策略 %s/%s 执行结束：%s（%s）", p.ClientID, p.SetName, res.Status, res.Reason)
	}()
}

// minuteDue returns the current minute's key (in the policy
// timezone) and whether it is a scheduled minute. An
// unparseable cron or timezone never fires: the operator fixes
// it in the console, and the daemon logs nothing per tick for
// it (a bad policy must not spam the journal every 30s).
func minuteDue(p cachedPolicy, now time.Time) (key string, due bool) {
	sched, err := cron.Parse(p.Cron)
	if err != nil {
		return "", false
	}
	loc, err := time.LoadLocation(p.Timezone)
	if err != nil {
		return "", false
	}
	t := now.In(loc).Truncate(time.Minute)
	if !sched.Matches(t) {
		return "", false
	}
	return t.Format("2006-01-02T15:04"), true
}

func tickPolicies(cfg *config, r *runner) {
	st, err := loadState(cfg)
	if err != nil {
		log.Printf("读取本地状态失败: %v", err)
		return
	}
	now := time.Now()
	for _, p := range st.Policies {
		if p.RunNow {
			// Clear locally first: the server clears on the
			// run_now report, but a daemon restart before
			// the next sync must not re-fire the one-shot.
			// (Sync only re-sends changed versions, so the
			// local clear survives until the operator sets
			// run-now again, which bumps the version.)
			_ = mutateState(cfg, func(st *state) error {
				for i := range st.Policies {
					if st.Policies[i].ID == p.ID {
						st.Policies[i].RunNow = false
					}
				}
				return nil
			})
			log.Printf("策略 %s/%s: 立即跑一次", p.ClientID, p.SetName)
			r.fire(p, true)
			continue
		}
		key, due := minuteDue(p, now)
		if !due {
			continue
		}
		if st.LastFired[p.ID] == key {
			continue
		}
		_ = mutateState(cfg, func(st *state) error {
			st.LastFired[p.ID] = key
			return nil
		})
		log.Printf("策略 %s/%s: 到点执行（%s）", p.ClientID, p.SetName, key)
		r.fire(p, false)
	}
}

func cmdDaemon(cfg *config) {
	log.Printf("altclient daemon 启动：同步间隔 %d 秒，状态目录 %s", cfg.SyncIntervalSec, cfg.StateDir)
	r := &runner{cfg: cfg, running: map[string]bool{}}

	var syncMu sync.Mutex
	syncing := false
	doSync := func() {
		syncMu.Lock()
		if syncing {
			syncMu.Unlock()
			return
		}
		syncing = true
		syncMu.Unlock()
		defer func() {
			syncMu.Lock()
			syncing = false
			syncMu.Unlock()
		}()
		added, updated, deleted, flushed, remaining, err := syncCycle(cfg)
		if err != nil {
			log.Printf("同步失败：%v（保留本地缓存策略）", err)
			return
		}
		log.Printf("同步完成：新增 %d，更新 %d，删除 %d，补报 %d，待补报 %d",
			added, updated, deleted, flushed, remaining)
	}
	go doSync()

	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	syncTick := time.NewTicker(time.Duration(cfg.SyncIntervalSec) * time.Second)
	defer syncTick.Stop()
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	for {
		select {
		case <-sigCh:
			log.Printf("收到停止信号，等待 %d 个执行中的备份结束…", r.count())
			r.wg.Wait()
			log.Printf("altclient daemon 退出")
			return
		case <-syncTick.C:
			go doSync()
		case <-tick.C:
			tickPolicies(cfg, r)
		}
	}
}
