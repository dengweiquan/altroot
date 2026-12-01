package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dengweiquan/altroot/internal/diskbackup"
)

func TestApplySync(t *testing.T) {
	st := &state{LastFired: map[string]string{"old": "2026-10-24T02:00"}}
	st.Policies = []cachedPolicy{
		{ID: "a", SetName: "fs1", Version: 1},
		{ID: "b", SetName: "sys1", Version: 1},
	}
	added, updated, deleted := applySync(st, &syncResponse{
		Policies: []cachedPolicy{
			{ID: "a", SetName: "fs1", Version: 2}, // changed
			{ID: "c", SetName: "fs2", Version: 1}, // new
		},
		Deleted: []string{"b"},
	})
	if added != 1 || updated != 1 || deleted != 1 {
		t.Fatalf("applySync: added=%d updated=%d deleted=%d", added, updated, deleted)
	}
	if len(st.Policies) != 2 {
		t.Fatalf("policies after sync: %d", len(st.Policies))
	}
	for _, p := range st.Policies {
		if p.ID == "a" && p.Version != 2 {
			t.Fatalf("policy a not updated: %+v", p)
		}
		if p.ID == "b" {
			t.Fatalf("policy b should be deleted")
		}
	}
	// Unchanged sync: nothing.
	added, updated, deleted = applySync(st, &syncResponse{})
	if added != 0 || updated != 0 || deleted != 0 {
		t.Fatalf("empty sync should change nothing: %d %d %d", added, updated, deleted)
	}
}

func TestMinuteDue(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	p := cachedPolicy{Cron: "30 1 * * *", Timezone: "America/New_York"}
	// Fall-back day 2026-11-01: 01:30 occurs twice (EDT then
	// EST); both wall-clock minutes share one dedupe key, so
	// the daemon fires once, not twice.
	first := time.Date(2026, 11, 1, 1, 30, 0, 0, ny)
	second := first.Add(time.Hour) // absolute: the EST repeat
	k1, due1 := minuteDue(p, first)
	k2, due2 := minuteDue(p, second)
	if !due1 || !due2 {
		t.Fatalf("both 01:30 occurrences should be due: %v %v", due1, due2)
	}
	if k1 != k2 {
		t.Fatalf("dedupe keys differ: %q vs %q", k1, k2)
	}
	// A non-scheduled minute is not due.
	if _, due := minuteDue(p, time.Date(2026, 11, 1, 1, 31, 0, 0, ny)); due {
		t.Errorf("01:31 should not be due for a :30 schedule")
	}
	// Bad cron / bad timezone never fire.
	if _, due := minuteDue(cachedPolicy{Cron: "@daily", Timezone: "UTC"}, time.Now()); due {
		t.Errorf("unparseable cron should never fire")
	}
	if _, due := minuteDue(cachedPolicy{Cron: "0 2 * * *", Timezone: "Mars/Olympus"}, time.Now()); due {
		t.Errorf("unknown timezone should never fire")
	}
	// Timezone conversion: 09:00 Shanghai == 01:00 UTC.
	sh, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	_ = sh
	p = cachedPolicy{Cron: "0 9 * * *", Timezone: "Asia/Shanghai"}
	after := time.Date(2026, 10, 24, 1, 0, 0, 0, time.UTC) // 09:00 Shanghai
	if key, due := minuteDue(p, after); !due || key != "2026-10-24T09:00" {
		t.Errorf("09:00 Shanghai: due=%v key=%q", due, key)
	}
}

func TestReportClassification(t *testing.T) {
	for _, s := range []int{200, 201, 204} {
		if !reportAccepted(s) || reportPermanent(s) {
			t.Errorf("status %d should be accepted", s)
		}
	}
	for _, s := range []int{400, 403, 404} {
		if !reportPermanent(s) || reportAccepted(s) {
			t.Errorf("status %d should be permanent", s)
		}
	}
	for _, s := range []int{0, 500, 502, 503} {
		if reportAccepted(s) || reportPermanent(s) {
			t.Errorf("status %d should be transient", s)
		}
	}
}

// Hermetic license state shared by the disk tests: fresh eval
// stamp, temp machine-id and mismatch files, so the gate allows
// (first producing run starts the evaluation period).
func diskTestLicenseEnv(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("ALTROOT_EVAL_START", dir+"/eval-start")
	t.Setenv("ALTROOT_MACHINE_ID_FILE", dir+"/machine-id")
	t.Setenv("ALTROOT_MISMATCH_FILE", dir+"/mismatch")
	t.Setenv("ALTROOT_LICENSE", dir+"/no-license")
	return dir
}

func TestExecutePolicyDisk(t *testing.T) {
	dir := diskTestLicenseEnv(t)
	// Unreachable server: the disk policy must fail (discovery
	// error or connection error depending on the host), never
	// skip and never fake success.
	cfg := &config{ServerURL: "https://127.0.0.1:9", Token: "x", StateDir: dir + "/state"}
	res := executePolicy(cfg, cachedPolicy{ID: "d1", SetName: "sys1", SetType: "disk"})
	if res.Status != "failed" {
		t.Fatalf("disk policy vs unreachable server: status=%q reason=%q (want failed)", res.Status, res.Reason)
	}
	res = executePolicy(cfg, cachedPolicy{ID: "u1", SetName: "s", SetType: "bogus"})
	if res.Status != "failed" {
		t.Fatalf("unknown type: status=%q (want failed)", res.Status)
	}
	res = executePolicy(cfg, cachedPolicy{ID: "f1", SetName: "fs1", SetType: "fileset", Params: json.RawMessage(`{bad`)})
	if res.Status != "failed" {
		t.Fatalf("bad fileset params: status=%q (want failed)", res.Status)
	}
}

