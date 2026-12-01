package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/dengweiquan/altroot/internal/backup"
)

// Local altclient state (state.json under STATE_DIR). It holds
// no secrets: the token lives only in altclient.conf. The file
// is still written 0600 and replaced atomically (tmp + rename),
// so concurrent readers (jobs/backups) always see a whole old
// or new file, never a torn one.
//
// Writers serialize on state.lock (flock): the daemon and a
// concurrent `altclient run` must not interleave a load-modify-
// save cycle and lose each other's update.

// cachedPolicy is the client's copy of a server policy.
type cachedPolicy struct {
	ID       string          `json:"id"`
	ClientID string          `json:"client_id"`
	SetName  string          `json:"set_name"`
	SetType  string          `json:"set_type"`
	Params   json.RawMessage `json:"params"`
	Cron     string          `json:"cron"`
	Timezone string          `json:"timezone"`
	Version  int             `json:"version"`
	RunNow   bool            `json:"run_now"`
}

// executionReport is the wire form of one reported run.
type executionReport struct {
	PolicyID   string `json:"policy_id"`
	SetName    string `json:"set_name"`
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at"`
	Status     string `json:"status"`
	Reason     string `json:"reason"`
	Detail     string `json:"detail"`
	RunNow     bool   `json:"run_now"`
}

// pendingReport is a report the server has not accepted yet
// (server unreachable at report time). It is retried on every
// sync cycle until accepted or permanently rejected.
type pendingReport struct {
	Report   executionReport `json:"report"`
	QueuedAt string          `json:"queued_at"`
}

// executionRecord is one local history entry.
type executionRecord struct {
	PolicyID   string `json:"policy_id"`
	SetName    string `json:"set_name"`
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at"`
	Status     string `json:"status"`
	Reason     string `json:"reason"`
	Detail     string `json:"detail"`
	RunNow     bool   `json:"run_now"`
	Reported   bool   `json:"reported"`
}

// diskSummary mirrors the server's disk-set list entries.
type diskSummary struct {
	Name           string `json:"name"`
	Hostname       string `json:"hostname"`
	CreatedAt      string `json:"created_at"`
	AltrootVersion string `json:"altroot_version"`
	Files          int    `json:"files"`
	TotalSize      int64  `json:"total_size"`
}

// cachedBackups is the last successful `backups` listing, for
// display when the server is unreachable.
type cachedBackups struct {
	At       string                  `json:"at"`
	Disk     []diskSummary           `json:"disk"`
	Filesets []backup.FilesetSummary `json:"filesets"`
}

type state struct {
	Policies    []cachedPolicy    `json:"policies"`
	Pending     []pendingReport   `json:"pending"`
	LastFired   map[string]string `json:"last_fired"`
	History     []executionRecord `json:"history"`
	LastBackups *cachedBackups    `json:"last_backups,omitempty"`
}

func (cfg *config) statePath() string { return filepath.Join(cfg.StateDir, "state.json") }
func (cfg *config) lockPath() string  { return filepath.Join(cfg.StateDir, "state.lock") }

func loadState(cfg *config) (*state, error) {
	st := &state{LastFired: map[string]string{}}
	data, err := os.ReadFile(cfg.statePath())
	if err != nil {
		if os.IsNotExist(err) {
			return st, nil
		}
		return nil, err
	}
	if err := json.Unmarshal(data, st); err != nil {
		return nil, fmt.Errorf("本地状态 %s 已损坏: %v（删掉它可重建，代价是丢失本地缓存策略与执行史）", cfg.statePath(), err)
	}
	if st.LastFired == nil {
		st.LastFired = map[string]string{}
	}
	return st, nil
}

func saveState(cfg *config, st *state) error {
	if err := os.MkdirAll(cfg.StateDir, 0755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := cfg.statePath() + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, cfg.statePath())
}

// mutateState runs fn against the state under the state lock:
// load, modify, save, all serialized against other writers.
// Network calls must happen outside fn (never hold the lock
// across a server round-trip, except flushPending which posts
// under the lock deliberately so two flushers cannot both post
// the same queued report).
func mutateState(cfg *config, fn func(st *state) error) error {
	if err := os.MkdirAll(cfg.StateDir, 0755); err != nil {
		return err
	}
	f, err := os.OpenFile(cfg.lockPath(), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	st, err := loadState(cfg)
	if err != nil {
		return err
	}
	if err := fn(st); err != nil {
		return err
	}
	return saveState(cfg, st)
}

func nowRFC3339() string { return time.Now().UTC().Format(time.RFC3339) }
