package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveGrubTitle(t *testing.T) {
	if got := resolveGrubTitle("CentOS Linux 7 (Core)", "CentOS Linux"); got != "CentOS Linux 7 (Core) (altroot)" {
		t.Fatalf("centos: %q", got)
	}
	if got := resolveGrubTitle("Debian GNU/Linux 12 (bookworm)", "Debian GNU/Linux"); got != "Debian GNU/Linux 12 (bookworm) (altroot)" {
		t.Fatalf("debian: %q", got)
	}
	if got := resolveGrubTitle("", "Rocky Linux"); got != "Rocky Linux (altroot)" {
		t.Fatalf("name fallback: %q", got)
	}
	if got := resolveGrubTitle("", ""); got != legacyGrubTitle {
		t.Fatalf("empty fallback: %q", got)
	}
}

// TestLoadGrubTitle pins the invariant that Load always resolves
// GrubTitle — including when the config file is missing entirely
// (regression: an early return on ReadFile error used to skip the
// derivation and yield an empty GRUB entry title).
func TestLoadGrubTitle(t *testing.T) {
	pretty, name := localOSRelease()
	derived := resolveGrubTitle(pretty, name)
	dir := t.TempDir()
	write := func(fileName, content string) string {
		p := filepath.Join(dir, fileName)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	cases := []struct {
		name string
		path string
		want string
	}{
		{"missing file derives title", filepath.Join(dir, "no-such.conf"), derived},
		{"file without GRUB_TITLE derives title", write("no-title.conf", "CLONE_LV=\"altroot-root\"\n"), derived},
		{"explicit GRUB_TITLE wins", write("custom.conf", "GRUB_TITLE=\"自定义标题\"\n"), "自定义标题"},
		{"legacy GRUB_TITLE upgraded", write("legacy.conf", "GRUB_TITLE=\""+legacyGrubTitle+"\"\n"), derived},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Load(tc.path)
			if cfg.GrubTitle == "" {
				t.Fatalf("GrubTitle is empty, want %q", tc.want)
			}
			if cfg.GrubTitle != tc.want {
				t.Fatalf("GrubTitle = %q, want %q", cfg.GrubTitle, tc.want)
			}
		})
	}
}

// TestLoadMissingFileDefaults checks the remaining fields keep
// their built-in defaults when there is no config file at all.
func TestLoadMissingFileDefaults(t *testing.T) {
	cfg := Load(filepath.Join(t.TempDir(), "no-such.conf"))
	d := Default()
	if cfg.CloneLV != d.CloneLV || cfg.MountPoint != d.MountPoint ||
		cfg.StateFile != d.StateFile || cfg.LogFile != d.LogFile {
		t.Fatalf("defaults not preserved: %+v, want fields of %+v", cfg, d)
	}
}
