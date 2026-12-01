package grub

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

const sampleCfg = `menuentry 'Debian GNU/Linux' --class debian {
	linux /vmlinuz root=UUID=xxx ro quiet
}
submenu 'Advanced options for Debian GNU/Linux' {
	menuentry 'Debian GNU/Linux, with Linux 6.12.111+deb13-amd64' {
		linux /vmlinuz-6.12.111 root=UUID=xxx ro quiet
	}
	menuentry 'Debian GNU/Linux, with Linux 6.12.111+deb13-amd64 (recovery mode)' {
		linux /vmlinuz-6.12.111 root=UUID=xxx ro single
	}
}
### ALTROOT BEGIN ###
menuentry 'Debian GNU/Linux (altroot)' --class debian {
	linux /vmlinuz root=UUID=yyy ro quiet
}
### ALTROOT END ###
`

func TestTitles(t *testing.T) {
	p := filepath.Join(t.TempDir(), "grub.cfg")
	if err := os.WriteFile(p, []byte(sampleCfg), 0644); err != nil {
		t.Fatal(err)
	}
	ts := Titles(p)
	for i, x := range ts {
		fmt.Printf("%d: %s\n", i, x)
	}
	if len(ts) != 4 {
		t.Fatalf("want 4, got %d", len(ts))
	}
	if got, _ := Resolve("2", ts); got != "Advanced options for Debian GNU/Linux>Debian GNU/Linux, with Linux 6.12.111+deb13-amd64 (recovery mode)" {
		t.Fatalf("index resolve failed: %q", got)
	}
	if got, _ := Resolve("altroot", ts); got != "Debian GNU/Linux (altroot)" {
		t.Fatalf("substring resolve failed: %q", got)
	}
	if _, err := Resolve("Debian", ts); err == nil {
		t.Fatal("ambiguous should fail")
	}
}

