package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dengweiquan/altroot/internal/backup"
	"github.com/dengweiquan/altroot/internal/diskbackup"
)

func testPayload(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*31 + 7)
	}
	return b
}

// flakyRangeServer serves data, dropping the connection mid-body on
// the first `drops` requests, then honors Range requests properly.
func flakyRangeServer(t *testing.T, data []byte, drops int, sawRange *atomic.Value) *httptest.Server {
	t.Helper()
	var count atomic.Int64
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := count.Add(1)
		start := 0
		if rg := r.Header.Get("Range"); rg != "" {
			sawRange.Store(rg)
			fmt.Sscanf(rg, "bytes=%d-", &start)
		}
		rest := data[start:]
		if n <= int64(drops) {
			// Promise the whole remainder, send a third, then hang up.
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Error("server does not support hijacking")
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(rest)))
			w.WriteHeader(http.StatusPartialContent)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			conn, buf, _ := hj.Hijack()
			buf.Write(rest[:len(rest)/3])
			buf.Flush()
			conn.Close()
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(rest)))
		if start > 0 {
			w.WriteHeader(http.StatusPartialContent)
		}
		w.Write(rest)
	}))
}

func TestDownloadFileResumes(t *testing.T) {
	data := testPayload(300_000)
	sum := sha256.Sum256(data)
	var sawRange atomic.Value
	srv := flakyRangeServer(t, data, 2, &sawRange)
	defer srv.Close()
	cli := &srvClient{base: srv.URL, token: "t", hc: srv.Client()}
	fi := backup.FileInfo{Name: "lv-root.tar.gz", SizeBytes: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
	dest := filepath.Join(t.TempDir(), "p.part")
	if err := cli.downloadFile("bkp", fi, dest); err != nil {
		t.Fatalf("downloadFile: %v", err)
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("content mismatch: got %d bytes, want %d", len(got), len(data))
	}
	rg, _ := sawRange.Load().(string)
	if !strings.HasPrefix(rg, "bytes=") || rg == "bytes=0-" {
		t.Fatalf("expected a resume Range request, got %q", rg)
	}
}

func TestDownloadFileRejectsCorrupt(t *testing.T) {
	data := testPayload(10_000)
	// Claim the hash of data but serve different bytes of equal size.
	sum := sha256.Sum256(data)
	bad := testPayload(10_000)
	bad[0] ^= 0xff
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(bad)))
		w.Write(bad)
	}))
	defer srv.Close()
	cli := &srvClient{base: srv.URL, token: "t", hc: srv.Client()}
	fi := backup.FileInfo{Name: "x.tar.gz", SizeBytes: int64(len(bad)), SHA256: hex.EncodeToString(sum[:])}
	dest := filepath.Join(t.TempDir(), "p.part")
	if err := cli.downloadFile("bkp", fi, dest); err == nil {
		t.Fatal("expected a checksum error")
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("corrupt partial must be deleted, stat err = %v", err)
	}
}

// checkRestoreSpoolSpace: same verdict boundary as the backup
// check, but with restore wording (恢复卷, not 备份卷).
func TestCheckRestoreSpoolSpace(t *testing.T) {
	if err := checkRestoreSpoolSpace("lv-root.tar.gz", "/sp", 100, 100); err != nil {
		t.Fatalf("need == avail must pass: %v", err)
	}
	if err := checkRestoreSpoolSpace("lv-root.tar.gz", "/sp", 99, 100); err != nil {
		t.Fatalf("need < avail must pass: %v", err)
	}
	err := checkRestoreSpoolSpace("lv-root.tar.gz", "/my/spool", 1<<30, 1<<20)
	if err == nil {
		t.Fatal("need > avail must fail")
	}
	msg := err.Error()
	for _, want := range []string{
		"恢复卷", "lv-root.tar.gz", diskbackup.Human(1 << 30), "/my/spool", diskbackup.Human(1 << 20),
		"请用 -o 或环境变量 ALTROOT_SPOOL_DIR",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal %q missing %q", msg, want)
		}
	}
	if strings.Contains(msg, "备份卷") {
		t.Errorf("restore refusal must not use backup wording: %q", msg)
	}
}

// reassemblySpool: the restore-side seam — it resolves the
// spool directory with the same flag > env > default priority
// as backup, and refuses a stream the spool cannot hold before
// any chunk is fetched (extractChunked CreateTemps exactly the
// directory returned here).
func TestReassemblySpool(t *testing.T) {
	base := t.TempDir()
	flagDir := filepath.Join(base, "flagspool")
	envDir := filepath.Join(base, "envspool")

	// Flag beats env.
	t.Setenv("ALTROOT_SPOOL_DIR", envDir)
	cli := &srvClient{spoolDir: flagDir}
	got, err := cli.reassemblySpool(backup.FileInfo{Name: "lv-root.tar.gz", SizeBytes: 1024})
	if err != nil || got != flagDir {
		t.Fatalf("flag beats env: got (%q, %v), want (%q, nil)", got, err, flagDir)
	}

	// Env beats the default.
	cli = &srvClient{}
	got, err = cli.reassemblySpool(backup.FileInfo{Name: "lv-root.tar.gz", SizeBytes: 1024})
	if err != nil || got != envDir {
		t.Fatalf("env beats default: got (%q, %v), want (%q, nil)", got, err, envDir)
	}

	// A stream no spool filesystem can hold is refused up
	// front, naming the payload, the directory and the remedy.
	cli = &srvClient{spoolDir: flagDir}
	_, err = cli.reassemblySpool(backup.FileInfo{Name: "lv-root.tar.gz", SizeBytes: 1 << 60})
	if err == nil {
		t.Fatal("unholdable stream must fail")
	}
	msg := err.Error()
	for _, want := range []string{
		"恢复卷", "lv-root.tar.gz", flagDir, "请用 -o 或环境变量 ALTROOT_SPOOL_DIR",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("refusal %q missing %q", msg, want)
		}
	}
}

func TestParseNetFlagsSpoolDir(t *testing.T) {
	o, err := Parse([]string{"-b", "-s", "http://127.0.0.1:1", "-t", "t", "-o", "/x/y", "-n", "set1"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if f := netFlagsOf(o); f.spoolDir != "/x/y" || f.name != "set1" || f.server != "http://127.0.0.1:1" {
		t.Fatalf("netFlags = %+v", f)
	}
	o, err = Parse([]string{"-b", "-s", "http://127.0.0.1:1", "-t", "t", "-n", "set1"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if f := netFlagsOf(o); f.spoolDir != "" {
		t.Fatalf("spoolDir = %q, want empty", f.spoolDir)
	}
}
