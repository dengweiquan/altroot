// Package distro abstracts distribution differences across the
// common Linux families: Debian/Ubuntu, RHEL family (RHEL, CentOS,
// Rocky, AlmaLinux, Oracle Linux, Fedora), SUSE and Arch.
//
// Strategy: detect the family from /etc/os-release for messaging and
// defaults, but always prefer runtime probing (binary/path existence)
// so derivatives and custom setups keep working.
package distro

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/dengweiquan/altroot/internal/run"
)

// Family is a distribution family.
type Family string

const (
	Debian  Family = "debian" // Debian, Ubuntu, Mint, ...
	RHEL    Family = "rhel"   // RHEL, CentOS, Rocky, AlmaLinux, Oracle Linux, Fedora
	SUSE    Family = "suse"   // openSUSE, SLES
	Arch    Family = "arch"   // Arch Linux
	Unknown Family = "unknown"
)

// Info describes the running distribution.
type Info struct {
	ID     string
	Family Family
}

// DetectFrom parses os-release content (testable).
func DetectFrom(data string) Info {
	var id, like string
	for _, line := range strings.Split(data, "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			v = strings.Trim(strings.TrimSpace(v), `"`)
			switch strings.TrimSpace(k) {
			case "ID":
				id = strings.ToLower(v)
			case "ID_LIKE":
				like = strings.ToLower(v)
			}
		}
	}
	has := func(set string, names ...string) bool {
		for _, n := range names {
			if strings.Contains(set, n) {
				return true
			}
		}
		return false
	}
	switch {
	case has(id, "debian", "ubuntu", "linuxmint", "pop", "raspbian") || has(like, "debian", "ubuntu"):
		return Info{ID: id, Family: Debian}
	case has(id, "rhel", "centos", "rocky", "almalinux", "ol", "fedora", "oracle") || has(like, "rhel", "fedora", "centos"):
		return Info{ID: id, Family: RHEL}
	case has(id, "opensuse", "sles", "suse") || has(like, "suse", "opensuse"):
		return Info{ID: id, Family: SUSE}
	case has(id, "arch") || has(like, "arch"):
		return Info{ID: id, Family: Arch}
	}
	return Info{ID: id, Family: Unknown}
}

// Detect reads /etc/os-release.
func Detect() Info {
	data, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return Info{Family: Unknown}
	}
	return DetectFrom(string(data))
}

// GrubCfgPath returns the grub.cfg the firmware's GRUB actually
// loads, in priority order:
//
//  1. An existing /boot/grub/grub.cfg or /boot/grub2/grub.cfg —
//     the standard layouts; probing order is unchanged, so every
//     system that has one behaves exactly as before.
//  2. A full-config ESP grub.cfg (EFI/<distro>/grub.cfg under
//     /boot/efi or /efi) — the layout where /boot holds no
//     grub.cfg at all (UOS UEFI: /boot/grub/ does not exist,
//     /boot/grub2/ holds only grubenv/themes/modules) and the
//     ESP file is the only generated config. Returning the
//     family fallback here made grub2-mkconfig write at a path
//     whose directory does not exist (D-5: /boot/grub/grub.cfg
//     .new: No such file or directory) and left every menu-title
//     read matching zero entries.
//  3. The family fallback — only reached when no generated
//     config exists anywhere (mkconfig will create it).
//
// A stub ESP grub.cfg never wins step 2: it only jumps
// (configfile) to /boot's config, so on stub systems step 1
// already decided.
func GrubCfgPath() string {
	bootGrub, bootGrub2 := false, false
	if _, err := os.Stat("/boot/grub/grub.cfg"); err == nil {
		bootGrub = true
	}
	if _, err := os.Stat("/boot/grub2/grub.cfg"); err == nil {
		bootGrub2 = true
	}
	espFull := ""
	if p, ok := FullEspGrubCfg(); ok {
		espFull = p
	}
	return resolveGrubCfgPath(bootGrub, bootGrub2, espFull, Detect().Family)
}

// resolveGrubCfgPath is GrubCfgPath's pure core: first existing
// /boot candidate wins; else the full-config ESP copy; else the
// family fallback. Unit-tested (see distro_test.go).
func resolveGrubCfgPath(bootGrub, bootGrub2 bool, espFull string, family Family) string {
	switch {
	case bootGrub:
		return "/boot/grub/grub.cfg"
	case bootGrub2:
		return "/boot/grub2/grub.cfg"
	case espFull != "":
		return espFull
	case family == RHEL || family == SUSE:
		return "/boot/grub2/grub.cfg"
	}
	return "/boot/grub/grub.cfg"
}

// GrubEnvPath returns the grubenv path next to grub.cfg. On
// full-config ESP layouts this is the ESP's own grubenv (e.g.
// /boot/efi/EFI/uos/grubenv) — the file the firmware's GRUB
// reads — not a guessed /boot path that may not exist.
func GrubEnvPath() string {
	return filepath.Join(filepath.Dir(GrubCfgPath()), "grubenv")
}

// GrubRegenCmd returns the command that regenerates the grub.cfg
// GrubCfgPath resolves to: update-grub when it exists and the
// target is a /boot config, otherwise the distro's mkconfig with
// an explicit -o. An ESP target never goes through update-grub:
// update-grub writes its compiled-in /boot default and would
// leave the file the firmware loads untouched (or fail where
// /boot/grub/ does not exist at all).
func GrubRegenCmd() (string, []string, error) {
	cfg := GrubCfgPath()
	if IsEspGrubCfg(cfg) {
		if _, err := exec.LookPath("grub2-mkconfig"); err == nil {
			return "grub2-mkconfig", []string{"-o", cfg}, nil
		}
		if _, err := exec.LookPath("grub-mkconfig"); err == nil {
			return "grub-mkconfig", []string{"-o", cfg}, nil
		}
		return "", nil, errNoGrubTool
	}
	if _, err := exec.LookPath("update-grub"); err == nil {
		return "update-grub", nil, nil
	}
	if _, err := exec.LookPath("grub2-mkconfig"); err == nil {
		return "grub2-mkconfig", []string{"-o", cfg}, nil
	}
	if _, err := exec.LookPath("grub-mkconfig"); err == nil {
		return "grub-mkconfig", []string{"-o", cfg}, nil
	}
	return "", nil, errNoGrubTool
}

// UpdateGrub regenerates grub.cfg using the distro's tool.
func UpdateGrub() error {
	name, args, err := GrubRegenCmd()
	if err != nil {
		return err
	}
	return run.Live(name, args...)
}

// ---------- ESP grub.cfg layouts ----------
//
// Most UEFI distros put a STUB on the ESP: EFI/<distro>/grub.cfg
// only searches for the /boot filesystem and jumps (configfile)
// to the real grub.cfg under /boot. RHEL 8 (and its rebuilds,
// incl. Oracle Linux 8) and UOS instead keep the FULL
// mkconfig-generated grub.cfg on the ESP — that file is what
// the firmware's GRUB actually loads, and /boot's grub.cfg is
// never read at boot (on UOS it does not even exist). These
// helpers live here, not in cmd/altroot, because both the
// snapshot tool and altboot resolve the boot config through
// GrubCfgPath: the classification must be one implementation,
// not two copies that can drift.

// EspGrubKind is the classification of one ESP grub.cfg.
type EspGrubKind int

const (
	EspGrubStub EspGrubKind = iota
	EspGrubFull
	EspGrubUnknown
)

// ClassifyEspGrubCfg decides whether an ESP grub.cfg is a stub or
// a full generated config, from its content alone. A full config
// carries mkconfig's fingerprints: the /etc/grub.d section
// markers, literal menuentry blocks, or the BLS loader (blscfg —
// how EL8's generated config pulls in its entries). A stub is
// just the search + configfile jump. Full wins ties: a generated
// config may embed a stray "configfile" line (40_custom can hold
// anything), never the other way round.
func ClassifyEspGrubCfg(content string) EspGrubKind {
	switch {
	case strings.Contains(content, "### BEGIN /etc/grub.d/"),
		strings.Contains(content, "menuentry"),
		strings.Contains(content, "blscfg"):
		return EspGrubFull
	case strings.Contains(content, "configfile"):
		return EspGrubStub
	}
	return EspGrubUnknown
}

// EspGrubCfgPaths lists EFI/<dir>/grub.cfg candidates under the
// usual ESP mount points.
func EspGrubCfgPaths() []string {
	var out []string
	for _, mnt := range []string{"/boot/efi", "/efi"} {
		dirs, err := os.ReadDir(filepath.Join(mnt, "EFI"))
		if err != nil {
			continue
		}
		for _, d := range dirs {
			if !d.IsDir() {
				continue
			}
			p := filepath.Join(mnt, "EFI", d.Name(), "grub.cfg")
			if _, err := os.Stat(p); err == nil {
				out = append(out, p)
			}
		}
	}
	sort.Strings(out)
	return out
}

// FullEspGrubCfg returns the ESP grub.cfg path when this system
// uses the full-config ESP layout.
func FullEspGrubCfg() (string, bool) {
	for _, p := range EspGrubCfgPaths() {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if ClassifyEspGrubCfg(string(data)) == EspGrubFull {
			return p, true
		}
	}
	return "", false
}

// IsEspGrubCfg reports whether path is an ESP grub.cfg, i.e.
// under /boot/efi/EFI/ or /efi/EFI/.
func IsEspGrubCfg(path string) bool {
	p := filepath.Clean(path)
	return strings.HasPrefix(p, "/boot/efi/EFI/") || strings.HasPrefix(p, "/efi/EFI/")
}

var errNoGrubTool = errString("找不到 update-grub/grub2-mkconfig/grub-mkconfig")

type errString string

func (e errString) Error() string { return string(e) }

// GrubInstallBin returns grub-install or grub2-install, whichever exists.
func GrubInstallBin() (string, error) {
	if _, err := exec.LookPath("grub-install"); err == nil {
		return "grub-install", nil
	}
	if _, err := exec.LookPath("grub2-install"); err == nil {
		return "grub2-install", nil
	}
	return "", errString("找不到 grub-install/grub2-install")
}

// RebuildInitramfs regenerates the initramfs inside rootDir (a mounted
// clone tree) with the distro's native tool. Tool detection runs inside
// the chroot so a clone whose distro differs from the host still works.
// This is required after cloning: the copied initramfs only knows the
// source VG/LVs and will not activate the clone's new VG at boot.
func RebuildInitramfs(rootDir string) error {
	has := func(bin string) bool {
		return run.Live("chroot", rootDir, "sh", "-c",
			"command -v "+bin+" >/dev/null 2>&1") == nil
	}
	switch {
	case has("update-initramfs"): // Debian/Ubuntu
		// -u 在 chroot 里可能误判"已是最新"而跳过；先删旧 initrd 强制重建
		run.Live("chroot", rootDir, "sh", "-c", "rm -f /boot/initrd.img-*")
		// mkinitramfs 的临时文件放 /tmp（/var 可能空间紧张）
		return run.Live("chroot", rootDir, "sh", "-c",
			"TMPDIR=/tmp update-initramfs -c -k all")
	case has("dracut"): // RHEL family, SUSE, Arch
		return run.Live("chroot", rootDir, "dracut", "-f", "--regenerate-all")
	case has("mkinitcpio"): // Arch (no dracut)
		return run.Live("chroot", rootDir, "mkinitcpio", "-P")
	case has("mkinitrd"): // older SUSE
		return run.Live("chroot", rootDir, "mkinitrd")
	}
	return errString("找不到 initramfs 重建工具（update-initramfs/dracut/mkinitcpio/mkinitrd）")
}

// efiLoaderWant is the preference order inside one EFI directory:
// shim first (Secure Boot), then grub. The aa64 names cover arm64
// ESPs; anything else falls back to the first .efi in name order
// (os.ReadDir sorts), so the choice stays deterministic.
var efiLoaderWant = []string{"shimx64.efi", "shimaa64.efi", "shim.efi", "grubx64.efi", "grubaa64.efi", "grub.efi"}

// efiBootWant prefers the firmware fallback name inside EFI/BOOT/.
var efiBootWant = []string{"bootx64.efi", "bootaa64.efi"}

// pickEfiFile returns the preferred .efi file name in dir ("" if the
// directory holds no .efi file). The returned name keeps its on-disk
// case; comparison against want is case-insensitive.
func pickEfiFile(dir string, want []string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.HasSuffix(strings.ToLower(e.Name()), ".efi") {
			names = append(names, e.Name())
		}
	}
	for _, w := range want {
		for _, n := range names {
			if strings.EqualFold(n, w) {
				return n
			}
		}
	}
	if len(names) > 0 {
		return names[0]
	}
	return ""
}

// FindEfiLoader scans espMount/EFI/ for a bootloader, in tiers.
// Returns a Windows-style path like \EFI\debian\shimx64.efi, or "".
//
//  1. A distro's own directory (any dir except altroot/BOOT),
//     preferring shim, then grub. This tier is unchanged: a stale
//     altroot chain on a former clone target never wins over the
//     distro's own loader when both exist (clone-of-a-clone guard).
//  2. EFI/altroot/ — this tool's own target dir. When no distro
//     loader exists, the altroot chain IS the disk's real
//     bootloader (e.g. a BIOS→UEFI cross-mode clone target, whose
//     ESP was built fresh with only altroot/ and BOOT/); skipping
//     it forced callers onto a guessed path that may not exist.
//  3. EFI/BOOT/ — the removable fallback (BOOTX64.EFI/BOOTAA64.EFI).
func FindEfiLoader(espMount string) string {
	efiDir := filepath.Join(espMount, "EFI")
	entries, err := os.ReadDir(efiDir)
	if err != nil {
		return ""
	}
	type cand struct{ win, file string }
	var cands []cand
	// Actual on-disk names of the altroot/BOOT dirs (case may vary).
	altrootDir, bootDir := "", ""
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		switch {
		case strings.EqualFold(e.Name(), "altroot"):
			altrootDir = e.Name()
		case strings.EqualFold(e.Name(), "BOOT"):
			bootDir = e.Name()
		default:
			files, err := os.ReadDir(filepath.Join(efiDir, e.Name()))
			if err != nil {
				continue
			}
			for _, f := range files {
				n := strings.ToLower(f.Name())
				if strings.HasSuffix(n, ".efi") {
					cands = append(cands, cand{
						win:  `\EFI\` + e.Name() + `\` + f.Name(),
						file: n,
					})
				}
			}
		}
	}
	// Tier 1: distro loader, shim first, then grub.
	for _, want := range efiLoaderWant {
		for _, c := range cands {
			if c.file == want {
				return c.win
			}
		}
	}
	if len(cands) > 0 {
		return cands[0].win
	}
	// Tier 2: altroot's own chain.
	if altrootDir != "" {
		if f := pickEfiFile(filepath.Join(efiDir, altrootDir), efiLoaderWant); f != "" {
			return `\EFI\` + altrootDir + `\` + f
		}
	}
	// Tier 3: removable fallback.
	if bootDir != "" {
		if f := pickEfiFile(filepath.Join(efiDir, bootDir), efiBootWant); f != "" {
			return `\EFI\` + bootDir + `\` + f
		}
	}
	return ""
}

// GrubTool resolves a GRUB utility name across distro families:
// Debian/Ubuntu ship grub-<tool>, RHEL/SUSE ship grub2-<tool>.
// Returns grub2-<base> when present, grub-<base> otherwise (callers
// surface the resulting error either way). The unprefixed-literal
// calls were an EL blocker: EL has no "grub-script-check", only
// "grub2-script-check", and altroot's post-clone syntax check died
// on a perfectly good grub.cfg (found on real CentOS 7.4).
func GrubTool(base string) string {
	if _, err := exec.LookPath("grub2-" + base); err == nil {
		return "grub2-" + base
	}
	return "grub-" + base
}