func TestBootTitlesBLS(t *testing.T) {
	root := t.TempDir()
	cfgDir := filepath.Join(root, "boot", "grub2")
	entDir := filepath.Join(root, "boot", "loader", "entries")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(entDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(cfgDir, "grub.cfg")
	if err := os.WriteFile(cfg, []byte("menuentry 'My Clone (altroot)' {\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	bls := "title Rocky Linux (4.18.0-553.el8.x86_64) 8.10 (Green Obsidian)\nlinux /vmlinuz-4.18.0-553.el8.x86_64\n"
	if err := os.WriteFile(filepath.Join(entDir, "abc-4.18.0-553.conf"), []byte(bls), 0o644); err != nil {
		t.Fatal(err)
	}
	got := BootTitles(cfg)
	if len(got) != 2 || got[0] != "My Clone (altroot)" || got[1] != "Rocky Linux (4.18.0-553.el8.x86_64) 8.10 (Green Obsidian)" {
		t.Fatalf("got %v", got)
	}
	// Without loader/entries, BootTitles equals Titles.
	if got2 := BootTitles(filepath.Join(root, "nonexistent", "grub.cfg")); len(got2) != 0 {
		t.Fatalf("missing cfg: got %v", got2)
	}
}

func TestResolveEntryBLS(t *testing.T) {
	entries := []Entry{
		{Title: "Rocky Linux 9.8 (Blue Onyx) (altroot)", Value: "Rocky Linux 9.8 (Blue Onyx) (altroot)"},
		{Title: "Rocky Linux (5.14.0-687.el9.x86_64) 9.8 (Blue Onyx)", Value: "babf6f4b-5.14.0-687.el9.x86_64"},
	}
	// By exact ID (what grubenv stores on EL9, hence what
	// deactivate passes back).
	e, err := ResolveEntry("babf6f4b-5.14.0-687.el9.x86_64", entries)
	if err != nil || e.Value != "babf6f4b-5.14.0-687.el9.x86_64" {
		t.Fatalf("by ID: %v %+v", err, e)
	}
	// By title, the value handed to set-default is still the ID.
	e2, err := ResolveEntry("Rocky Linux (5.14.0-687.el9.x86_64) 9.8 (Blue Onyx)", entries)
	if err != nil || e2.Value != e.Value {
		t.Fatalf("by title: %v %+v", err, e2)
	}
	// By index.
	e3, err := ResolveEntry("0", entries)
	if err != nil || e3.Title != entries[0].Title {
		t.Fatalf("by index: %v %+v", err, e3)
	}
}

// Kylin V10 BIOS grub.cfg shape: password protection configured
// (superusers + pbkdf2), source entries unrestricted, the
// previous altroot block present.
const kylinGrubCfg = `set superusers="root"
password_pbkdf2 root grub.pbkdf2.sha512.10000.0123456789abcdef
export superusers
### BEGIN /etc/grub.d/10_linux ###
menuentry 'Kylin V10 SP3, with Linux 4.19.90' --class kylin --class gnu-linux --class gnu --class os --unrestricted {
	linux /vmlinuz-4.19.90 root=UUID=xxx ro quiet
}
menuentry 'Kylin V10 SP3, with Linux 4.19.90 (recovery mode)' --class kylin --class gnu-linux --class gnu --class os --unrestricted {
	linux /vmlinuz-4.19.90 root=UUID=xxx ro single
}
### END /etc/grub.d/10_linux ###
### ALTROOT BEGIN ###
menuentry 'Kylin V10 SP3 (altroot)' --class kylin --class gnu-linux --class gnu --class os {
	linux /vmlinuz-4.19.90 root=UUID=yyy ro quiet
}
### ALTROOT END ###
submenu 'Advanced options for Kylin V10 SP3' {
	menuentry 'Kylin V10 SP3, with Linux 4.19.90 (old)' --class kylin --unrestricted {
		linux /vmlinuz-4.19.90-old root=UUID=xxx ro quiet
	}
}
`

func TestParseMenuEntries(t *testing.T) {
	ents := ParseMenuEntries(kylinGrubCfg)
	if len(ents) != 4 {
		t.Fatalf("want 4 entries, got %d: %+v", len(ents), ents)
	}
	if !ents[0].Unrestricted || ents[0].Title != "Kylin V10 SP3, with Linux 4.19.90" {
		t.Errorf("first entry: %+v", ents[0])
	}
	if ents[2].Title != "Kylin V10 SP3 (altroot)" || ents[2].Unrestricted {
		t.Errorf("altroot entry: %+v", ents[2])
	}
	if ents[3].Title != "Advanced options for Kylin V10 SP3>Kylin V10 SP3, with Linux 4.19.90 (old)" || !ents[3].Unrestricted {
		t.Errorf("submenu child: %+v", ents[3])
	}

	usersCfg := "menuentry 'Restricted' --users root --class os {\n\tlinux /vmlinuz root=UUID=xxx ro\n}\nmenuentry 'Plain' --class os {\n\tlinux /vmlinuz root=UUID=xxx ro\n}\n"
	uents := ParseMenuEntries(usersCfg)
	if len(uents) != 2 {
		t.Fatalf("want 2 entries, got %+v", uents)
	}
	if uents[0].Users != "root" || uents[0].Unrestricted {
		t.Errorf("users entry: %+v", uents[0])
	}
	if uents[1].Users != "" || uents[1].Unrestricted {
		t.Errorf("plain entry: %+v", uents[1])
	}
}

func TestPasswordProtected(t *testing.T) {
	cases := []struct {
		name string
		cfg  string
		want bool
	}{
		{"superusers+pbkdf2", kylinGrubCfg, true},
		{"export only", "export superusers\n", true},
		{"plain password", "password root secret\n", true},
		{"commented out", "# set superusers=\"root\"\n# password_pbkdf2 root abc\n", false},
		{"clean", "menuentry 'Debian' --class debian {\n\tlinux /vmlinuz root=UUID=xxx ro\n}\n", false},
	}
	for _, c := range cases {
		if got := PasswordProtected(c.cfg); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// UOS Server 20 UEFI ESP full-config layout, from the
// vm-uos-uefi verification: the 10_linux source entries are
// Tab-indented top-level entries, not submenu children; the
// os-prober submenu children carry the bare source title as a
// substring. Before the indentation fix, Titles() saw neither
// source entry, so deactivate's PREV_DEFAULT bare title fell
// into substring ambiguity (exactly the two os-prober
// children) and failed with "matched 2".
const uosIndentedCfg = "### BEGIN /etc/grub.d/10_linux ###\n" +
	"\tmenuentry 'UOS Server 20 (4.19.90-2403.3.0.0270.84.uel20.x86_64)' --class uos --class gnu-linux --class gnu --class os --unrestricted {\n" +
	"\t\tlinux /vmlinuz-4.19.90 root=UUID=xxx ro quiet\n" +
	"\t}\n" +
	"\tmenuentry 'UOS Server 20 (4.19.90-2403.3.0.0270.84.uel20.x86_64) (recovery mode)' --class uos --class gnu-linux --class gnu --class os {\n" +
	"\t\tlinux /vmlinuz-4.19.90 root=UUID=xxx ro single\n" +
	"\t}\n" +
	"### END /etc/grub.d/10_linux ###\n" +
	"submenu 'Advanced options for UOS Server 20' {\n" +
	"\tmenuentry 'UOS Server 20 (4.19.90-2403.3.0.0270.84.uel20.x86_64) (old)' --class uos {\n" +
	"\t\tlinux /vmlinuz-old root=UUID=xxx ro quiet\n" +
	"\t}\n" +
	"}\n" +
	"### BEGIN /etc/grub.d/30_os-prober ###\n" +
	"submenu 'OS Prober' {\n" +
	"\tmenuentry 'UOS Server 20 (4.19.90-2403.3.0.0270.84.uel20.x86_64) (on /dev/mapper/uos--uefi--vg--1101-root)' --class uos {\n" +
	"\t\tlinux /vmlinuz-4.19.90 root=UUID=yyy ro quiet\n" +
	"\t}\n" +
	"\tmenuentry 'UOS Server 20 (4.19.90-2403.3.0.0270.84.uel20.x86_64) (recovery mode) (on /dev/mapper/uos--uefi--vg--1101-root)' --class uos {\n" +
	"\t\tlinux /vmlinuz-4.19.90 root=UUID=yyy ro single\n" +
	"\t}\n" +
	"}\n" +
	"### END /etc/grub.d/30_os-prober ###\n" +
	"### ALTROOT BEGIN ###\n" +
	"menuentry 'UOS Server 20 (altroot)' --class uos --class gnu-linux --class gnu --class os {\n" +
	"\tlinux /vmlinuz root=UUID=zzz ro quiet\n" +
	"}\n" +
	"### ALTROOT END ###\n"

func TestTitlesIndentedTopLevel(t *testing.T) {
	p := filepath.Join(t.TempDir(), "grub.cfg")
	if err := os.WriteFile(p, []byte(uosIndentedCfg), 0644); err != nil {
		t.Fatal(err)
	}
	ts := Titles(p)
	want := []string{
		"UOS Server 20 (4.19.90-2403.3.0.0270.84.uel20.x86_64)",
		"UOS Server 20 (4.19.90-2403.3.0.0270.84.uel20.x86_64) (recovery mode)",
		"Advanced options for UOS Server 20>UOS Server 20 (4.19.90-2403.3.0.0270.84.uel20.x86_64) (old)",
		"OS Prober>UOS Server 20 (4.19.90-2403.3.0.0270.84.uel20.x86_64) (on /dev/mapper/uos--uefi--vg--1101-root)",
		"OS Prober>UOS Server 20 (4.19.90-2403.3.0.0270.84.uel20.x86_64) (recovery mode) (on /dev/mapper/uos--uefi--vg--1101-root)",
		"UOS Server 20 (altroot)",
	}
	if len(ts) != len(want) {
		t.Fatalf("want %d titles, got %d: %v", len(want), len(ts), ts)
	}
	for i, w := range want {
		if ts[i] != w {
			t.Errorf("title %d: got %q, want %q", i, ts[i], w)
		}
	}
	// Exact hit beats substring ambiguity: the PREV_DEFAULT
	// bare title resolves to the indented top-level source
	// entry even though two os-prober children contain it as
	// a substring.
	if got, err := Resolve(want[0], ts); err != nil || got != want[0] {
		t.Errorf("exact resolve: got %q, err %v", got, err)
	}
	// True ambiguity still rejects: the os-prober suffix
	// matches two children and no exact title.
	if _, err := Resolve("(on /dev/mapper/uos--uefi--vg--1101-root)", ts); err == nil {
		t.Fatal("substring ambiguity should fail")
	}
	// ResolveEntry on the same titles (what altboot's
	// deactivate path uses) behaves the same.
	var ents []Entry
	for _, tt := range ts {
		ents = append(ents, Entry{Title: tt, Value: tt})
	}
	e, err := ResolveEntry(want[0], ents)
	if err != nil || e.Title != want[0] {
		t.Errorf("ResolveEntry exact: got %+v, err %v", e, err)
	}
	if _, err := ResolveEntry("(on /dev/mapper/uos--uefi--vg--1101-root)", ents); err == nil {
		t.Fatal("ResolveEntry ambiguity should fail")
	}
}

func TestParseMenuEntriesIndentedTopLevel(t *testing.T) {
	ents := ParseMenuEntries(uosIndentedCfg)
	if len(ents) != 6 {
		t.Fatalf("want 6 entries, got %d: %+v", len(ents), ents)
	}
	if ents[0].Title != "UOS Server 20 (4.19.90-2403.3.0.0270.84.uel20.x86_64)" || !ents[0].Unrestricted {
		t.Errorf("indented top-level entry: %+v", ents[0])
	}
	if ents[1].Title != "UOS Server 20 (4.19.90-2403.3.0.0270.84.uel20.x86_64) (recovery mode)" || ents[1].Unrestricted {
		t.Errorf("indented recovery entry: %+v", ents[1])
	}
	if ents[2].Title != "Advanced options for UOS Server 20>UOS Server 20 (4.19.90-2403.3.0.0270.84.uel20.x86_64) (old)" {
		t.Errorf("submenu child: %+v", ents[2])
	}
	if ents[3].Title != "OS Prober>UOS Server 20 (4.19.90-2403.3.0.0270.84.uel20.x86_64) (on /dev/mapper/uos--uefi--vg--1101-root)" {
		t.Errorf("os-prober child: %+v", ents[3])
	}
}
