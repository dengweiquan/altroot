// Package config loads the altroot config file (canonical path
// /etc/altroot/altroot.conf, legacy /etc/altroot.conf as fallback;
// the caller resolves which), a shell-like KEY="value" file.
package config

import (
	"os"
	"strings"
)

// Config holds altroot settings.
type Config struct {
	VGName     string
	CloneLV    string
	CloneSize  string
	MountPoint string
	GrubTitle  string
	StateFile  string
	LogFile    string
}

// legacyGrubTitle is the title older releases hardcoded as the
// default (and shipped in the sample config). It names one distro
// on every machine, so it is treated as "unset" and upgraded to an
// OS-derived title at load time.
const legacyGrubTitle = "Debian GNU/Linux (altroot)"

// Default returns built-in defaults. GrubTitle is left empty: it
// means "derive from the local OS" (see Load).
func Default() Config {
	return Config{
		CloneLV:    "altroot-root",
		MountPoint: "/mnt/altroot",
		StateFile:  "/var/lib/altroot/altroot.state",
		LogFile:    "/var/log/altroot.log",
	}
}

// Load reads path if it exists; a missing or unreadable file
// yields defaults. Either way the returned Config is fully
// resolved: empty fields are backfilled and GrubTitle is derived
// from the local OS unless the file set it explicitly.
func Load(path string) Config {
	cfg := Default()
	if data, err := os.ReadFile(path); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			k = strings.TrimSpace(k)
			v = strings.Trim(strings.TrimSpace(v), `"'`)
			switch k {
			case "VG_NAME":
				cfg.VGName = v
			case "CLONE_LV":
				cfg.CloneLV = v
			case "CLONE_SIZE":
				cfg.CloneSize = v
			case "MOUNT_POINT":
				cfg.MountPoint = v
			case "GRUB_TITLE":
				cfg.GrubTitle = v
			case "STATE_FILE":
				cfg.StateFile = v
			case "LOG_FILE":
				cfg.LogFile = v
			}
		}
	}
	// Backfill and title derivation run on every path: skipping
	// them when the file is absent would leave GrubTitle empty,
	// which produces a GRUB entry with an empty title.
	if cfg.CloneLV == "" {
		cfg.CloneLV = "altroot-root"
	}
	if cfg.MountPoint == "" {
		cfg.MountPoint = "/mnt/altroot"
	}
	if cfg.GrubTitle == "" || cfg.GrubTitle == legacyGrubTitle {
		pretty, name := localOSRelease()
		cfg.GrubTitle = resolveGrubTitle(pretty, name)
	}
	if cfg.StateFile == "" {
		cfg.StateFile = "/var/lib/altroot/altroot.state"
	}
	if cfg.LogFile == "" {
		cfg.LogFile = "/var/log/altroot.log"
	}
	return cfg
}

// resolveGrubTitle derives the clone's GRUB menu title from the
// local OS identity: "<PRETTY_NAME> (altroot)", e.g.
// "CentOS Linux 7 (Core) (altroot)" or
// "Debian GNU/Linux 12 (bookworm) (altroot)".
func resolveGrubTitle(pretty, name string) string {
	if pretty != "" {
		return pretty + " (altroot)"
	}
	if name != "" {
		return name + " (altroot)"
	}
	return legacyGrubTitle
}

// localOSRelease returns PRETTY_NAME and NAME from /etc/os-release.
func localOSRelease() (pretty, name string) {
	data, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return "", ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch strings.TrimSpace(k) {
		case "PRETTY_NAME":
			pretty = v
		case "NAME":
			name = v
		}
	}
	return pretty, name
}
