package diskbackup

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dengweiquan/altroot/internal/netcli"
)

// spoolDirChoice: --spool-dir beats ALTROOT_SPOOL_DIR beats no
// override (the payload cache dir).
func TestSpoolDirChoice(t *testing.T) {
	t.Setenv("ALTROOT_SPOOL_DIR", "")
	if dir, custom := spoolDirChoice(""); custom || dir != "" {
		t.Fatalf("no override: got (%q, %v), want (\"\", false)", dir, custom)
	}
	t.Setenv("ALTROOT_SPOOL_DIR", "/env/spool")
	if dir, custom := spoolDirChoice(""); !custom || dir != "/env/spool" {
		t.Fatalf("env override: got (%q, %v), want (/env/spool, true)", dir, custom)
	}
	if dir, custom := spoolDirChoice("/flag/spool"); !custom || dir != "/flag/spool" {
		t.Fatalf("flag override: got (%q, %v), want (/flag/spool, true)", dir, custom)
	}
}

// spoolDir: a custom directory (flag or env) is created
// on demand; one that cannot be created is a hard error naming
// the path, never a silent fallback.
func TestSpoolDir(t *testing.T) {
	base := t.TempDir()
	want := filepath.Join(base, "a", "spool")
	got, err := ResolveSpoolDir(want)
	if err != nil || got != want {
		t.Fatalf("flag dir: got (%q, %v), want (%q, nil)", got, err, want)
	}
	if st, err := os.Stat(want); err != nil || !st.IsDir() {
		t.Fatalf("flag dir not created: %v", err)
	}

	t.Setenv("ALTROOT_SPOOL_DIR", filepath.Join(base, "envspool"))
	got, err = ResolveSpoolDir("")
	if err != nil || got != filepath.Join(base, "envspool") {
		t.Fatalf("env dir: got (%q, %v)", got, err)
	}

	blocker := filepath.Join(base, "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = ResolveSpoolDir(filepath.Join(blocker, "sub")); err == nil ||
		!strings.Contains(err.Error(), "创建 spool 目录") ||
		!strings.Contains(err.Error(), filepath.Join(blocker, "sub")) {
		t.Fatalf("uncreatable dir: err = %v", err)
	}
}

// estimateSpoolBytes: charges match the tar record layout, and
// the estimate brackets the real stream (tar pads its final
// output block, which the margin in spoolRequirement covers).
func TestEstimateSpoolBytes(t *testing.T) {
	src := t.TempDir()
	write := func(name string, n int) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(src, name), make([]byte, n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a", 1)   // 512 data + 512 header
	write("b", 512) // 512 + 512
	write("c", 513) // 1024 + 512
	if err := os.Mkdir(filepath.Join(src, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	write("d/e", 10000) // 10240 + 512
	if err := os.Symlink("a", filepath.Join(src, "l")); err != nil {
		t.Fatal(err)
	}
	// root 512 + a 1024 + b 1024 + c 1536 + d 512 + e 10752
	// + symlink 512 + end-of-archive 1024
	const want = 16896
	est, err := estimateSpoolBytes(src)
	if err != nil {
		t.Fatal(err)
	}
	if est != want {
		t.Fatalf("estimateSpoolBytes = %d, want %d", est, want)
	}

	out, err := exec.Command("tar", "--numeric-owner", "--sparse",
		"--one-file-system", "-cf", "-", "-C", src, ".").Output()
	if err != nil {
		t.Fatalf("tar: %v", err)
	}
	if uint64(len(out)) > est+10240 || est > uint64(len(out))+2048 {
		t.Fatalf("estimate %d does not bracket real tar stream %d", est, len(out))
	}

	// A sparse file is charged in full (the safe direction):
	// tar --sparse would stream almost nothing for it.
	sparse := filepath.Join(src, "sparse")
	f, err := os.Create(sparse)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(1 << 20); err != nil {
		t.Fatal(err)
	}
	f.Close()
	est2, err := estimateSpoolBytes(src)
	if err != nil {
		t.Fatal(err)
	}
	if est2-est < 1<<20 {
		t.Fatalf("sparse file undercharged: est grew by %d, want >= %d", est2-est, 1<<20)
	}
}

func TestSpoolRequirement(t *testing.T) {
	if got := SpoolRequirement(0); got != 64<<10 {
		t.Fatalf("SpoolRequirement(0) = %d, want %d", got, 64<<10)
	}
	if got := SpoolRequirement(1000); got != 1000+50+64<<10 {
		t.Fatalf("SpoolRequirement(1000) = %d", got)
	}
}

// checkSpoolSpace: the verdict boundary and the refusal's
// three required elements (need, available, spool directory)
// plus the --spool-dir guidance.
func TestCheckSpoolSpace(t *testing.T) {
	if err := checkSpoolSpace("lv-root.tar.gz", "/sp", 100, 100); err != nil {
		t.Fatalf("need == avail must pass: %v", err)
	}
	if err := checkSpoolSpace("lv-root.tar.gz", "/sp", 99, 100); err != nil {
		t.Fatalf("need < avail must pass: %v", err)
	}
	err := checkSpoolSpace("lv-root.tar.gz", "/my/spool", 1<<30, 1<<20)
	if err == nil {
		t.Fatal("need > avail must fail")
	}
	msg := err.Error()
	for _, want := range []string{
		"lv-root.tar.gz", Human(1 << 30), "/my/spool", Human(1 << 20),
		"--spool-dir", "ALTROOT_SPOOL_DIR",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal %q missing %q", msg, want)
		}
	}
}

// The end-to-end precheck: a volume whose estimate exceeds the
// spool filesystem's free space is refused before any packing,
// with the actionable message (the vm-ubuntu2204 failure shape:
// a huge volume against a small spool filesystem — simulated
// with a sparse source file, which the estimator charges in
// full while it costs almost no real disk).
func TestUploadChunkedSpoolPrecheck(t *testing.T) {
	spoolDir := t.TempDir()
	src := t.TempDir()
	big := filepath.Join(src, "big")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	want := int64(FreeBytesOf(spoolDir)) + 256<<20
	if err := f.Truncate(want); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if st, err := os.Stat(big); err != nil || st.Size() != want {
		t.Skipf("sparse file unsupported here (size %v, err %v)", st, err)
	}
	cli := &Client{SpoolDir: spoolDir}
	_, _, _, err = cli.UploadChunked("bk", "lv-root.tar.gz", src, true, nil)
	if err == nil {
		t.Fatal("expected a spool space refusal")
	}
	for _, want := range []string{"spool 空间不足", "lv-root.tar.gz", spoolDir, "ALTROOT_SPOOL_DIR"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q missing %q", err, want)
		}
	}
}

// And the mirror image: with room to spare the precheck passes
// and the upload proceeds to the (here unreachable) server.
func TestUploadChunkedSpoolPrecheckPasses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	url := srv.URL
	srv.Close() // unreachable on purpose: probe must be what fails
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "small"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	cli := &Client{NC: &netcli.Client{Base: url, Token: "t", HC: srv.Client()}, SpoolDir: t.TempDir()}
	_, _, _, err := cli.UploadChunked("bk", "lv-root.tar.gz", src, true, nil)
	if err == nil || !strings.Contains(err.Error(), "向服务器查询缺失块失败") {
		t.Fatalf("expected the probe failure past the precheck, got %v", err)
	}
}

// cacheExclude: the payload cache dir must be excluded from an
// archive exactly when it sits inside the archived tree (the
// chunked backup spools its own output there).
func TestCacheExclude(t *testing.T) {
	cases := []struct{ src, cache, want string }{
		{"/", "/var/tmp/altroot-restore", "./var/tmp/altroot-restore"},
		{"/home", "/var/tmp/altroot-restore", ""},
		{"/var", "/var/tmp/altroot-restore", "./tmp/altroot-restore"},
		{"/var/tmp/altroot-restore", "/var/tmp/altroot-restore", ""},
		{"/var/tmp/esp-mnt", "/var/tmp/altroot-restore", ""},
	}
	for _, tc := range cases {
		if got := cacheExclude(tc.src, tc.cache); got != tc.want {
			t.Errorf("cacheExclude(%q, %q) = %q, want %q", tc.src, tc.cache, got, tc.want)
		}
	}
}
