package distro

import (
	"os"
	"path/filepath"
	"testing"
)

// Tier order: distro loader wins over altroot/BOOT (the old
// clone-of-a-clone guard); with no distro loader, the altroot chain
// is the disk's real bootloader and must be returned (a BIOS→UEFI
// cross-mode clone target's ESP holds only altroot/ and BOOT/ —
// returning "" there forced callers onto a guessed path that may
// not exist); BOOT is the last tier; an empty ESP yields "".
func TestFindEfiLoaderPriority(t *testing.T) {
	mkESP := func(t *testing.T, files map[string][]string) string {
		t.Helper()
		root := t.TempDir()
		for dir, names := range files {
			d := filepath.Join(root, "EFI", dir)
			if err := os.MkdirAll(d, 0755); err != nil {
				t.Fatal(err)
			}
			for _, n := range names {
				if err := os.WriteFile(filepath.Join(d, n), []byte("x"), 0644); err != nil {
					t.Fatal(err)
				}
			}
		}
		return root
	}
	cases := []struct {
		name  string
		files map[string][]string
		want  string
	}{
		{
			"distro beats altroot and BOOT",
			map[string][]string{"altroot": {"shimx64.efi"}, "BOOT": {"BOOTX64.EFI"}, "rocky": {"shimx64.efi"}},
			`\EFI\rocky\shimx64.efi`,
		},
		{
			"distro grub beats altroot shim",
			map[string][]string{"altroot": {"shimx64.efi"}, "debian": {"grubx64.efi"}},
			`\EFI\debian\grubx64.efi`,
		},
		{
			"altroot only",
			map[string][]string{"altroot": {"grubx64.efi"}, "BOOT": {"BOOTX64.EFI"}},
			`\EFI\altroot\grubx64.efi`,
		},
		{
			"altroot shim beats altroot grub",
			map[string][]string{"altroot": {"grubx64.efi", "shimx64.efi"}},
			`\EFI\altroot\shimx64.efi`,
		},
		{
			"altroot arch-generalized name",
			map[string][]string{"altroot": {"grubaa64.efi"}},
			`\EFI\altroot\grubaa64.efi`,
		},
		{
			"BOOT only",
			map[string][]string{"BOOT": {"BOOTX64.EFI"}},
			`\EFI\BOOT\BOOTX64.EFI`,
		},
		{
			"BOOT prefers fallback name over grub",
			map[string][]string{"BOOT": {"grubx64.efi", "BOOTX64.EFI"}},
			`\EFI\BOOT\BOOTX64.EFI`,
		},
		{
			"altroot without efi files falls through",
			map[string][]string{"altroot": {"grub.cfg"}, "BOOT": {"BOOTX64.EFI"}},
			`\EFI\BOOT\BOOTX64.EFI`,
		},
		{
			"empty ESP",
			map[string][]string{},
			"",
		},
		{
			"no EFI dir at all",
			nil,
			"",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var root string
			if c.files == nil {
				root = t.TempDir()
			} else {
				root = mkESP(t, c.files)
			}
			if got := FindEfiLoader(root); got != c.want {
				t.Fatalf("FindEfiLoader = %q, want %q", got, c.want)
			}
		})
	}
}
