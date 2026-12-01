package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dengweiquan/altroot/internal/backup"
	"github.com/dengweiquan/altroot/internal/diskbackup"
)

// stageOne writes one fake payload and a manifest for it into the
// store's staging area, ready for commit.
func stageOne(t *testing.T, s *localStore, name string, data []byte) *backup.Manifest {
	t.Helper()
	size, sha, err := s.putPayload(name, "lv-root.tar.gz", bytes.NewReader(data))
	if err != nil {
		t.Fatalf("putPayload: %v", err)
	}
	m := &backup.Manifest{
		Format: backup.FormatVersion, Name: name, Hostname: "testhost",
		CreatedAt: "2026-10-22T00:00:00Z", BootMode: "uefi",
		SourceVG: "vg0",
		LVs:      []backup.LVInfo{{Name: "root", FSType: "ext4", Mount: "/", SizeBytes: 1 << 30, UsedBytes: uint64(len(data))}},
		Files:    []backup.FileInfo{{Name: "lv-root.tar.gz", Kind: "lv", LV: "root", SHA256: sha, SizeBytes: size}},
	}
	if err := s.putManifest(m); err != nil {
		t.Fatalf("putManifest: %v", err)
	}
	return m
}

func TestLocalStoreRoundTrip(t *testing.T) {
	s, err := openLocalStore(filepath.Join(t.TempDir(), "backups"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ensureDirs(); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(s.dir); err != nil || st.Mode().Perm() != 0700 {
		t.Fatalf("backup dir mode = %v, err = %v; want 0700", st.Mode().Perm(), err)
	}
	data := testPayload(50_000)
	stageOne(t, s, "bkp1", data)
	if err := s.commit("bkp1", false); err != nil {
		t.Fatalf("commit: %v", err)
	}
	// Committed layout: <name>/manifest.json + payload/, staging gone.
	if _, err := os.Stat(filepath.Join(s.dir, "bkp1", "manifest.json")); err != nil {
		t.Fatalf("committed manifest missing: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(s.dir, "bkp1", "payload", "lv-root.tar.gz"))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("committed payload mismatch: err=%v equal=%v", err, bytes.Equal(got, data))
	}
	if _, err := os.Stat(s.stagingDir("bkp1")); !os.IsNotExist(err) {
		t.Fatalf("staging dir survived commit: %v", err)
	}
	// List + getManifest.
	list, err := s.list()
	if err != nil || len(list) != 1 || list[0].Name != "bkp1" || list[0].Hostname != "testhost" ||
		list[0].TotalSize != int64(len(data)) {
		t.Fatalf("list = %+v, err = %v", list, err)
	}
	m, err := s.getManifest("bkp1")
	if err != nil || m.Name != "bkp1" || m.SourceVG != "vg0" {
		t.Fatalf("getManifest = %+v, err = %v", m, err)
	}
	// extract verifies and unpacks nothing extra: a plain=false
	// extract of a non-gzip payload must fail, but only after the
	// hash check passes (a hash failure reports differently).
	bad := backup.FileInfo{Name: "lv-root.tar.gz", SHA256: m.Files[0].SHA256, SizeBytes: 123}
	if err := s.extract("bkp1", bad, t.TempDir(), false); err == nil {
		t.Fatal("extract accepted a size-mismatched payload")
	}
	// Remove, then removing again must fail.
	if err := s.remove("bkp1"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.dir, "bkp1")); !os.IsNotExist(err) {
		t.Fatalf("backup dir survived remove: %v", err)
	}
	if err := s.remove("bkp1"); err == nil {
		t.Fatal("second remove of the same name accepted")
	}
	if _, err := s.getManifest("bkp1"); err == nil {
		t.Fatal("getManifest of removed backup accepted")
	}
}

// TestLocalStorePipeline drives the real backup pipeline against a
// local store: uploadTarGz streams a tar.gz of a source tree into
// the store, commit verifies and promotes it, and extract unpacks
// it back — the local twin of the server round trip.
func TestLocalStorePipeline(t *testing.T) {
	srcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcDir, "hello.txt"), []byte("hello local backup"), 0644); err != nil {
		t.Fatal(err)
	}
	s, err := openLocalStore(filepath.Join(t.TempDir(), "store"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ensureDirs(); err != nil {
		t.Fatal(err)
	}
	fi, err := uploadTarGz(s, "pipe1", "lv-root.tar.gz", srcDir, false, nil)
	if err != nil {
		t.Fatalf("uploadTarGz to local store: %v", err)
	}
	fi.Kind, fi.LV = "lv", "root"
	m := &backup.Manifest{
		Format: backup.FormatVersion, Name: "pipe1", Hostname: "h",
		CreatedAt: "2026-10-22T00:00:00Z", BootMode: "uefi", SourceVG: "vg0",
		LVs:   []backup.LVInfo{{Name: "root", FSType: "ext4", Mount: "/", SizeBytes: 1 << 30}},
		Files: []backup.FileInfo{fi},
	}
	if err := m.Validate(); err != nil {
		t.Fatalf("manifest self-check: %v", err)
	}
	if err := s.putManifest(m); err != nil {
		t.Fatal(err)
	}
	if err := s.commit("pipe1", false); err != nil {
		t.Fatalf("commit: %v", err)
	}
	dst := t.TempDir()
	if err := s.extract("pipe1", fi, dst, false); err != nil {
		t.Fatalf("extract: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dst, "hello.txt"))
	if err != nil || string(got) != "hello local backup" {
		t.Fatalf("extracted content = %q, err = %v", got, err)
	}
}

func TestLocalStoreCommitVerifies(t *testing.T) {
	s, err := openLocalStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ensureDirs(); err != nil {
		t.Fatal(err)
	}
	// Corrupted payload: commit must refuse and leave no final dir.
	stageOne(t, s, "bad1", testPayload(1000))
	p := filepath.Join(s.stagingDir("bad1"), "payload", "lv-root.tar.gz")
	raw, _ := os.ReadFile(p)
	raw[0] ^= 0xff
	if err := os.WriteFile(p, raw, 0644); err != nil {
		t.Fatal(err)
	}
	if err := s.commit("bad1", false); err == nil {
		t.Fatal("commit accepted a corrupted payload")
	}
	if _, err := os.Stat(s.finalDir("bad1")); !os.IsNotExist(err) {
		t.Fatalf("corrupt backup was committed: %v", err)
	}
	// Missing payload: likewise.
	stageOne(t, s, "bad2", testPayload(1000))
	if err := os.Remove(filepath.Join(s.stagingDir("bad2"), "payload", "lv-root.tar.gz")); err != nil {
		t.Fatal(err)
	}
	if err := s.commit("bad2", false); err == nil {
		t.Fatal("commit accepted a missing payload")
	}
}

func TestLocalStoreCommitForce(t *testing.T) {
	s, err := openLocalStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ensureDirs(); err != nil {
		t.Fatal(err)
	}
	stageOne(t, s, "bkp", testPayload(100))
	if err := s.commit("bkp", false); err != nil {
		t.Fatal(err)
	}
	stageOne(t, s, "bkp", testPayload(200))
	if err := s.commit("bkp", false); err == nil {
		t.Fatal("commit over an existing backup without force accepted")
	}
	if err := s.commit("bkp", true); err != nil {
		t.Fatalf("forced commit: %v", err)
	}
	m, err := s.getManifest("bkp")
	if err != nil || m.TotalSize() != 200 {
		t.Fatalf("after force: manifest total = %v, err = %v", m.TotalSize(), err)
	}
}

func TestLocalDirExclude(t *testing.T) {
	root := t.TempDir()
	cases := []struct {
		src, dir string
		wantPat  string
		wantRoot bool
	}{
		{"/", "/mnt/bak", "./mnt/bak", false},
		{"/", "/", "", true},
		{"/boot", "/boot", "", true},
		{"/boot", "/mnt/bak", "", false},
		{"/home", "/home/u/bak", "./u/bak", false},
		{"/boot", "/bootx/bak", "", false}, // sibling prefix trap
		{"/mnt/data", "/mnt/data2/bak", "", false},
		{root, filepath.Join(root, "sub", "bak"), "./sub/bak", false},
		{filepath.Join(root, "a"), filepath.Join(root, "ab"), "", false},
	}
	for _, c := range cases {
		pat, isRoot := localDirExclude(c.src, c.dir)
		if pat != c.wantPat || isRoot != c.wantRoot {
			t.Errorf("localDirExclude(%q, %q) = (%q, %v), want (%q, %v)",
				c.src, c.dir, pat, isRoot, c.wantPat, c.wantRoot)
		}
	}
}

func TestEstimateBackupBytes(t *testing.T) {
	items := []diskbackup.Unit{
		{Payload: "lv-root.tar.gz", Approx: 1000},
		{Payload: "boot.tar.gz", Dir: t.TempDir()}, // no approx: filesystem fallback
	}
	if got := estimateBackupBytes(items); got < 1000 {
		t.Fatalf("estimate = %d, want at least the known approx sum", got)
	}
	if got := estimateBackupBytes(nil); got != 0 {
		t.Fatalf("empty estimate = %d, want 0", got)
	}
}

func TestLocalStoreListEmptyDirs(t *testing.T) {
	// A not-yet-created directory lists as empty, not an error.
	s, err := openLocalStore(filepath.Join(t.TempDir(), "nope"))
	if err != nil {
		t.Fatal(err)
	}
	list, err := s.list()
	if err != nil || len(list) != 0 {
		t.Fatalf("list of missing dir = %v, %v", list, err)
	}
}

// stubSink is a payloadSink with a fixed mode whose putPayload
// either fails outright or reports a size/digest that cannot
// match, so uploadTarGz's two mode-sensitive error strings can be
// asserted without a server or a real store.
type stubSink struct {
	local   bool
	failErr error
	badSum  bool
}

func (s stubSink) isLocal() bool { return s.local }

func (s stubSink) putPayload(name, file string, body io.Reader) (int64, string, error) {
	n, err := io.Copy(io.Discard, body)
	if err != nil {
		return 0, "", err
	}
	if s.failErr != nil {
		return 0, "", s.failErr
	}
	// Report one byte more than was written and a zero digest:
	// both mismatch the locally computed values.
	return n + 1, strings.Repeat("0", 64), nil
}

// The shared backup path must keep the historical upload wording
// in server mode and switch to plain write/target wording in
// local mode (the v0.17.0 wart).
func TestUploadTarGzWording(t *testing.T) {
	srcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcDir, "f.txt"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	cases := []struct {
		name    string
		sink    stubSink
		want    string
		notWant string
	}{
		{"server put failure", stubSink{failErr: boom}, "上传 lv-root.tar.gz 失败", "写入"},
		{"local put failure", stubSink{local: true, failErr: boom}, "写入 lv-root.tar.gz 失败", "上传"},
		{"server mismatch", stubSink{badSum: true}, "，服务器 size=", "目标"},
		{"local mismatch", stubSink{local: true, badSum: true}, "，目标 size=", "服务器"},
	}
	for _, c := range cases {
		_, err := uploadTarGz(c.sink, "w1", "lv-root.tar.gz", srcDir, false, nil)
		if err == nil {
			t.Fatalf("%s: expected an error", c.name)
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %q does not contain %q", c.name, err, c.want)
		}
		if strings.Contains(err.Error(), c.notWant) {
			t.Errorf("%s: error %q must not contain %q", c.name, err, c.notWant)
		}
	}
}
