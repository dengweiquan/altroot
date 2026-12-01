package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The config file lookup prefers /etc/altroot/altroot.conf, falls
// back to the legacy flat /etc/altroot.conf forever, and names the
// new path when neither exists.
func TestPickConfPath(t *testing.T) {
	dir := t.TempDir()
	newP := filepath.Join(dir, "altroot", "altroot.conf")
	oldP := filepath.Join(dir, "altroot.conf")
	write := func(p string) {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("# test\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if got := pickConfPath(newP, oldP); got != newP {
		t.Errorf("neither exists: got %q, want new path %q", got, newP)
	}
	write(oldP)
	if got := pickConfPath(newP, oldP); got != oldP {
		t.Errorf("legacy only: got %q, want legacy %q", got, oldP)
	}
	write(newP)
	if got := pickConfPath(newP, oldP); got != newP {
		t.Errorf("both exist: got %q, want new path %q", got, newP)
	}
	if err := os.Remove(oldP); err != nil {
		t.Fatal(err)
	}
	if got := pickConfPath(newP, oldP); got != newP {
		t.Errorf("new only: got %q, want new path %q", got, newP)
	}
}