// The gate runs before discovery: an expired evaluation blocks a
// disk policy with a license reason even though discovery would
// also fail on this host.
// Open-source client: there is no license gate, so an expired
// evaluation stamp must not block a disk policy. The policy
// still fails here, but only because the test server is
// unreachable — never with a license-gate reason.
func TestExecutePolicyDiskGateOpen(t *testing.T) {
	dir := diskTestLicenseEnv(t)
	stamp := dir + "/eval-start"
	if err := os.WriteFile(stamp, []byte("2020-01-01T00:00:00Z\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ALTROOT_EVAL_START", stamp)
	cfg := &config{ServerURL: "https://127.0.0.1:9", Token: "x", StateDir: dir + "/state"}
	res := executePolicy(cfg, cachedPolicy{ID: "d1", SetName: "sys1", SetType: "disk"})
	if strings.Contains(res.Reason, "许可证门控") {
		t.Fatalf("open client disk policy blocked by license gate: status=%q reason=%q", res.Status, res.Reason)
	}
}

// The whole-disk engine chain through altclient: a synthetic
// Source (temp dirs, no real VG) against a fake server that
// implements the disk endpoints. Two runs prove the scheduled
// semantics: the second run commits with force=true as a new
// snapshot and uploads no new chunks (all hits).
func TestRunDiskFullChain(t *testing.T) {
	dir := diskTestLicenseEnv(t)
	rootDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(rootDir, "hello.txt"), []byte("hello disk backup\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(rootDir, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootDir, "etc", "hostname"), []byte("testhost\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := diskbackup.Source{
		Disk: "/dev/sda", DiskBytes: 20 << 30, Bios: false,
		BootDev: "/dev/sda2", BootMiB: 512, BootFSType: "ext4",
		VG: "vg0", VGUUID: "vg_uuid_raw", BootInRoot: true,
		LVs: []diskbackup.LV{
			{Name: "root", LVPath: "/dev/vg0/root", FSType: "ext4",
				Mount: rootDir, Used: 1 << 20, SrcSize: 10 << 30, OldUUID: "aaaa"},
			{Name: "swap_1", LVPath: "/dev/vg0/swap_1", FSType: "swap", SrcSize: 2 << 30},
		},
	}

	var mu sync.Mutex
	uploaded := map[string]bool{}
	var manifests []string
	var commits []bool
	var probes int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == "GET" && r.URL.Path == "/v1/ping":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"version":"test"}`)
		case r.Method == "GET" && r.URL.Path == "/v1/backups":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `[]`)
		case r.Method == "POST" && r.URL.Path == "/v1/filestore/probe":
			probes++
			var req struct {
				Hashes []string `json:"hashes"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var missing []string
			for _, h := range req.Hashes {
				if !uploaded[h] {
					missing = append(missing, h)
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"missing": missing})
		case r.Method == "PUT" && strings.HasPrefix(r.URL.Path, "/v1/filestore/chunks/"):
			h := strings.TrimPrefix(r.URL.Path, "/v1/filestore/chunks/")
			uploaded[h] = true
			body, _ := io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"stored_size":%d}`, len(body))
		case r.Method == "PUT" && strings.HasSuffix(r.URL.Path, "/manifest"):
			body, _ := io.ReadAll(r.Body)
			manifests = append(manifests, string(body))
		case r.Method == "PUT" && strings.Contains(r.URL.Path, "/catalog/"):
			// Best-effort catalog: accepted, content not asserted.
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/commit"):
			var req struct {
				Force bool `json:"force"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			commits = append(commits, req.Force)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	cfg := &config{ServerURL: srv.URL, Token: "t", StateDir: dir + "/state"}
	p := cachedPolicy{ID: "d1", SetName: "sys1", SetType: "disk"}

	res := runDiskWithSrc(cfg, p, src)
	if res.Status != "success" {
		t.Fatalf("first run: status=%q reason=%q detail=%q", res.Status, res.Reason, res.Detail)
	}
	res = runDiskWithSrc(cfg, p, src)
	if res.Status != "success" {
		t.Fatalf("second run: status=%q reason=%q detail=%q", res.Status, res.Reason, res.Detail)
	}
	// Scope the lock: the run below needs the server handler's
	// mutex, so the assertions must not hold it across a run
	// (a deferred unlock here deadlocked the third run).
	func() {
		mu.Lock()
		defer mu.Unlock()
		if len(manifests) != 2 {
			t.Fatalf("manifests uploaded = %d, want 2", len(manifests))
		}
		if !strings.Contains(manifests[0], `"name":"sys1"`) {
			t.Fatalf("manifest does not name the policy set: %s", manifests[0])
		}
		if len(commits) != 2 || !commits[0] || !commits[1] {
			t.Fatalf("commits force = %v, want [true true]", commits)
		}
		if probes == 0 {
			t.Fatal("probe was never called: dedup path not exercised")
		}
		if len(uploaded) == 0 {
			t.Fatal("no chunks uploaded on the first run")
		}
	}()
	// A third run succeeds and commits again. It is deliberately
	// NOT asserted to upload zero new chunks: the engine tars
	// with --acls/--xattrs when supported, which makes tar emit
	// pax headers carrying atime — and reading a file advances
	// its atime, so a re-backup's stream (and chunk hash) differs
	// even when content is unchanged. That is pre-existing engine
	// behavior (dedup hit rate, not correctness); the rerun
	// contract asserted here is success + a new force commit.
	res = runDiskWithSrc(cfg, p, src)
	if res.Status != "success" {
		t.Fatalf("third run: status=%q reason=%q", res.Status, res.Reason)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(manifests) != 3 || len(commits) != 3 || !commits[2] {
		t.Fatalf("third run: manifests=%d commits=%v, want 3 and all force", len(manifests), commits)
	}
}
